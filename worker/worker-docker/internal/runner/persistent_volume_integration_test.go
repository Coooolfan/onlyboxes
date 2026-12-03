package runner

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/volume"
)

// Run against an exclusively allocated, already provisioned test volume.
func TestPersistentVolumeHandoff(t *testing.T) {
	id := os.Getenv("ONLYBOXES_TEST_SCOPED_VOLUME")
	if id == "" {
		t.Skip("set ONLYBOXES_TEST_SCOPED_VOLUME to a disposable provisioned volume")
	}
	cfg := terminalSessionManagerConfig{VolumeConfigDir: os.Getenv("ONLYBOXES_TEST_VOLUME_CONFIG_DIR"), LeaseMinSec: 1, LeaseDefaultSec: 15, LeaseMaxSec: 120, DockerImage: defaultTerminalExecDockerImage}
	first := newTerminalSessionManager(cfg)
	defer first.Close()
	second := newTerminalSessionManager(cfg)
	defer second.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req := terminalExecRequest{SessionID: "handoff-first-" + id, VolumeID: id, CreateIfMissing: true, Command: "printf persisted > .handoff && chmod 640 .handoff && ln -sf .handoff .handoff-link"}
	result, err := first.Execute(ctx, req)
	if err != nil || !result.Created || result.ExitCode != 0 {
		t.Fatalf("create: %+v %v", result, err)
	}
	req.Command = "cat .handoff-link"
	result, err = first.Execute(ctx, req)
	if err != nil || result.Created || result.Stdout != "persisted" {
		t.Fatalf("reuse: %+v %v", result, err)
	}
	req.SessionID = "handoff-second-" + id
	if _, err = second.Execute(ctx, req); err == nil {
		t.Fatal("busy volume was acquired twice")
	}
	for first.ActiveSessionCount() > 0 {
		select {
		case <-ctx.Done():
			t.Fatal("lease release timed out")
		case <-time.After(100 * time.Millisecond):
		}
	}
	req.Command = "test \"$(stat -c %a .handoff)\" = 640 && cat .handoff-link && rm .handoff .handoff-link"
	result, err = second.Execute(ctx, req)
	if err != nil || !result.Created || result.Stdout != "persisted" || result.ExitCode != 0 {
		t.Fatalf("reopen: %+v %v", result, err)
	}
}

func TestVolumeCleanupRetriesAfterSyncFailure(t *testing.T) {
	manager := newTerminalSessionManager(terminalSessionManagerConfig{})
	defer manager.Close()
	original := runDockerCommand
	defer func() { runDockerCommand = original }()

	ready := make(chan struct{})
	close(ready)
	session := &terminalSession{
		sessionID: "writer", containerName: "sandbox", volumeKey: "volume", volumeLease: "helper",
		ready: ready, capacityReserved: true,
	}
	manager.mu.Lock()
	manager.activeSessionReservations = 1
	manager.retireSessionLocked(session)
	manager.mu.Unlock()

	failSync := true
	var stopped bool
	runDockerCommand = func(context.Context, ...string) dockerCommandResult { return dockerCommandResult{} }
	oldRelease := releaseVolume
	defer func() { releaseVolume = oldRelease }()
	releaseVolume = func(context.Context, string) error {
		if failSync {
			return errors.New("sync failed")
		}
		stopped = true
		return nil
	}
	manager.cleanupSession(session)
	if stopped || manager.ActiveSessionCount() != 1 || !session.retryRelease {
		t.Fatal("failed sync released the helper or its capacity reservation")
	}
	if _, _, err := manager.claimSession("writer", time.Now().Add(time.Minute), true, "volume"); err == nil {
		t.Fatal("session ID was reused during volume cleanup")
	}
	failSync = false
	manager.cleanupExpiredSessions()
	if !stopped || manager.ActiveSessionCount() != 0 {
		t.Fatal("successful retry did not finish release")
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) == 5 && os.Args[1] == "volume" && os.Args[2] == "supervise" {
		if err := volume.Serve(os.Args[3], os.Args[4]); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}
