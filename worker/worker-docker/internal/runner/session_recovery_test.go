package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestTerminalRecoveryResourceNameUsesFullHashWithoutSessionID(t *testing.T) {
	sessionID := "owner-secret:session-secret"
	name := terminalSessionResourceName(sessionID)
	if !strings.HasPrefix(name, terminalExecContainerPrefix) || len(name) != len(terminalExecContainerPrefix)+64 {
		t.Fatalf("unexpected recovery resource name %q", name)
	}
	if strings.Contains(name, "owner-secret") || name != terminalSessionResourceName(sessionID) {
		t.Fatalf("resource name exposed or did not deterministically map the session: %q", name)
	}
}

func TestTerminalRecoveryRestoresContainerAndExactLease(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-a"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	lease := time.Now().Add(10 * time.Minute).Truncate(time.Millisecond)
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli()},
	})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("active session count=%d, want 1", manager.ActiveSessionCount())
	}
	manager.pool.Lock()
	recovered, _ := manager.pool.GetLocked(sessionID)
	manager.pool.Unlock()
	if recovered == nil || !recovered.leaseExpiresAt.Equal(lease) || recovered.Inflight != 0 {
		t.Fatalf("unexpected recovered session: %#v", recovered)
	}
}

func TestTerminalRecoveryRestoresProxyRuntimeState(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-proxy"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)
	const containerIP = "172.20.0.8"
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect" && strings.Contains(joined, "NetworkSettings.Networks"):
			return dockerCommandResult{ExitCode: 0, Stdout: containerIP + "\n"}
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		DockerNetwork:   terminalProxyDockerNetwork,
		PreserveOnClose: true,
	})
	defer manager.Close()
	lease := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli(),
	}})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
		t.Fatalf("unexpected recovery result: %#v", results)
	}

	target, err := manager.ResolveProxyTarget(context.Background(), sessionID, time.Now())
	if err != nil {
		t.Fatalf("resolve recovered proxy target: %v", err)
	}
	if target.IP != containerIP || target.SessionContext == nil {
		t.Fatalf("unexpected recovered proxy target: %#v", target)
	}
	manager.pool.Lock()
	recovered, _ := manager.pool.GetLocked(sessionID)
	hasLeaseTimer := recovered != nil && recovered.leaseTimer != nil
	hasProxyCancel := recovered != nil && recovered.proxyCancel != nil
	manager.pool.Unlock()
	if !hasLeaseTimer || !hasProxyCancel {
		t.Fatalf("recovered runtime state incomplete: lease_timer=%v proxy_cancel=%v", hasLeaseTimer, hasProxyCancel)
	}
}

func TestTerminalRecoveryRejectsAndRemovesDuplicateContainers(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-duplicate"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)
	removed := map[string]bool{}
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n" + name + "-duplicate\n"}
		case len(args) > 0 && args[0] == "rm":
			removed[args[len(args)-1]] = true
			return dockerCommandResult{ExitCode: 0}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()},
	})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if !removed[name] || !removed[name+"-duplicate"] {
		t.Fatalf("duplicate containers were not isolated: %#v", removed)
	}
}

func TestTerminalRecoveryRemovesContainerWithInvalidLabels(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-invalid"
	name := terminalSessionResourceName(sessionID)
	removed := false
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch {
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"wrong\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, terminalExecSchemaLabelKey)}
		case len(args) > 0 && args[0] == "rm":
			removed = args[len(args)-1] == name
			return dockerCommandResult{ExitCode: 0}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()},
	})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if !removed {
		t.Fatal("container with invalid recovery labels was not isolated")
	}
}

func TestTerminalRecoveryIsIdempotentAndCleansOnlyOwnedOrphans(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-idempotent"
	name := terminalSessionResourceName(sessionID)
	orphan := terminalExecContainerPrefix + "orphan"
	hash := workerbase.SessionIDHash(sessionID)
	inspectCalls := 0
	removed := map[string]bool{}
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect":
			inspectCalls++
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n" + orphan + "\nforeign-container\n"}
		case len(args) > 0 && args[0] == "rm":
			removed[args[len(args)-1]] = true
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	lease := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	candidate := []*registryv1.TerminalSessionRecoveryCandidate{{SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli()}}
	for range 2 {
		results := manager.Recover(context.Background(), candidate)
		if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
			t.Fatalf("unexpected recovery result: %#v", results)
		}
	}
	if inspectCalls != 2 || manager.ActiveSessionCount() != 1 {
		t.Fatalf("recovery must verify container state without duplicating reservations: inspect_calls=%d active=%d", inspectCalls, manager.ActiveSessionCount())
	}
	if !removed[orphan] || removed[name] || removed["foreign-container"] {
		t.Fatalf("unsafe orphan cleanup: %#v", removed)
	}

	// Dropping the candidate on a subsequent reconnect must evict both container and in-memory session.
	manager.Recover(context.Background(), nil)
	if manager.ActiveSessionCount() != 0 {
		t.Fatalf("expected orphan eviction to release active session count, got %d", manager.ActiveSessionCount())
	}
	if !removed[name] {
		t.Fatalf("expected dropped session container %s to be removed", name)
	}
}

func TestTerminalRecoveryReportsMissingAndCleansExpiredCandidate(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	missingID := "owner-a:session-missing"
	expiredID := "owner-a:session-expired"
	expiredName := terminalSessionResourceName(expiredID)
	removedExpired := false
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch {
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 1, Stderr: "No such container"}
		case len(args) > 0 && args[0] == "rm":
			if args[len(args)-1] == expiredName {
				removedExpired = true
			}
			return dockerCommandResult{ExitCode: 0}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}
	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: missingID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()},
		{SessionId: expiredID, LeaseExpiresUnixMs: time.Now().Add(-time.Minute).UnixMilli()},
	})
	if results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_MISSING ||
		results[1].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery results: %#v", results)
	}
	if !removedExpired || manager.ActiveSessionCount() != 0 {
		t.Fatalf("expired resource was not cleaned: removed=%v active=%d", removedExpired, manager.ActiveSessionCount())
	}
}

func TestTerminalRecoveryRetriesDockerChecksTwiceBeforeRecovering(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:session-retry-success"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)
	inspectCalls := 0
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect":
			inspectCalls++
			if inspectCalls < terminalRecoveryDockerMaxAttempts {
				return dockerCommandResult{ExitCode: 1, Stderr: "Docker daemon temporarily unavailable"}
			}
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
	}})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if inspectCalls != terminalRecoveryDockerMaxAttempts {
		t.Fatalf("inspect calls=%d, want %d", inspectCalls, terminalRecoveryDockerMaxAttempts)
	}
}

func TestTerminalRecoveryAbandonsSessionAfterTwoDockerRetries(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	inspectCalls := 0
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch {
		case len(args) > 0 && args[0] == "inspect":
			inspectCalls++
			return dockerCommandResult{ExitCode: 1, Stderr: "Docker daemon temporarily unavailable"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: "owner-a:session-retry-exhausted", LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
	}})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if inspectCalls != terminalRecoveryDockerMaxAttempts {
		t.Fatalf("inspect calls=%d, want %d", inspectCalls, terminalRecoveryDockerMaxAttempts)
	}
	if manager.ActiveSessionCount() != 0 {
		t.Fatalf("active session count=%d, want 0", manager.ActiveSessionCount())
	}
}

func TestConcurrentTerminalRecoveryUsesOneReservation(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })
	sessionID := "owner-a:session-concurrent"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case len(args) > 0 && args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case len(args) > 0 && args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}
	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()
	candidate := []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
	}}
	done := make(chan []*registryv1.TerminalSessionRecoveryResult, 2)
	for range 2 {
		go func() { done <- manager.Recover(context.Background(), candidate) }()
	}
	for range 2 {
		if result := <-done; len(result) != 1 || result[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
			t.Fatalf("unexpected concurrent recovery result: %#v", result)
		}
	}
	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("concurrent recovery reserved %d sessions, want 1", manager.ActiveSessionCount())
	}
}

func TestTerminalRecoveryCanceledSkipsOrphanCleanupAndEviction(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:existing"
	name := terminalSessionResourceName(sessionID)
	psCalled := false
	rmCalled := false
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "ps":
			psCalled = true
		case "rm":
			rmCalled = true
		}
		return dockerCommandResult{ExitCode: 0}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()

	ready := make(chan struct{})
	close(ready)
	manager.pool.Lock()
	session := &terminalSession{
		SessionState:   workerbase.SessionState{Ready: ready},
		sessionID:      sessionID,
		containerName:  name,
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	manager.pool.PutLocked(sessionID, session)
	manager.pool.ReserveCapacityLocked(session)
	manager.pool.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager.Recover(ctx, nil)

	if psCalled || rmCalled {
		t.Fatalf("canceled recovery ran orphan docker commands: ps=%t rm=%t", psCalled, rmCalled)
	}
	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("canceled recovery evicted existing session: active=%d", manager.ActiveSessionCount())
	}
}

func TestTerminalRecoveryProtectsInflightCreatingAndRetiringContainers(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	inflightID := "owner-a:inflight"
	creatingID := "owner-a:creating"
	retiringID := "owner-a:retiring"
	orphanName := terminalExecContainerPrefix + "orphan-only"

	inflightName := terminalSessionResourceName(inflightID)
	creatingName := terminalSessionResourceName(creatingID)
	retiringName := terminalSessionResourceName(retiringID)

	removed := map[string]bool{}
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "ps":
			return dockerCommandResult{
				ExitCode: 0,
				Stdout: strings.Join([]string{
					inflightName,
					creatingName,
					retiringName,
					orphanName,
				}, "\n") + "\n",
			}
		case "rm":
			removed[args[len(args)-1]] = true
			return dockerCommandResult{ExitCode: 0}
		default:
			t.Fatalf("unexpected docker command: %v", args)
			return dockerCommandResult{ExitCode: 1}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()

	closedReady := make(chan struct{})
	close(closedReady)
	openReady := make(chan struct{})

	manager.pool.Lock()
	inflightSession := &terminalSession{
		SessionState:   workerbase.SessionState{Inflight: 1, Ready: closedReady},
		sessionID:      inflightID,
		containerName:  inflightName,
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	creatingSession := &terminalSession{
		SessionState:   workerbase.SessionState{Inflight: 0, Ready: openReady},
		sessionID:      creatingID,
		containerName:  creatingName,
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	retiringSession := &terminalSession{
		SessionState:   workerbase.SessionState{Ready: closedReady, Destroying: true},
		sessionID:      retiringID,
		containerName:  retiringName,
		volumeKey:      strings.Repeat("b", 64),
		volumeLease:    "lease-retiring",
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	manager.pool.PutLocked(inflightID, inflightSession)
	manager.pool.ReserveCapacityLocked(inflightSession)
	manager.pool.PutLocked(creatingID, creatingSession)
	manager.pool.ReserveCapacityLocked(creatingSession)
	manager.retiringVolumes[retiringID] = retiringSession
	manager.pool.Unlock()

	manager.Recover(context.Background(), nil)

	if !removed[orphanName] {
		t.Fatalf("expected orphan container %s to be removed: %#v", orphanName, removed)
	}
	if removed[inflightName] || removed[creatingName] || removed[retiringName] {
		t.Fatalf("orphan cleanup removed protected container: %#v", removed)
	}
	if manager.ActiveSessionCount() != 2 {
		t.Fatalf("protected sessions were evicted: active=%d, want 2", manager.ActiveSessionCount())
	}
}

func TestTerminalRecoveryEvictsVolumeBackedSessionViaRetiringVolumes(t *testing.T) {
	originalDocker := runDockerCommand
	originalRelease := releaseVolume
	t.Cleanup(func() {
		runDockerCommand = originalDocker
		releaseVolume = originalRelease
	})

	sessionID := "owner-a:vol-evict"
	name := terminalSessionResourceName(sessionID)
	volumeKey := strings.Repeat("c", 64)

	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		switch args[0] {
		case "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case "rm":
			return dockerCommandResult{ExitCode: 0}
		default:
			return dockerCommandResult{ExitCode: 0}
		}
	}

	failRelease := true
	releasedLeases := 0
	releaseVolume = func(_ context.Context, _ string) error {
		if failRelease {
			return errors.New("sync failed")
		}
		releasedLeases++
		return nil
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{PreserveOnClose: true})
	defer manager.Close()

	ready := make(chan struct{})
	close(ready)
	manager.pool.Lock()
	session := &terminalSession{
		SessionState:   workerbase.SessionState{Ready: ready},
		sessionID:      sessionID,
		containerName:  name,
		volumeKey:      volumeKey,
		volumeLease:    "lease-1",
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	manager.pool.PutLocked(sessionID, session)
	manager.pool.ReserveCapacityLocked(session)
	manager.pool.Unlock()

	// Evict via recovery with no candidates while volume release fails.
	manager.Recover(context.Background(), nil)

	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("expected capacity reservation held while volume release pending, active=%d", manager.ActiveSessionCount())
	}
	var coded *workerbase.CodedError
	if _, _, err := manager.claimSession(sessionID, time.Now().Add(time.Minute), true, volumeKey); !errors.As(err, &coded) || coded.Code() != workerbase.CodeSessionBusy {
		t.Fatalf("expected CodeSessionBusy while retiringVolumes tracks session, got %v", err)
	}

	// Once release succeeds, janitor retry clears retiringVolumes and releases reservation.
	failRelease = false
	manager.releaseUnusedVolumes()
	if releasedLeases != 1 || manager.ActiveSessionCount() != 0 {
		t.Fatalf("expected volume released and reservation freed: released=%d active=%d", releasedLeases, manager.ActiveSessionCount())
	}
}

func TestTerminalSessionNonCreatorAwaitReadyReleasesInflightWhenInactive(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	runDockerCommand = func(_ context.Context, _ ...string) dockerCommandResult {
		return dockerCommandResult{ExitCode: 0}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		SessionMaxInflight: 4,
	})
	defer manager.Close()

	ready := make(chan struct{})
	session := &terminalSession{
		SessionState:   workerbase.SessionState{Inflight: 1, Ready: ready},
		sessionID:      "owner-a:non-creator-inactive",
		containerName:  terminalSessionResourceName("owner-a:non-creator-inactive"),
		leaseExpiresAt: time.Now().Add(time.Minute),
	}
	manager.pool.Lock()
	manager.pool.PutLocked(session.sessionID, session)
	manager.pool.ReserveCapacityLocked(session)
	manager.pool.Unlock()

	// Non-creator waiter claims the session (Inflight becomes 2) and waits on Ready.
	claimed, created, err := manager.claimSession(session.sessionID, time.Now().Add(time.Minute), false, "")
	if err != nil || created || claimed != session {
		t.Fatalf("claimSession failed: claimed=%v created=%t err=%v", claimed, created, err)
	}

	waitErrCh := make(chan error, 1)
	go func() {
		waitErrCh <- manager.awaitSessionReady(context.Background(), claimed, false)
	}()

	// Creator releases and destroys the session (Inflight drops 2 -> 1, Destroying=true), then closes Ready.
	manager.pool.ReleaseAndDestroy(session.sessionID)
	close(ready)

	err = <-waitErrCh
	var coded *workerbase.CodedError
	if !errors.As(err, &coded) || coded.Code() != workerbase.CodeSessionNotFound {
		t.Fatalf("expected CodeSessionNotFound, got %v", err)
	}

	manager.pool.Lock()
	inflight := session.Inflight
	_, stillInPool := manager.pool.GetLocked(session.sessionID)
	manager.pool.Unlock()
	if inflight != 0 || stillInPool || manager.ActiveSessionCount() != 0 {
		t.Fatalf("non-creator leaked inflight or session: inflight=%d stillInPool=%t active=%d", inflight, stillInPool, manager.ActiveSessionCount())
	}
}

func TestTerminalSessionConcurrentCreateAndRecoveryContainerIPRace(t *testing.T) {
	original := runDockerCommand
	t.Cleanup(func() { runDockerCommand = original })

	sessionID := "owner-a:race-ip"
	name := terminalSessionResourceName(sessionID)
	hash := workerbase.SessionIDHash(sessionID)

	createReadyToFinish := make(chan struct{})
	inInspectIP := make(chan struct{}, 1)
	runDockerCommand = func(_ context.Context, args ...string) dockerCommandResult {
		joined := strings.Join(args, " ")
		switch {
		case args[0] == "create" || args[0] == "start" || args[0] == "rm" || args[0] == "exec":
			return dockerCommandResult{ExitCode: 0}
		case args[0] == "inspect" && strings.Contains(joined, "NetworkSettings.Networks"):
			select {
			case inInspectIP <- struct{}{}:
			default:
			}
			<-createReadyToFinish
			return dockerCommandResult{ExitCode: 0, Stdout: "172.20.0.15\n"}
		case args[0] == "inspect":
			return dockerCommandResult{ExitCode: 0, Stdout: fmt.Sprintf("{\"%s\":\"%s\",\"%s\":\"1\"}\trunning\n", terminalExecSessionLabelKey, hash, terminalExecSchemaLabelKey)}
		case strings.Contains(joined, "label="+terminalExecSessionLabelKey+"="+hash):
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		case args[0] == "ps":
			return dockerCommandResult{ExitCode: 0, Stdout: name + "\n"}
		default:
			return dockerCommandResult{ExitCode: 0}
		}
	}

	manager := newTerminalSessionManager(terminalSessionManagerConfig{
		DockerNetwork:      terminalProxyDockerNetwork,
		PreserveOnClose:    true,
		SessionMaxInflight: 2,
	})
	defer manager.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = manager.Execute(context.Background(), workerbase.TerminalExecPayload{
			Command:         "echo ok",
			SessionID:       sessionID,
			CreateIfMissing: true,
		})
	}()
	<-inInspectIP
	close(createReadyToFinish)
	go func() {
		defer wg.Done()
		manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{{
			SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
		}})
	}()
	wg.Wait()
}
