//go:build linux && (amd64 || arm64)

package volume

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/uuidv4"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

type controlReply struct {
	Error       string `json:"error,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
	NoNBDDevice bool   `json:"no_nbd_device,omitempty"`
}

var runtimeDir = sync.OnceValues(unpack)

func unpack() (string, error) {
	sum := sha256.Sum256(archive)
	parent := filepath.Join(root, "runtime")
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	dest := filepath.Join(parent, hex.EncodeToString(sum[:]))
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	}
	tmp, err := os.MkdirTemp(parent, ".build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := filepath.Clean(h.Name)
		if !filepath.IsLocal(name) {
			return "", fmt.Errorf("invalid bundled path %q", name)
		}
		target := filepath.Join(tmp, name)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0700)
		case tar.TypeReg:
			var f *os.File
			f, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(h.Mode)&0755)
			if err == nil {
				_, err = io.Copy(f, tr)
				err = errors.Join(err, f.Close())
			}
		default:
			return "", fmt.Errorf("unexpected bundled file type for %s", name)
		}
		if err != nil {
			return "", err
		}
	}
	if err = os.Rename(tmp, dest); err != nil {
		if _, statErr := os.Stat(dest); statErr != nil {
			return "", err
		}
	}
	return dest, nil
}

func tool(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "loader"), append([]string{"--library-path", filepath.Join(dir, "lib"), filepath.Join(dir, "bin", name)}, args...)...)
	cmd.Env = append(os.Environ(), "MKE2FS_CONFIG="+filepath.Join(dir, "mke2fs.conf"))
	return cmd
}

func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	b, err := tool(ctx, dir, name, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(b)))
	}
	return strings.TrimSpace(string(b)), nil
}

// InstallConfig writes an immutable snapshot shared by host storage supervisors.
func InstallConfig(raw *registryv1.PersistentVolumeConfig) (Config, error) {
	cfg, err := volumeproto.NormalizeConfig(raw)
	if err != nil {
		return Config{}, err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return Config{}, err
	}
	parent := "/run/onlyboxes/volume-config"
	if err := os.MkdirAll(parent, 0700); err != nil {
		return Config{}, err
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return Config{}, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return Config{}, errors.New("volume configuration directory must be private")
	}
	sum := sha256.Sum256(data)
	dest := filepath.Join(parent, hex.EncodeToString(sum[:]))
	backend := volumeproto.BackendID(cfg)
	if _, err := os.Stat(dest); err == nil {
		return Config{Dir: dest, Backend: backend}, nil
	} else if !os.IsNotExist(err) {
		return Config{}, err
	}

	tmp, err := os.MkdirTemp(parent, ".config-")
	if err != nil {
		return Config{}, err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, "settings.json"), data, 0600); err != nil {
		return Config{}, err
	}
	if err := os.WriteFile(filepath.Join(tmp, "access"), []byte(cfg.GetAccessKeyId()+":"+cfg.GetSecretAccessKey()+"\n"), 0600); err != nil {
		return Config{}, err
	}
	if err := os.Rename(tmp, dest); err != nil {
		if _, statErr := os.Stat(dest); statErr != nil {
			return Config{}, err
		}
	}
	return Config{Dir: dest, Backend: backend}, nil
}

func readConfig(dir string) (*registryv1.PersistentVolumeConfig, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("absolute volume configuration directory required")
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return nil, err
	}
	var raw registryv1.PersistentVolumeConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return volumeproto.NormalizeConfig(&raw)
}

func controlSocket(id string) string { return filepath.Join(root, "control", id+".sock") }

func readLease(key string) (Lease, error) {
	var l Lease
	if !volumeproto.IsValidKey(key) {
		return l, errors.New("invalid volume key")
	}
	b, err := os.ReadFile(filepath.Join(root, "active", key, "lease.json"))
	if err != nil {
		return l, err
	}
	err = json.Unmarshal(b, &l)
	if err == nil && l.Key != key {
		err = errors.New("volume key mismatch")
	}
	if err == nil {
		l.Mount = l.mountPath()
	}
	return l, err
}

func Owned(worker string) ([]Lease, error) {
	entries, err := os.ReadDir(filepath.Join(root, "active"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Lease
	for _, e := range entries {
		l, err := readLease(e.Name())
		if err == nil && l.Worker == worker {
			out = append(out, l)
		}
	}
	return out, nil
}

func Attach(ctx context.Context, key, configDir, worker, session string) (Lease, error) {
	l, _, err := start(ctx, key, configDir, worker, session, "attach")
	return l, err
}

func start(ctx context.Context, key, configDir, worker, session, operation string) (Lease, controlReply, error) {
	var empty Lease
	var reply controlReply
	if err := ctx.Err(); err != nil {
		return empty, reply, err
	}
	if !filepath.IsAbs(configDir) || !volumeproto.IsValidKey(key) {
		return empty, reply, errors.New("absolute volume configuration directory and valid key required")
	}
	if _, err := runtimeDir(); err != nil {
		return empty, reply, err
	}
	for _, d := range []string{"active", "control"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0700); err != nil {
			return empty, reply, err
		}
	}
	l := Lease{Key: key, ID: uuidv4.NewString(), Worker: worker, Session: session, Config: configDir}
	l.Mount = l.mountPath()
	if err := os.Mkdir(l.dir(), 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return empty, reply, ErrInUse
		}
		return empty, reply, fmt.Errorf("reserve volume: %w", err)
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(l.dir())
		}
	}()
	b, err := json.Marshal(l)
	if err != nil {
		return empty, reply, err
	}
	if err = os.WriteFile(filepath.Join(l.dir(), "lease.json"), b, 0600); err != nil {
		return empty, reply, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: controlSocket(l.ID), Net: "unix"})
	if err != nil {
		return empty, reply, err
	}
	defer listener.Close()
	fd, err := listener.File()
	if err != nil {
		return empty, reply, err
	}
	defer fd.Close()
	exe, err := os.Executable()
	if err != nil {
		return empty, reply, err
	}
	logFile, err := os.OpenFile(filepath.Join(l.dir(), "storage.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return empty, reply, err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, supervisorMode, key, l.ID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := ctx.Err(); err != nil {
		return empty, reply, err
	}
	if err = cmd.Start(); err != nil {
		return empty, reply, err
	}
	started = true
	listener.SetUnlinkOnClose(false)
	go cmd.Wait()
	reply, err = request(ctx, l.ID, operation)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if releaseErr := Release(cleanupCtx, l.ID); releaseErr == nil {
			return empty, reply, err
		} else {
			return l, reply, errors.Join(err, releaseErr)
		}
	}
	return l, reply, nil
}

func request(ctx context.Context, id, op string) (controlReply, error) {
	var reply controlReply
	if !uuidv4.Valid(id) {
		return reply, errors.New("invalid volume lease id")
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", controlSocket(id))
	if err != nil {
		return reply, err
	}
	defer c.Close()
	done := context.AfterFunc(ctx, func() { c.Close() })
	defer done()
	if t, ok := ctx.Deadline(); ok {
		c.SetDeadline(t)
	}
	if err = json.NewEncoder(c).Encode(op); err != nil {
		return reply, err
	}
	if err = json.NewDecoder(c).Decode(&reply); err != nil {
		return reply, err
	}
	if reply.NoNBDDevice {
		return reply, ErrNoNBDDevice
	}
	if reply.Error != "" {
		return reply, errors.New(reply.Error)
	}
	return reply, nil
}

func Verify(ctx context.Context, id string) error {
	_, err := request(ctx, id, "verify")
	return err
}

func Release(ctx context.Context, id string) error {
	_, err := request(ctx, id, "release")
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The response may have been lost after a successful release. A missing
	// socket is conclusive only when the matching durable lease is gone too.
	entries, listErr := os.ReadDir(filepath.Join(root, "active"))
	if listErr != nil {
		return err
	}
	for _, entry := range entries {
		l, readErr := readLease(entry.Name())
		if readErr != nil || l.ID == id {
			return err
		}
	}
	return nil
}
