package runner

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

func TestE2BTerminalRecoveryMetadataUsesFullHashWithoutSessionID(t *testing.T) {
	sessionID := "owner-secret:session-secret"
	metadata := terminalSessionMetadata(sessionID)
	hash := metadata[terminalSessionMetadataKey]
	if len(hash) != 64 || strings.Contains(hash, "owner-secret") || hash != workerbase.SessionIDHash(sessionID) {
		t.Fatalf("metadata exposed or did not deterministically map the session: %#v", metadata)
	}
	if metadata[terminalSessionSchemaKey] != terminalSessionSchemaVersion ||
		metadata[terminalSessionWorkerMetadataKey] != terminalSessionWorkerMetadata {
		t.Fatalf("metadata markers missing: %#v", metadata)
	}
}

func TestE2BTerminalRecoveryUsesMetadataAndFreshConnection(t *testing.T) {
	sessionID := "owner-a:session-a"
	wantMetadata := terminalSessionMetadata(sessionID)
	var listedMetadata map[string]string
	var connectedID string
	var connectedTimeout int
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, metadata map[string]string) ([]e2b.SandboxInfo, error) {
			listedMetadata = metadata
			return []e2b.SandboxInfo{{
				ID:       "sandbox-a",
				State:    "running",
				Metadata: wantMetadata,
			}}, nil
		},
		connectFn: func(_ context.Context, sandboxID string, timeout int) (*e2b.Sandbox, error) {
			connectedID = sandboxID
			connectedTimeout = timeout
			return &e2b.Sandbox{ID: sandboxID, Domain: "e2b.app", AccessToken: "fresh-token"}, nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	manager.pool.SetPreserveOnClose(true)
	defer manager.Close()

	lease := time.Now().Add(10 * time.Minute).Truncate(time.Millisecond)
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli()},
	})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if listedMetadata[terminalSessionMetadataKey] != wantMetadata[terminalSessionMetadataKey] ||
		listedMetadata[terminalSessionSchemaKey] != terminalSessionSchemaVersion {
		t.Fatalf("unexpected metadata filter: %#v", listedMetadata)
	}
	if connectedID != "sandbox-a" || connectedTimeout < 599 || connectedTimeout > 601 {
		t.Fatalf("unexpected reconnect: id=%q timeout=%d", connectedID, connectedTimeout)
	}
	manager.pool.Lock()
	recovered, _ := manager.pool.GetLocked(sessionID)
	manager.pool.Unlock()
	if recovered == nil || recovered.sandbox.AccessToken != "fresh-token" ||
		!recovered.confirmedLeaseExpiresAt.Equal(lease) || recovered.Inflight != 0 {
		t.Fatalf("unexpected recovered session: %#v", recovered)
	}
}

func TestE2BTerminalRecoveryRejectsDuplicateMetadataMatches(t *testing.T) {
	sessionID := "owner-a:session-duplicate"
	metadata := terminalSessionMetadata(sessionID)
	connectCalled := false
	killed := map[string]bool{}
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			return []e2b.SandboxInfo{
				{ID: "sandbox-a", Metadata: metadata},
				{ID: "sandbox-b", Metadata: metadata},
			}, nil
		},
		connectFn: func(_ context.Context, sandboxID string, timeout int) (*e2b.Sandbox, error) {
			connectCalled = true
			return nil, nil
		},
		killFn: func(_ context.Context, sandboxID string) error {
			killed[sandboxID] = true
			return nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	defer manager.Close()

	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()},
	})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if connectCalled {
		t.Fatal("duplicate metadata matches must not reconnect to an arbitrary sandbox")
	}
	if !killed["sandbox-a"] || !killed["sandbox-b"] {
		t.Fatalf("duplicate sandboxes were not isolated: %#v", killed)
	}
}

func TestE2BTerminalRecoveryNeverKillsNonCandidateSandbox(t *testing.T) {
	sessionID := "owner-a:session-safe-filter"
	killCalled := false
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			return []e2b.SandboxInfo{{
				ID: "unrelated-sandbox",
				Metadata: map[string]string{
					terminalSessionMetadataKey: "different-hash",
					terminalSessionSchemaKey:   terminalSessionSchemaVersion,
				},
			}}, nil
		},
		killFn: func(_ context.Context, _ string) error {
			killCalled = true
			return nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: sessionID, LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
	}})
	if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery result: %#v", results)
	}
	if killCalled {
		t.Fatal("non-candidate E2B sandbox was killed")
	}
}

func TestE2BTerminalCreationAddsRecoveryMetadata(t *testing.T) {
	var metadata map[string]string
	backend := &fakeE2BBackend{
		createWithMetadataFn: func(_ context.Context, _ string, _ int, values map[string]string) (*e2b.Sandbox, error) {
			metadata = values
			return &e2b.Sandbox{ID: "sandbox-created", Domain: "test"}, nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	defer manager.Close()

	result, err := manager.Execute(context.Background(), workerbase.TerminalExecPayload{
		Command:         "pwd",
		SessionID:       "owner-a:session-create",
		CreateIfMissing: true,
		LeaseTTLSec:     intPointer(10),
	})
	if err != nil {
		t.Fatalf("create terminal session: %v", err)
	}
	if !result.Created || metadata[terminalSessionWorkerMetadataKey] != terminalSessionWorkerMetadata ||
		metadata[terminalSessionMetadataKey] != workerbase.SessionIDHash("owner-a:session-create") ||
		metadata[terminalSessionSchemaKey] != terminalSessionSchemaVersion {
		t.Fatalf("unexpected recovery metadata: %#v", metadata)
	}
}

func TestE2BTerminalRecoveryIsIdempotent(t *testing.T) {
	sessionID := "owner-a:session-idempotent"
	metadata := terminalSessionMetadata(sessionID)
	listCalls := 0
	connectCalls := 0
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			listCalls++
			return []e2b.SandboxInfo{{ID: "sandbox-a", Metadata: metadata}}, nil
		},
		connectFn: func(_ context.Context, sandboxID string, _ int) (*e2b.Sandbox, error) {
			connectCalls++
			return &e2b.Sandbox{ID: sandboxID, AccessToken: "fresh-token"}, nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	defer manager.Close()
	lease := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	candidates := []*registryv1.TerminalSessionRecoveryCandidate{{SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli()}}
	for range 2 {
		results := manager.Recover(context.Background(), candidates)
		if len(results) != 1 || results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_RECOVERED {
			t.Fatalf("unexpected recovery result: %#v", results)
		}
	}
	if listCalls != 1 || connectCalls != 2 || manager.ActiveSessionCount() != 1 {
		t.Fatalf("recovery must re-verify remote sandbox without duplicating reservations: list=%d connect=%d active=%d", listCalls, connectCalls, manager.ActiveSessionCount())
	}
	// Dropping the candidate on a subsequent reconnect must evict the in-memory session.
	manager.Recover(context.Background(), nil)
	if manager.ActiveSessionCount() != 0 {
		t.Fatalf("expected dropped session to release active reservation, got %d", manager.ActiveSessionCount())
	}
}

func TestE2BTerminalRecoveryReportsMissingAndSkipsExpiredCandidate(t *testing.T) {
	listCalls := 0
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			listCalls++
			return nil, nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
	defer manager.Close()
	results := manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: "owner-a:session-missing", LeaseExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli()},
		{SessionId: "owner-a:session-expired", LeaseExpiresUnixMs: time.Now().Add(-time.Minute).UnixMilli()},
	})
	if results[0].GetStatus() != registryv1.TerminalSessionRecoveryResult_MISSING ||
		results[1].GetStatus() != registryv1.TerminalSessionRecoveryResult_INVALID {
		t.Fatalf("unexpected recovery results: %#v", results)
	}
	if listCalls != 1 || manager.ActiveSessionCount() != 0 {
		t.Fatalf("expired candidate contacted E2B or consumed capacity: list=%d active=%d", listCalls, manager.ActiveSessionCount())
	}
}

func TestConcurrentE2BTerminalRecoveryUsesOneReservation(t *testing.T) {
	sessionID := "owner-a:session-concurrent"
	metadata := terminalSessionMetadata(sessionID)
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			return []e2b.SandboxInfo{{ID: "sandbox-a", Metadata: metadata}}, nil
		},
		connectFn: func(_ context.Context, sandboxID string, _ int) (*e2b.Sandbox, error) {
			return &e2b.Sandbox{ID: sandboxID, AccessToken: "fresh-token"}, nil
		},
	}
	manager := newTestTerminalManager(backend, 1)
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

func TestE2BTerminalRecoveryNoDeadlockWhenSessionMutatedDuringConnect(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(manager *terminalSessionManager, sessionID string)
		wantStatus registryv1.TerminalSessionRecoveryResult_Status
	}{
		{
			name: "evicted_during_connect",
			mutate: func(manager *terminalSessionManager, sessionID string) {
				manager.pool.Evict(sessionID)
			},
			wantStatus: registryv1.TerminalSessionRecoveryResult_RECOVERED,
		},
		{
			name: "marked_destroying_during_connect",
			mutate: func(manager *terminalSessionManager, sessionID string) {
				manager.pool.Lock()
				if existing, ok := manager.pool.GetLocked(sessionID); ok && existing != nil {
					manager.pool.MarkDestroyingLocked(existing)
				}
				manager.pool.Unlock()
			},
			wantStatus: registryv1.TerminalSessionRecoveryResult_INVALID,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionID := "owner-a:session-" + tc.name
			metadata := terminalSessionMetadata(sessionID)
			var manager *terminalSessionManager
			var mutated atomic.Bool
			backend := &fakeE2BBackend{
				listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
					return []e2b.SandboxInfo{{ID: "sandbox-1", Metadata: metadata}}, nil
				},
				connectFn: func(_ context.Context, sandboxID string, _ int) (*e2b.Sandbox, error) {
					if mutated.CompareAndSwap(false, true) {
						tc.mutate(manager, sessionID)
					}
					return &e2b.Sandbox{ID: sandboxID, Domain: "e2b.app", AccessToken: "fresh-token"}, nil
				},
			}
			manager = newTestTerminalManager(backend, 2)
			defer manager.Close()

			ready := make(chan struct{})
			close(ready)
			lease := time.Now().Add(5 * time.Minute).Truncate(time.Millisecond)
			manager.pool.Lock()
			session := &terminalSession{
				SessionState:            workerbase.SessionState{Ready: ready},
				sessionID:               sessionID,
				sandbox:                 &e2b.Sandbox{ID: "sandbox-1", Domain: "e2b.app"},
				desiredLeaseExpiresAt:   lease,
				confirmedLeaseExpiresAt: lease,
				remoteTimeoutExpiresAt:  lease,
			}
			manager.pool.PutLocked(sessionID, session)
			manager.pool.ReserveCapacityLocked(session)
			manager.pool.Unlock()

			done := make(chan []*registryv1.TerminalSessionRecoveryResult, 1)
			go func() {
				done <- manager.Recover(context.Background(), []*registryv1.TerminalSessionRecoveryCandidate{
					{SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli()},
				})
			}()

			select {
			case results := <-done:
				if len(results) != 1 || results[0].GetStatus() != tc.wantStatus {
					t.Fatalf("got status %v, want %v", results, tc.wantStatus)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("recoverOne deadlocked when session changed during Connect")
			}
		})
	}
}

func TestE2BTerminalRecoveryCanceledSkipsOrphanEvictionAndProtectsInflight(t *testing.T) {
	sessionIdle := "owner-a:idle"
	sessionInflight := "owner-a:inflight"
	runStarted := make(chan struct{}, 1)
	runRelease := make(chan struct{})
	backend := &fakeE2BBackend{
		listFn: func(ctx context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			return nil, ctx.Err()
		},
		runFn: func(ctx context.Context, _ *e2b.Sandbox, command string, _ int) (e2b.CommandResult, error) {
			if command == "sleep 10" {
				runStarted <- struct{}{}
				select {
				case <-ctx.Done():
					return e2b.CommandResult{}, ctx.Err()
				case <-runRelease:
				}
			}
			return e2b.CommandResult{Stdout: command, ExitCode: 0}, nil
		},
	}
	manager := newTestTerminalManager(backend, 4)
	defer manager.Close()

	// Seed an idle session.
	if _, err := manager.Execute(context.Background(), workerbase.TerminalExecPayload{
		Command:         "echo seed",
		SessionID:       sessionIdle,
		CreateIfMissing: true,
	}); err != nil {
		t.Fatalf("seed idle session: %v", err)
	}

	// Canceled recovery must NOT evict the idle session.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	manager.Recover(canceledCtx, nil)
	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("canceled recovery evicted idle session: active=%d", manager.ActiveSessionCount())
	}

	// Start an in-flight command on another session.
	errCh := make(chan error, 1)
	go func() {
		_, err := manager.Execute(context.Background(), workerbase.TerminalExecPayload{
			Command:         "sleep 10",
			SessionID:       sessionInflight,
			CreateIfMissing: true,
		})
		errCh <- err
	}()
	<-runStarted

	// Active recovery with no candidates must evict idle session but preserve in-flight session.
	manager.Recover(context.Background(), nil)
	if manager.ActiveSessionCount() != 1 {
		t.Fatalf("expected only idle session evicted and inflight preserved, active=%d", manager.ActiveSessionCount())
	}

	close(runRelease)
	if err := <-errCh; err != nil {
		t.Fatalf("inflight command failed: %v", err)
	}
}

func TestE2BConcurrentExecuteResourceAndRecoverySandboxRace(t *testing.T) {
	sessionID := "owner-a:race-sandbox"
	metadata := terminalSessionMetadata(sessionID)
	var tokenCounter atomic.Int64
	backend := &fakeE2BBackend{
		listFn: func(_ context.Context, _ map[string]string) ([]e2b.SandboxInfo, error) {
			return []e2b.SandboxInfo{{ID: "sandbox-race", Metadata: metadata}}, nil
		},
		connectFn: func(_ context.Context, sandboxID string, _ int) (*e2b.Sandbox, error) {
			n := tokenCounter.Add(1)
			return &e2b.Sandbox{ID: sandboxID, Domain: "e2b.app", AccessToken: "tok-" + string(rune('a'+n%26))}, nil
		},
		runFn: func(_ context.Context, sandbox *e2b.Sandbox, command string, _ int) (e2b.CommandResult, error) {
			if sandbox == nil || sandbox.ID == "" {
				return e2b.CommandResult{}, context.Canceled
			}
			if strings.Contains(command, "mimetypes") {
				return e2b.CommandResult{Stdout: `{"mime_type":"text/plain","size_bytes":2}`, ExitCode: 0}, nil
			}
			return e2b.CommandResult{Stdout: "ok", ExitCode: 0}, nil
		},
	}
	manager := newTestTerminalManager(backend, 2)
	defer manager.Close()

	if _, err := manager.Execute(context.Background(), workerbase.TerminalExecPayload{
		Command:         "init",
		SessionID:       sessionID,
		CreateIfMissing: true,
		LeaseTTLSec:     intPointer(60),
	}); err != nil {
		t.Fatalf("init session: %v", err)
	}

	lease := time.Now().Add(2 * time.Minute).Truncate(time.Millisecond)
	candidates := []*registryv1.TerminalSessionRecoveryCandidate{{
		SessionId: sessionID, LeaseExpiresUnixMs: lease.UnixMilli(),
	}}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = manager.Execute(context.Background(), workerbase.TerminalExecPayload{
				Command:   "echo hi",
				SessionID: sessionID,
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = manager.ResolveResource(context.Background(), workerbase.TerminalResourcePayload{
				SessionID: sessionID,
				FilePath:  "/tmp/demo.txt",
				Action:    workerbase.ActionRead,
			})
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			manager.Recover(context.Background(), candidates)
		}
	}()
	wg.Wait()
}

func intPointer(value int) *int { return &value }
