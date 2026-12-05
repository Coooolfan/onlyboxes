// Package volume manages Linux S3-backed persistent volumes for Onlyboxes Workers.
package volume

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	Root           = "/var/lib/onlyboxes/volumes"
	SupervisorMode = "--internal-volume-supervisor"

	ExitCodeInUse       = 10
	ExitCodeNoNBDDevice = 11
)

var (
	ErrInUse       = errors.New("persistent volume is in use")
	ErrNoNBDDevice = errors.New("no free Linux NBD device")
)

type Lease struct {
	Key     string `json:"Key"`
	ID      string `json:"ID"`
	Worker  string `json:"Worker"`
	Session string `json:"Session"`
	Config  string `json:"Config"`
}

func (l Lease) dir() string { return filepath.Join(Root, "active", l.Key) }

func (l Lease) Mount() string { return filepath.Join(l.dir(), "data") }

// MaybeRunSupervisor handles the detached storage supervisor entrypoint when
// the current process was spawned with SupervisorMode.
func MaybeRunSupervisor() bool {
	if len(os.Args) != 4 || os.Args[1] != SupervisorMode {
		return false
	}
	if err := Serve(os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return true
}

// inspectFilesystemHeader checks the leading bytes of a block device (at least
// 2 KiB) and returns "ext4" when an ext4 superblock magic is present, "" when
// the header is completely zeroed, or an error for any other data.
func inspectFilesystemHeader(header []byte) (string, error) {
	const extSuperblockMagicOffset = 1024 + 0x38
	if len(header) < extSuperblockMagicOffset+2 {
		return "", errors.New("short volume header")
	}
	if header[extSuperblockMagicOffset] == 0x53 && header[extSuperblockMagicOffset+1] == 0xef {
		return "ext4", nil
	}
	for _, b := range header {
		if b != 0 {
			return "", errors.New("volume has an unexpected filesystem")
		}
	}
	return "", nil
}
