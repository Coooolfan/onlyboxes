package workerbase

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

type testPoolSession struct {
	SessionState
	id          string
	needsClean  bool
	destroyed   bool
	retired     bool
	cleanedUp   bool
}

func TestSessionPoolEvictSkipsInflightCreatingAndDestroying(t *testing.T) {
	closedReady := make(chan struct{})
	close(closedReady)
	openReady := make(chan struct{})

	pool := NewSessionPool(SessionPoolConfig[*testPoolSession]{
		MaxActiveSessions:  10,
		SessionMaxInflight: 4,
		State:              func(s *testPoolSession) *SessionState { return &s.SessionState },
		OnDestroy:          func(s *testPoolSession) { s.destroyed = true },
		OnRetire:           func(_ string, s *testPoolSession) { s.retired = true },
	})
	defer pool.Close()

	inflight := &testPoolSession{
		SessionState: SessionState{Inflight: 1, Ready: closedReady},
		id:           "inflight",
	}
	creating := &testPoolSession{
		SessionState: SessionState{Inflight: 0, Ready: openReady},
		id:           "creating",
	}
	destroying := &testPoolSession{
		SessionState: SessionState{Inflight: 0, Ready: closedReady, Destroying: true},
		id:           "destroying",
	}
	idle := &testPoolSession{
		SessionState: SessionState{Inflight: 0, Ready: closedReady},
		id:           "idle",
	}

	pool.Lock()
	for _, s := range []*testPoolSession{inflight, creating, destroying, idle} {
		pool.PutLocked(s.id, s)
		pool.ReserveCapacityLocked(s)
	}
	pool.Unlock()

	if got := pool.ActiveSessionCount(); got != 4 {
		t.Fatalf("active count=%d, want 4", got)
	}

	// Direct Evict must skip inflight, creating, and already-destroying sessions.
	pool.Evict("inflight")
	pool.Evict("creating")
	pool.Evict("destroying")
	if got := pool.ActiveSessionCount(); got != 4 {
		t.Fatalf("evict removed non-evictable session: active=%d, want 4", got)
	}

	// EvictOrphans keeping nothing must evict only the idle, ready, non-destroying session.
	pool.EvictOrphans(nil)

	if got := pool.ActiveSessionCount(); got != 3 {
		t.Fatalf("active count after EvictOrphans=%d, want 3", got)
	}
	if !idle.Destroying || !idle.destroyed || !idle.retired || idle.CapacityReserved {
		t.Fatalf("idle session was not properly evicted: %+v", idle)
	}
	pool.Lock()
	_, hasInflight := pool.GetLocked("inflight")
	_, hasCreating := pool.GetLocked("creating")
	_, hasDestroying := pool.GetLocked("destroying")
	_, hasIdle := pool.GetLocked("idle")
	pool.Unlock()
	if !hasInflight || !hasCreating || !hasDestroying || hasIdle {
		t.Fatalf("unexpected pool membership: inflight=%t creating=%t destroying=%t idle=%t", hasInflight, hasCreating, hasDestroying, hasIdle)
	}
}

func TestSessionPoolEvictDefersReservationReleaseWhenCleanupNeeded(t *testing.T) {
	closedReady := make(chan struct{})
	close(closedReady)

	var pool *SessionPool[*testPoolSession]
	var releaseInCleanup atomic.Bool
	pool = NewSessionPool(SessionPoolConfig[*testPoolSession]{
		MaxActiveSessions:  2,
		SessionMaxInflight: 1,
		State:              func(s *testPoolSession) *SessionState { return &s.SessionState },
		OnDestroy:          func(s *testPoolSession) { s.destroyed = true },
		OnRetire:           func(_ string, s *testPoolSession) { s.retired = true },
		NeedsEvictCleanup:  func(s *testPoolSession) bool { return s.needsClean },
		Cleanup: func(s *testPoolSession) {
			s.cleanedUp = true
			if releaseInCleanup.Load() {
				pool.ReleaseReservation(s)
			}
		},
	})
	defer pool.Close()

	s1 := &testPoolSession{
		SessionState: SessionState{Ready: closedReady},
		id:           "vol-keep-reserved",
		needsClean:   true,
	}
	s2 := &testPoolSession{
		SessionState: SessionState{Ready: closedReady},
		id:           "vol-release",
		needsClean:   true,
	}

	pool.Lock()
	pool.PutLocked(s1.id, s1)
	pool.ReserveCapacityLocked(s1)
	pool.PutLocked(s2.id, s2)
	pool.ReserveCapacityLocked(s2)
	pool.Unlock()

	// Cleanup does not release reservation yet (simulating failed volume sync).
	pool.Evict(s1.id)
	if !s1.Destroying || !s1.destroyed || !s1.retired || !s1.cleanedUp {
		t.Fatalf("expected destroy+retire+cleanup on s1: %+v", s1)
	}
	if !s1.CapacityReserved || pool.ActiveSessionCount() != 2 {
		t.Fatalf("expected reservation to stay held until cleanup succeeds: reserved=%t active=%d", s1.CapacityReserved, pool.ActiveSessionCount())
	}

	// Cleanup releases reservation when it succeeds.
	releaseInCleanup.Store(true)
	pool.EvictOrphans(nil)
	if !s2.cleanedUp || s2.CapacityReserved || pool.ActiveSessionCount() != 1 {
		t.Fatalf("expected s2 reservation released by cleanup: cleaned=%t reserved=%t active=%d", s2.cleanedUp, s2.CapacityReserved, pool.ActiveSessionCount())
	}
}

func TestRunTerminalRecoverySkipsRemainingAndCleanupOrphansOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var recoveredCalls int
	var expiredCalls int
	var cleanupCalls int
	future := time.Now().Add(time.Minute).UnixMilli()
	past := time.Now().Add(-time.Minute).UnixMilli()

	RunTerminalRecovery(ctx, []*registryv1.TerminalSessionRecoveryCandidate{
		{SessionId: "s1", LeaseExpiresUnixMs: future},
		{SessionId: "s2", LeaseExpiresUnixMs: future},
		{SessionId: "s3", LeaseExpiresUnixMs: past},
	}, TerminalRecoveryHooks{
		ExecutorKind: "test",
		RecoverOne: func(_ context.Context, sessionID string, _ time.Time) (registryv1.TerminalSessionRecoveryResult_Status, int) {
			recoveredCalls++
			cancel()
			return registryv1.TerminalSessionRecoveryResult_RECOVERED, 1
		},
		OnExpired: func(_ string) {
			expiredCalls++
		},
		CleanupOrphans: func(_ context.Context, _ map[string]struct{}) (int, int) {
			cleanupCalls++
			return 0, 0
		},
	})

	if recoveredCalls != 1 {
		t.Fatalf("expected loop to stop after cancel, got recoveredCalls=%d", recoveredCalls)
	}
	if expiredCalls != 0 {
		t.Fatalf("expected OnExpired to be skipped after cancel, got %d", expiredCalls)
	}
	if cleanupCalls != 0 {
		t.Fatalf("expected CleanupOrphans to be skipped after cancel, got %d", cleanupCalls)
	}
}

func TestRecoverTerminalSessionsWithTimeoutReturnsErrorWhenCanceledImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results, err := RecoverTerminalSessionsWithTimeout(
		ctx,
		time.Second,
		[]*registryv1.TerminalSessionRecoveryCandidate{{SessionId: "s1"}},
		func(_ context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
			return []*registryv1.TerminalSessionRecoveryResult{}
		},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got results=%v err=%v", results, err)
	}
	if results != nil {
		t.Fatalf("expected nil results on canceled recovery, got %v", results)
	}
}
