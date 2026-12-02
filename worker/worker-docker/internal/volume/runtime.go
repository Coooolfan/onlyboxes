// Package volume manages the Linux storage processes distributed inside worker-docker.
package volume

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

const root = "/var/lib/onlyboxes/volumes"

func Supported() bool { return len(archive) > 0 }

var runtimeDir = sync.OnceValues(unpack)

func unpack() (string, error) {
	if !Supported() {
		return "", errors.New("persistent volumes require a Linux amd64 or arm64 Worker")
	}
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
