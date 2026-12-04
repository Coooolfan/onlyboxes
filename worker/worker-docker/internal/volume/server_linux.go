package volume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type storage struct {
	Lease
	tools                       string
	server                      *exec.Cmd
	exited                      chan struct{}
	exitErr                     error
	lock                        *os.File
	device                      string
	connected, mounted, stopped bool
	used                        bool
}

func ValidateHost() error {
	if !Supported() {
		return errors.New("persistent volumes require a Linux amd64 or arm64 Worker")
	}
	if os.Geteuid() != 0 {
		return errors.New("persistent volumes require running the Worker as root")
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var capabilities [2]unix.CapUserData
	if err := unix.Capget(&header, &capabilities[0]); err != nil {
		return fmt.Errorf("read effective Linux capabilities: %w", err)
	}
	if capabilities[0].Effective&(1<<unix.CAP_SYS_ADMIN) == 0 {
		return errors.New("persistent volumes require effective CAP_SYS_ADMIN")
	}
	return nil
}

func Serve(key, id string) error {
	l, err := readLease(key)
	if err != nil {
		return err
	}
	if l.ID != id {
		return errors.New("volume lease changed")
	}
	f := os.NewFile(3, "volume-control")
	listener, err := net.FileListener(f)
	f.Close()
	if err != nil {
		return err
	}
	defer listener.Close()
	dir, err := runtimeDir()
	if err != nil {
		return err
	}
	s := storage{Lease: l, tools: dir}
	for {
		c, err := listener.Accept()
		if err != nil {
			return err
		}
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		var op string
		err = json.NewDecoder(c).Decode(&op)
		if err == nil {
			switch op {
			case "provision", "adopt", "attach":
				err = s.attach(op)
			case "verify":
				err = s.verify()
			case "release":
				err = s.release()
			default:
				err = errors.New("unknown volume operation")
			}
		}
		msg := ""
		if err != nil {
			msg = err.Error()
			fmt.Fprintln(os.Stderr, msg)
		}
		json.NewEncoder(c).Encode(msg)
		c.Close()
		if op == "release" && err == nil {
			return nil
		}
	}
}

func (s *storage) nbdSocket() string { return filepath.Join(root, "control", s.ID+".nbd") }

func (s *storage) startServer(mode string) error {
	prefix, err := readVolumePrefix(s.Config)
	if err != nil {
		return err
	}
	args := []string{"-f", "-U", s.nbdSocket(), filepath.Join(s.tools, "lib", "plugin.so"), "blockSize=64K", "blockCacheSize=1024", "listBlocks=true", "accessFile=" + filepath.Join(s.Config, "access"), "statsFileMirror=" + filepath.Join(s.dir(), "stats"), "statsFileMirrorInterval=1000"}
	for _, option := range []struct {
		file, param string
		required    bool
	}{{"bucket", "bucket", true}, {"endpoint", "baseURL", true}, {"size", "size", true}, {"region", "region", false}} {
		// s3backer reads the capacity of existing volumes from S3.
		if option.file == "size" && mode != "provision" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.Config, option.file))
		if os.IsNotExist(err) && !option.required {
			continue
		}
		if err != nil {
			return err
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return fmt.Errorf("empty %s", option.file)
		}
		if option.file == "bucket" {
			v += "/" + strings.TrimSuffix(volumeObjectPrefix(prefix, s.Key), "/")
		}
		args = append(args, option.param+"="+v)
	}
	cmd := tool(context.Background(), s.tools, "nbdkit", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	s.server = cmd
	s.exited = make(chan struct{})
	go func() { s.exitErr = cmd.Wait(); close(s.exited) }()
	until := time.NewTimer(30 * time.Second)
	defer until.Stop()
	for {
		select {
		case <-s.exited:
			return fmt.Errorf("nbdkit exited during startup: %v", s.exitErr)
		case <-until.C:
			return errors.New("nbdkit socket startup timed out")
		case <-time.After(50 * time.Millisecond):
			if info, err := os.Stat(s.nbdSocket()); err == nil && info.Mode()&os.ModeSocket != 0 {
				return nil
			}
		}
	}
}

var deviceName = regexp.MustCompile(`^nbd[0-9]+$`)

func (s *storage) reserveDevice() error {
	if err := os.MkdirAll(filepath.Join(root, "devices"), 0700); err != nil {
		return err
	}
	names, err := filepath.Glob("/dev/nbd*")
	if err != nil {
		return err
	}
	for _, dev := range names {
		name := filepath.Base(dev)
		if !deviceName.MatchString(name) {
			continue
		}
		lock, err := os.OpenFile(filepath.Join(root, "devices", name), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		if unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil {
			sys := filepath.Join("/sys/class/block", name)
			size, err := os.ReadFile(filepath.Join(sys, "size"))
			_, pidErr := os.Stat(filepath.Join(sys, "pid"))
			if err == nil && strings.TrimSpace(string(size)) == "0" && os.IsNotExist(pidErr) {
				s.lock = lock
				s.device = dev
				return nil
			}
		}
		lock.Close()
	}
	return errors.New("no free Linux NBD device")
}

func (s *storage) attach(mode string) error {
	if s.server != nil {
		return errors.New("volume already started")
	}
	if err := s.reserveDevice(); err != nil {
		return err
	}
	if err := s.startServer(mode); err != nil {
		return err
	}
	ctx := context.Background()
	if _, err := run(ctx, s.tools, "nbd-client", "-unix", s.nbdSocket(), s.device); err != nil {
		return err
	}
	s.connected = true
	s.used = true
	newFilesystem := false
	if mode != "attach" {
		sig, err := run(ctx, s.tools, "wipefs", "--noheadings", "--output", "TYPE", s.device)
		if err != nil {
			return err
		}
		switch sig {
		case "":
			if mode != "provision" {
				return errors.New("existing volume has no ext4 filesystem")
			}
			if _, err = run(ctx, s.tools, "mke2fs", "-t", "ext4", "-q", "-E", "nodiscard,lazy_itable_init=0,lazy_journal_init=0", s.device); err != nil {
				return err
			}
		case "ext4":
		default:
			return errors.New("volume has an unexpected filesystem")
		}
		newFilesystem = sig == ""
	}
	if err := os.Mkdir(s.Mount(), 0700); err != nil {
		return err
	}
	if err := unix.Mount(s.device, s.Mount(), "ext4", unix.MS_NODEV|unix.MS_NOSUID, ""); err != nil {
		return err
	}
	s.mounted = true
	if newFilesystem {
		if err := os.Chmod(s.Mount(), os.ModeSticky|0777); err != nil {
			return err
		}
	}
	if mode == "attach" {
		return nil
	}
	sectors, err := os.ReadFile(filepath.Join("/sys/class/block", filepath.Base(s.device), "size"))
	if err != nil {
		return err
	}
	count, err := strconv.ParseInt(strings.TrimSpace(string(sectors)), 10, 64)
	if err != nil || count <= 0 || count > (1<<63-1)/512 {
		return errors.New("invalid volume device size")
	}
	return os.WriteFile(filepath.Join(s.dir(), "size"), []byte(strconv.FormatInt(count*512, 10)), 0600)
}

func (s *storage) verify() error {
	if !s.mounted {
		return errors.New("volume not mounted")
	}
	var source, target unix.Stat_t
	if err := unix.Stat(s.device, &source); err != nil {
		return err
	}
	if err := unix.Stat(s.Mount(), &target); err != nil {
		return err
	}
	if source.Rdev != target.Dev {
		return errors.New("volume mount changed")
	}
	select {
	case <-s.exited:
		return fmt.Errorf("storage process exited: %v", s.exitErr)
	default:
		return nil
	}
}

func (s *storage) release() error {
	if s.mounted {
		if err := s.verify(); err != nil {
			return err
		}
		f, err := os.Open(s.Mount())
		if err != nil {
			return err
		}
		err = unix.Syncfs(int(f.Fd()))
		f.Close()
		if err != nil {
			return err
		}
		if err = unix.Unmount(s.Mount(), 0); err != nil {
			return err
		}
		s.mounted = false
	}
	if s.connected {
		if _, err := run(context.Background(), s.tools, "nbd-client", "-d", s.device); err != nil {
			return err
		}
		s.connected = false
	}
	if s.server != nil {
		select {
		case <-s.exited:
		default:
			if err := s.server.Process.Signal(unix.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
				return err
			}
			s.stopped = true
		}
		<-s.exited
		if s.used && !s.stopped {
			return errors.New("storage process exited before shutdown was requested")
		}
		if s.stopped && s.exitErr != nil {
			return fmt.Errorf("nbdkit shutdown: %w", s.exitErr)
		}
	}
	if s.lock != nil {
		s.lock.Close()
		s.lock = nil
	}
	for _, file := range []string{s.Mount(), s.nbdSocket(), filepath.Join(s.dir(), "stats"), filepath.Join(s.dir(), "size"), filepath.Join(s.dir(), "storage.log"), filepath.Join(s.dir(), "lease.json"), s.dir(), socket(s.ID)} {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
