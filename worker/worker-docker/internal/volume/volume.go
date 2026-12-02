package volume

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/google/uuid"
)

type Lease struct{ Key, ID, Worker, Session, Config string }

var keyPattern = regexp.MustCompile("^[a-f0-9]{64}$")
var namePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$")

func (l Lease) dir() string { return filepath.Join(root, "active", l.Key) }

func (l Lease) Mount() string { return filepath.Join(l.dir(), "data") }

func socket(id string) string { return filepath.Join(root, "control", id+".sock") }

func readLease(key string) (Lease, error) {
	var l Lease
	if !keyPattern.MatchString(key) {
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

func Start(ctx context.Context, key, config, worker, session string, provision bool) (Lease, error) {
	var empty Lease
	if !Supported() || !filepath.IsAbs(config) || !keyPattern.MatchString(key) {
		return empty, errors.New("Linux Worker and absolute volume configuration directory required")
	}
	if _, err := runtimeDir(); err != nil {
		return empty, err
	}
	for _, d := range []string{"active", "control"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0700); err != nil {
			return empty, err
		}
	}
	l := Lease{Key: key, ID: uuid.NewString(), Worker: worker, Session: session, Config: config}
	if err := os.Mkdir(l.dir(), 0700); err != nil {
		return empty, fmt.Errorf("reserve volume: %w", err)
	}
	// No process can have attached a device until the supervisor has started.
	started := false
	defer func() {
		if !started {
			os.RemoveAll(l.dir())
		}
	}()
	b, err := json.Marshal(l)
	if err != nil {
		return empty, err
	}
	if err = os.WriteFile(filepath.Join(l.dir(), "lease.json"), b, 0600); err != nil {
		return empty, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket(l.ID), Net: "unix"})
	if err != nil {
		return empty, err
	}
	defer listener.Close()
	fd, err := listener.File()
	if err != nil {
		return empty, err
	}
	defer fd.Close()
	exe, err := os.Executable()
	if err != nil {
		return empty, err
	}
	logFile, err := os.OpenFile(filepath.Join(l.dir(), "storage.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return empty, err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "volume", "supervise", key, l.ID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err = cmd.Start(); err != nil {
		return empty, err
	}
	started = true
	listener.SetUnlinkOnClose(false)
	go cmd.Wait()
	op := "attach"
	if provision {
		op = "provision"
	}
	err = Request(ctx, l.ID, op)
	return l, err
}

func Request(ctx context.Context, id, op string) error {
	if _, err := uuid.Parse(id); err != nil {
		return err
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", socket(id))
	if err != nil {
		return err
	}
	defer c.Close()
	done := context.AfterFunc(ctx, func() { c.Close() })
	defer done()
	if t, ok := ctx.Deadline(); ok {
		c.SetDeadline(t)
	}
	if err = json.NewEncoder(c).Encode(op); err != nil {
		return err
	}
	var msg string
	if err = json.NewDecoder(c).Decode(&msg); err != nil {
		return err
	}
	if msg != "" {
		return errors.New(msg)
	}
	return nil
}

func Provision(ctx context.Context, config, account, name string) error {
	if !namePattern.MatchString(account) || !namePattern.MatchString(name) {
		return errors.New("invalid account or volume name")
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte("obx:"+account+":"+name)))
	l, err := Start(ctx, key, config, "", "", true)
	if l.ID != "" {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err = errors.Join(err, Request(cleanup, l.ID, "release"))
	}
	return err
}

func Release(ctx context.Context, id string) error {
	err := Request(ctx, id, "release")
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
