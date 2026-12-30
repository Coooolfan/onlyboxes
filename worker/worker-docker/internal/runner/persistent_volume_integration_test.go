package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

// Run against an exclusively allocated, already provisioned test volume.
func TestPersistentVolumeHandoff(t *testing.T) {
	id := os.Getenv("ONLYBOXES_TEST_SCOPED_VOLUME")
	if id == "" {
		t.Skip("set ONLYBOXES_TEST_SCOPED_VOLUME to a disposable provisioned volume")
	}
	sum := sha256.Sum256([]byte(id))
	key := hex.EncodeToString(sum[:])

	setVolumeConfig(volume.Config{Dir: os.Getenv("ONLYBOXES_TEST_VOLUME_CONFIG_DIR")})
	defer clearVolumeConfig()
	cfg := terminalSessionManagerConfig{LeaseMinSec: 1, LeaseDefaultSec: 15, LeaseMaxSec: 120, DockerImage: config.DefaultTerminalExecDockerImage}
	first := newTerminalSessionManager(cfg)
	defer first.Close()
	second := newTerminalSessionManager(cfg)
	defer second.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req := workerbase.TerminalExecPayload{SessionID: "handoff-first-" + id, Mount: volumeproto.Mount{VolumeKey: key}, CreateIfMissing: true, Command: "cd /workspace && printf persisted > .handoff && chmod 640 .handoff && ln -sf .handoff .handoff-link"}
	result, err := first.Execute(ctx, req)
	if err != nil || !result.Created || result.ExitCode != 0 {
		t.Fatalf("create: %+v %v", result, err)
	}
	req.Command = "cat /workspace/.handoff-link"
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
	req.Command = "cd /workspace && test \"$(stat -c %a .handoff)\" = 640 && cat .handoff-link && rm .handoff .handoff-link"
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

	key := strings.Repeat("a", 64)
	ready := make(chan struct{})
	close(ready)
	session := &terminalSession{
		SessionState: workerbase.SessionState{Ready: ready},
		sessionID:    "writer", containerName: "sandbox", volumeKey: key, volumeLease: "helper",
	}
	manager.pool.Lock()
	manager.pool.ReserveCapacityLocked(session)
	manager.pool.RetireLocked(session.sessionID, session)
	manager.pool.Unlock()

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
	if stopped || manager.ActiveSessionCount() != 1 {
		t.Fatal("failed sync released the helper or its capacity reservation")
	}
	var termErr *workerbase.CodedError
	if _, _, err := manager.claimSession("writer", time.Now().Add(time.Minute), true, key); !errors.As(err, &termErr) || termErr.Code() != workerbase.CodeSessionBusy {
		t.Fatalf("session ID reuse error = %v, want %s", err, workerbase.CodeSessionBusy)
	}
	failSync = false
	manager.releaseUnusedVolumes()
	if !stopped || manager.ActiveSessionCount() != 0 {
		t.Fatal("successful retry did not finish release")
	}
}

func TestMain(m *testing.M) {
	if volume.MaybeRunSupervisor() {
		return
	}
	os.Exit(m.Run())
}

func TestVolumeSweepRequiresConfirmedContainerRemoval(t *testing.T) {
	// A new session owns its container name before Docker creates the container.
	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	manager.pool.Lock()
	manager.pool.PutLocked("starting", &terminalSession{containerName: "starting"})
	manager.pool.Unlock()
	leases := []volume.Lease{
		{ID: "a", Session: "starting"}, {ID: "b", Session: "running"},
		{ID: "c", Session: "unknown"}, {ID: "d", Session: "gone"},
	}
	oldDocker, oldRelease := runDockerCommand, releaseVolume
	defer func() { runDockerCommand, releaseVolume = oldDocker, oldRelease }()
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[2] {
		case "running":
			return dockerCommandResult{}
		case "unknown":
			return dockerCommandResult{ExitCode: 1, Stderr: "Docker daemon unavailable"}
		case "gone":
			return dockerCommandResult{ExitCode: 1, Stderr: "No such container: gone"}
		default:
			t.Fatalf("unexpected container inspection %v", args)
			return dockerCommandResult{}
		}
	}
	var released []string
	releaseVolume = func(_ context.Context, id string) error { released = append(released, id); return nil }
	manager.cleanupUnusedVolumeLeases(leases)
	if len(released) != 1 || released[0] != "d" {
		t.Fatalf("released leases = %v", released)
	}
}
