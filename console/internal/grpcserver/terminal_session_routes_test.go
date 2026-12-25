package grpcserver

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
)

// fakeTerminalSessionRouteStore wraps a real store and allows injecting
// failures for specific operations. It implements terminalSessionRouteStore.
type fakeTerminalSessionRouteStore struct {
	mu                 sync.Mutex
	inner              *registry.Store
	upsertErr          error
	deleteErr          error
	deleteByNodeErr    error
	deleteExpiredErr   error
	loadErr            error
	upsertCallCount    int
	deleteCallCount    int
	deleteByNodeCount  int
	deleteExpiredCount int
	loadCallCount      int
	lastUpsertRoute    registry.TerminalSessionRoute
	lastDeleteRefs     []registry.TerminalSessionRouteRef
	lastDeleteNodeID   string
}

func (f *fakeTerminalSessionRouteStore) GetTerminalSessionRoute(ctx context.Context, ownerID string, sessionID string) (registry.TerminalSessionRoute, bool, error) {
	return f.inner.GetTerminalSessionRoute(ctx, ownerID, sessionID)
}

func (f *fakeTerminalSessionRouteStore) LoadActiveTerminalSessionRoutes(ctx context.Context, nowUnixMs int64) ([]registry.TerminalSessionRoute, error) {
	f.mu.Lock()
	f.loadCallCount++
	err := f.loadErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.inner.LoadActiveTerminalSessionRoutes(ctx, nowUnixMs)
}

func (f *fakeTerminalSessionRouteStore) ListActiveTerminalSessionRoutesByOwner(ctx context.Context, ownerID string, nowUnixMs int64) ([]registry.TerminalSessionRoute, error) {
	return f.inner.ListActiveTerminalSessionRoutesByOwner(ctx, ownerID, nowUnixMs)
}

func (f *fakeTerminalSessionRouteStore) ListActiveTerminalSessionRoutesByNode(ctx context.Context, nodeID string, nowUnixMs int64) ([]registry.TerminalSessionRoute, error) {
	return f.inner.ListActiveTerminalSessionRoutesByNode(ctx, nodeID, nowUnixMs)
}

func (f *fakeTerminalSessionRouteStore) TouchTerminalSessionRouteLastUsed(ctx context.Context, ownerID string, sessionID string, nodeID string, nowUnixMs int64) (bool, error) {
	return f.inner.TouchTerminalSessionRouteLastUsed(ctx, ownerID, sessionID, nodeID, nowUnixMs)
}

func (f *fakeTerminalSessionRouteStore) DeleteTerminalSessionRouteByOwnerAndSession(ctx context.Context, ownerID string, sessionID string) (bool, error) {
	f.mu.Lock()
	f.deleteCallCount++
	err := f.deleteErr
	f.mu.Unlock()
	if err != nil {
		return false, err
	}
	return f.inner.DeleteTerminalSessionRouteByOwnerAndSession(ctx, ownerID, sessionID)
}

func (f *fakeTerminalSessionRouteStore) UpsertConfirmedTerminalSessionRoute(ctx context.Context, route registry.TerminalSessionRoute) error {
	f.mu.Lock()
	f.upsertCallCount++
	f.lastUpsertRoute = route
	err := f.upsertErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.inner.UpsertConfirmedTerminalSessionRoute(ctx, route)
}

func (f *fakeTerminalSessionRouteStore) DeleteTerminalSessionRoute(ctx context.Context, ownerID string, sessionID string, expectedNodeID string) (bool, error) {
	f.mu.Lock()
	f.deleteCallCount++
	err := f.deleteErr
	f.mu.Unlock()
	if err != nil {
		return false, err
	}
	return f.inner.DeleteTerminalSessionRoute(ctx, ownerID, sessionID, expectedNodeID)
}

func (f *fakeTerminalSessionRouteStore) DeleteTerminalSessionRoutes(ctx context.Context, routes []registry.TerminalSessionRouteRef) error {
	f.mu.Lock()
	f.deleteCallCount++
	f.lastDeleteRefs = routes
	err := f.deleteErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.inner.DeleteTerminalSessionRoutes(ctx, routes)
}

func (f *fakeTerminalSessionRouteStore) DeleteTerminalSessionRoutesByNode(ctx context.Context, nodeID string) (int64, error) {
	f.mu.Lock()
	f.deleteByNodeCount++
	f.lastDeleteNodeID = nodeID
	err := f.deleteByNodeErr
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return f.inner.DeleteTerminalSessionRoutesByNode(ctx, nodeID)
}

func (f *fakeTerminalSessionRouteStore) DeleteExpiredTerminalSessionRoutes(ctx context.Context, nowUnixMs int64) (int64, error) {
	f.mu.Lock()
	f.deleteExpiredCount++
	err := f.deleteExpiredErr
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return f.inner.DeleteExpiredTerminalSessionRoutes(ctx, nowUnixMs)
}

func (f *fakeTerminalSessionRouteStore) setUpsertErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upsertErr = err
}

func (f *fakeTerminalSessionRouteStore) setDeleteErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteErr = err
}

func (f *fakeTerminalSessionRouteStore) setUpsertCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upsertCallCount
}

func (f *fakeTerminalSessionRouteStore) setDeleteCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deleteCallCount
}

func newFakeRouteStore(t testing.TB) *fakeTerminalSessionRouteStore {
	t.Helper()
	return &fakeTerminalSessionRouteStore{
		inner: registrytest.NewStore(t),
	}
}

// ---- Persistence fault tests ----

func TestCommitConfirmedRouteFailsOnStoreError(t *testing.T) {
	store := newFakeRouteStore(t)
	registrytest.SeedAccount(t, store.inner, "owner-a")
	registrytest.SeedWorker(t, store.inner, "node-a")
	svc := NewRegistryService(store.inner, 5, 15)
	svc.terminalRouteStore = store
	base := time.Unix(1_700_700_000, 0)
	svc.nowFn = func() time.Time { return base }

	nodeID, reservationID := svc.reserveTerminalSessionRoute("obx:owner-a:session-fault", "node-a", base)
	if reservationID == 0 {
		t.Fatal("expected non-zero reservation ID")
	}

	store.setUpsertErr(errors.New("disk full"))
	confirmed, err := svc.commitConfirmedTerminalSessionRoute(
		"obx:owner-a:session-fault",
		nodeID,
		reservationID,
		base.Add(10*time.Minute).UnixMilli(),
		base,
	)
	if err == nil {
		t.Fatal("expected persistence error from commit")
	}
	if confirmed {
		t.Fatal("route must not be confirmed when persistence fails")
	}

	svc.terminalRoutesMu.RLock()
	res, exists := svc.terminalRouteReservations["obx:owner-a:session-fault"]
	svc.terminalRoutesMu.RUnlock()
	if !exists || res.ReservationID == 0 {
		t.Fatal("reservation must not be cleared when persistence fails")
	}
	if _, persisted, err := store.inner.GetTerminalSessionRoute(context.Background(), "owner-a", "session-fault"); err != nil || persisted {
		t.Fatalf("route must not be persisted when commit fails: persisted=%v err=%v", persisted, err)
	}
}

func TestRecoveryReportFailsOnStoreError(t *testing.T) {
	store := newFakeRouteStore(t)
	registrytest.SeedAccount(t, store.inner, "owner-a")
	registrytest.SeedWorker(t, store.inner, "node-a")
	svc := NewRegistryService(store.inner, 5, 15)
	svc.terminalRouteStore = store
	base := time.Unix(1_700_710_000, 0)
	svc.nowFn = func() time.Time { return base }

	svc.bindTerminalSessionRoute("obx:owner-a:session-recovery-fault", "node-a", base)
	svc.updateTerminalSessionRouteLease("obx:owner-a:session-recovery-fault", "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)

	store.setDeleteErr(errors.New("disk full"))
	err := svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: "obx:owner-a:session-recovery-fault", Status: registryv1.TerminalSessionRecoveryResult_MISSING},
		},
	}, base.Add(time.Second))
	if err == nil {
		t.Fatal("expected persistence error from recovery report")
	}

	if _, stillExists := svc.terminalSessionRouteSnapshot("obx:owner-a:session-recovery-fault", base.Add(time.Second)); !stillExists {
		t.Fatal("route must not be deleted when persistence fails")
	}
}

// ---- ABA tests ----

func TestLateCommandResultDoesNotConfirmReassignedRoute(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_720_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-aba")

	nodeID, reservationID := svc.reserveTerminalSessionRoute(scopedID, "node-a", base)
	if reservationID == 0 {
		t.Fatal("expected non-zero reservation ID")
	}

	// Simulate the route being reassigned to a different worker before the
	// late result arrives.
	svc.bindTerminalSessionRoute(scopedID, "node-b", base.Add(time.Second))

	confirmed, err := svc.commitConfirmedTerminalSessionRoute(
		scopedID,
		nodeID,
		reservationID,
		base.Add(10*time.Minute).UnixMilli(),
		base.Add(2*time.Second),
	)
	if err != nil {
		t.Fatalf("commit should not error on ABA mismatch: %v", err)
	}
	if confirmed {
		t.Fatal("late result must not confirm a route reassigned to another worker")
	}

	route, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Second))
	if !ok || route.NodeID != "node-b" {
		t.Fatalf("route should still belong to node-b, got %#v ok=%v", route, ok)
	}
}

func TestStaleReservationClearDoesNotDeleteConfirmedRoute(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_730_000, 0)
	svc.nowFn = func() time.Time { return base }

	nodeID, reservationID := svc.reserveTerminalSessionRoute("obx:owner-a:session-stale", "node-a", base)
	if reservationID == 0 {
		t.Fatal("expected non-zero reservation ID")
	}

	// Confirm the route via durable commit.
	confirmed, err := svc.commitConfirmedTerminalSessionRoute(
		"obx:owner-a:session-stale",
		nodeID,
		reservationID,
		base.Add(10*time.Minute).UnixMilli(),
		base,
	)
	if err != nil || !confirmed {
		t.Fatalf("durable commit failed: confirmed=%v err=%v", confirmed, err)
	}

	// A late dispatch sharing the old reservation tries to roll back.
	result := svc.clearTerminalSessionRouteReservation("obx:owner-a:session-stale", nodeID, reservationID)
	if result != routeReservationNotOwned {
		t.Fatalf("stale reservation clear should be not-owned, got %v", result)
	}

	if _, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-stale", base); !ok {
		t.Fatal("confirmed route must not be deleted by stale reservation clear")
	}
}

func TestLateRecoveryReportDoesNotDeleteReassignedRoute(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_740_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-late-recovery")

	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)

	// Route gets reassigned to node-b while node-a's recovery is in flight.
	svc.bindTerminalSessionRoute(scopedID, "node-b", base.Add(time.Second))

	err := svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: scopedID, Status: registryv1.TerminalSessionRecoveryResult_MISSING},
		},
	}, base.Add(2*time.Second))
	if err == nil {
		t.Fatal("late recovery report should be rejected for reassigned route")
	}

	route, ok := svc.terminalSessionRouteSnapshot(scopedID, base.Add(2*time.Second))
	if !ok || route.NodeID != "node-b" {
		t.Fatalf("reassigned route should still belong to node-b, got %#v ok=%v", route, ok)
	}
}

func TestSessionNotFoundDeletesOnlyMatchingNode(t *testing.T) {
	svc := NewRegistryService(registrytest.NewStore(t), 5, 15)
	base := time.Unix(1_700_750_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-node-a")

	svc.bindTerminalSessionRoute(scopedID, "node-a", base)
	svc.updateTerminalSessionRouteLease(scopedID, "node-a", base.Add(time.Minute).UnixMilli(), base)

	// A late session_not_found from a different node must not delete the route.
	if err := svc.clearTerminalSessionRoute(scopedID, "node-b"); err != nil {
		t.Fatalf("clear from wrong node should be noop: %v", err)
	}
	if _, ok := svc.terminalSessionRouteSnapshot(scopedID, base); !ok {
		t.Fatal("route must not be deleted by a different node's session_not_found")
	}

	// The correct node's session_not_found should delete it.
	if err := svc.clearTerminalSessionRoute(scopedID, "node-a"); err != nil {
		t.Fatalf("clear from correct node failed: %v", err)
	}
	if _, ok := svc.terminalSessionRouteSnapshot(scopedID, base); ok {
		t.Fatal("route must be deleted by the correct node's session_not_found")
	}
}

// ---- Console restart tests ----

func TestConsoleRestartReadsPersistedRoutesAsUnavailable(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_800_000, 0)
	lease := base.Add(30 * time.Minute).UnixMilli()

	// First service: persist a confirmed route.
	ctx := context.Background()
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-restart",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: lease,
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}

	// Second service: simulate restart (no Restore call required).
	svc2 := NewRegistryService(store, 5, 15)
	svc2.nowFn = func() time.Time { return base.Add(time.Second) }

	route, ok := svc2.terminalSessionRouteSnapshot("obx:owner-a:session-restart", base.Add(time.Second))
	if !ok {
		t.Fatal("persisted route not found after restart")
	}
	if route.NodeID != "node-a" {
		t.Fatalf("route node=%s, want node-a", route.NodeID)
	}
	if route.RecoveryState != terminalSessionRecoveryUnavailable {
		t.Fatalf("route recovery state=%v, want unavailable", route.RecoveryState)
	}
	if route.ReservationID != 0 {
		t.Fatal("persisted route must not carry a reservation")
	}
	if route.LeaseExpiresUnixMs != lease {
		t.Fatalf("route lease=%d, want %d", route.LeaseExpiresUnixMs, lease)
	}
	if route.CreatedAtUnixMs != base.UnixMilli() {
		t.Fatalf("route created_at=%d, want %d", route.CreatedAtUnixMs, base.UnixMilli())
	}
}

func TestConsoleRestartDeletesExpiredRoutesOnRead(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_810_000, 0)
	ctx := context.Background()

	// Persist an already-expired route.
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-expired",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(-time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.Add(-2 * time.Minute).UnixMilli(),
		CreatedAtUnixMs:    base.Add(-2 * time.Minute).UnixMilli(),
		UpdatedAtUnixMs:    base.Add(-2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatalf("persist expired route: %v", err)
	}

	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return base }

	if _, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-expired", base); ok {
		t.Fatal("expired route must not be returned")
	}

	// Verify it was deleted from the database.
	routes, err := store.LoadActiveTerminalSessionRoutes(ctx, base.UnixMilli())
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	for _, r := range routes {
		if r.OwnerID == "owner-a" && r.SessionID == "session-expired" {
			t.Fatal("expired route must be deleted from database")
		}
	}
}

func TestConsoleRestartRecoveryRoundTrip(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_830_000, 0)
	lease := base.Add(30 * time.Minute).UnixMilli()
	ctx := context.Background()

	// First service: persist a confirmed route, then simulate crash.
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-restart-rt",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: lease,
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}

	// Second service: restart and restore.
	svc := NewRegistryService(store, 5, 15)
	restartTime := base.Add(5 * time.Second)
	svc.nowFn = func() time.Time { return restartTime }

	// Route should be unavailable until worker reconnects and recovers.
	_, _, err := svc.pickSessionForDispatch(
		taskCapabilityTerminalExec,
		"owner-a",
		"obx:owner-a:session-restart-rt",
		sessionPickOptions{terminalSessionIntent: terminalSessionIntentKnownNew},
	)
	var commandErr *CommandExecutionError
	if !errors.As(err, &commandErr) || commandErr.Code != terminalSessionUnavailableCode {
		t.Fatalf("expected session_unavailable after restart, got %v", err)
	}

	// Worker reconnects and recovery begins.
	candidates := svc.beginTerminalSessionRecovery("node-a", restartTime)
	if len(candidates) != 1 || candidates[0].GetSessionId() != "obx:owner-a:session-restart-rt" {
		t.Fatalf("unexpected recovery candidates: %#v", candidates)
	}
	if candidates[0].GetLeaseExpiresUnixMs() != lease {
		t.Fatalf("recovery candidate lease=%d, want %d", candidates[0].GetLeaseExpiresUnixMs(), lease)
	}

	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, restartTime)
	session.setRecoveryCandidates(candidates)
	svc.swapSession(session)

	// Worker reports successful recovery.
	err = svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: "obx:owner-a:session-restart-rt", Status: registryv1.TerminalSessionRecoveryResult_RECOVERED},
		},
	}, restartTime.Add(time.Second))
	if err != nil {
		t.Fatalf("apply recovery report: %v", err)
	}
	session.markRecoveryComplete()

	// Route should now be ready.
	route, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-restart-rt", restartTime.Add(time.Second))
	if !ok || route.RecoveryState != terminalSessionRecoveryReady {
		t.Fatalf("route should be ready after recovery: %#v ok=%v", route, ok)
	}
	if route.LeaseExpiresUnixMs != lease {
		t.Fatalf("recovered route lease=%d, want %d", route.LeaseExpiresUnixMs, lease)
	}
}

func TestConsoleRestartExpiredLeaseNotOfferedForRecovery(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_840_000, 0)
	ctx := context.Background()

	// Persist a route whose lease expires during the console offline period.
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-offline-expired",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}

	// Restart after the lease has expired.
	restartTime := base.Add(2 * time.Minute)
	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return restartTime }

	// No candidates should be offered.
	candidates := svc.beginTerminalSessionRecovery("node-a", restartTime)
	if len(candidates) != 0 {
		t.Fatalf("expired route should not be offered for recovery: %#v", candidates)
	}
}

func TestDeleteProvisionedWorkerRemovesPersistedRoutes(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-delete")
	base := time.Unix(1_700_850_000, 0)
	ctx := context.Background()

	// Persist a route for the worker that will be deleted.
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-delete-worker",
		NodeID:             "node-delete",
		LeaseExpiresUnixMs: base.Add(30 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}

	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return base }

	// Manually bind the route in memory so deleteTerminalSessionRoutesByNode has something to remove.
	svc.bindTerminalSessionRoute("obx:owner-a:session-delete-worker", "node-delete", base)
	svc.updateTerminalSessionRouteLease("obx:owner-a:session-delete-worker", "node-delete", base.Add(30*time.Minute).UnixMilli(), base)

	removed, err := svc.deleteTerminalSessionRoutesByNode("node-delete")
	if err != nil {
		t.Fatalf("delete routes by node: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed=%d, want 1", removed)
	}

	// Verify the route is gone from the database.
	routes, err := store.LoadActiveTerminalSessionRoutes(ctx, base.UnixMilli())
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	for _, r := range routes {
		if r.NodeID == "node-delete" {
			t.Fatal("persisted route should be deleted when worker is deleted")
		}
	}

	// Verify the route is no longer returned.
	if _, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-delete-worker", base); ok {
		t.Fatal("route should be deleted when worker is deleted")
	}
}

func TestPruneExpiredTerminalSessionRoutesDeletesFromPersistence(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_860_000, 0)
	svc.nowFn = func() time.Time { return base }
	ctx := context.Background()

	// Persist a route with a short lease.
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-prune",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, registry.ProxyRoute{
		RouteKey:        "pruneroute01",
		OwnerID:         "owner-a",
		SessionID:       "session-prune",
		NodeID:          "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); err != nil || !inserted {
		t.Fatalf("seed proxy route: inserted=%v err=%v", inserted, err)
	}

	// Load it into memory via restore.

	// Prune after the lease has expired.
	removed := svc.PruneExpiredTerminalSessionRoutes(base.Add(2 * time.Minute))
	if removed != 1 {
		t.Fatalf("removed=%d, want 1", removed)
	}

	// Verify it's gone from the database and cascaded to proxy routes.
	routes, err := store.LoadActiveTerminalSessionRoutes(ctx, base.Add(2*time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	for _, r := range routes {
		if r.OwnerID == "owner-a" && r.SessionID == "session-prune" {
			t.Fatal("expired route should be pruned from database")
		}
	}
	proxyRoutes, err := store.ListActiveProxyRoutes(ctx, "", base.Add(2*time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("list active proxy routes: %v", err)
	}
	if len(proxyRoutes) != 0 {
		t.Fatalf("expired terminal session must cascade-delete proxy routes: %#v", proxyRoutes)
	}
}

func TestListTerminalSessionsScopesByOwnerAndSkipsProvisional(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedAccount(t, store, "owner-b")
	registrytest.SeedWorker(t, store, "node-a")
	registrytest.SeedWorker(t, store, "node-b")
	registrytest.SeedWorker(t, store, "node-c")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_900_000, 0)
	svc.nowFn = func() time.Time { return base }
	ctx := context.Background()

	for _, route := range []registry.TerminalSessionRoute{
		{
			OwnerID:            "owner-a",
			SessionID:          "session-newer",
			NodeID:             "node-a",
			LeaseExpiresUnixMs: base.Add(time.Hour).UnixMilli(),
			LastUsedUnixMs:     base.Add(2 * time.Minute).UnixMilli(),
			CreatedAtUnixMs:    base.Add(time.Minute).UnixMilli(),
			UpdatedAtUnixMs:    base.UnixMilli(),
		},
		{
			OwnerID:            "owner-a",
			SessionID:          "session-older",
			NodeID:             "node-b",
			LeaseExpiresUnixMs: base.Add(time.Hour).UnixMilli(),
			LastUsedUnixMs:     base.UnixMilli(),
			CreatedAtUnixMs:    base.UnixMilli(),
			UpdatedAtUnixMs:    base.UnixMilli(),
		},
		{
			OwnerID:            "owner-b",
			SessionID:          "session-other",
			NodeID:             "node-c",
			LeaseExpiresUnixMs: base.Add(time.Hour).UnixMilli(),
			LastUsedUnixMs:     base.UnixMilli(),
			CreatedAtUnixMs:    base.UnixMilli(),
			UpdatedAtUnixMs:    base.UnixMilli(),
		},
	} {
		if err := store.UpsertConfirmedTerminalSessionRoute(ctx, route); err != nil {
			t.Fatalf("persist route %s/%s: %v", route.OwnerID, route.SessionID, err)
		}
	}
	svc.terminalRoutesMu.Lock()
	svc.terminalRouteReservations["obx:owner-a:session-pending"] = terminalRouteReservation{
		NodeID:          "node-a",
		ReservationID:   7,
		ProvisionalUses: 1,
	}
	svc.terminalRoutesMu.Unlock()

	views := svc.ListTerminalSessions("owner-a", base)
	if len(views) != 2 {
		t.Fatalf("list len=%d, want 2: %#v", len(views), views)
	}
	if views[0].SessionID != "session-newer" || views[0].WorkerID != "node-a" || views[0].Status != TerminalSessionStatusUnavailable || views[0].AccountID != "owner-a" {
		t.Fatalf("unexpected first session: %#v", views[0])
	}
	if views[1].SessionID != "session-older" || views[1].WorkerID != "node-b" {
		t.Fatalf("unexpected second session: %#v", views[1])
	}

	all := svc.ListTerminalSessions("", base)
	if len(all) != 3 {
		t.Fatalf("unscoped list len=%d, want 3: %#v", len(all), all)
	}
}

func TestTerminalSessionManagementHidesRouteUntilLeaseIsConfirmed(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_905_000, 0)
	scopedSessionID := "obx:owner-a:session-canceled"

	nodeID, reservationID := svc.reserveTerminalSessionRoute(scopedSessionID, "node-a", base)
	if nodeID != "node-a" || reservationID == 0 {
		t.Fatalf("unexpected reservation node=%q id=%d", nodeID, reservationID)
	}
	if !svc.confirmTerminalSessionRoute(scopedSessionID, nodeID, reservationID, base) {
		t.Fatal("expected cancellation-style in-memory confirmation")
	}

	if views := svc.ListTerminalSessions("owner-a", base); len(views) != 0 {
		t.Fatalf("route without a confirmed lease must be hidden, got %#v", views)
	}
	if _, ok := svc.GetTerminalSession("owner-a", "session-canceled", base); ok {
		t.Fatal("route without a confirmed lease must not be readable")
	}
	if deleted, err := svc.DeleteTerminalSession("owner-a", "session-canceled", base); err != nil || deleted {
		t.Fatalf("route without a confirmed lease must not be manageable: deleted=%v err=%v", deleted, err)
	}

	leaseExpires := base.Add(time.Hour).UnixMilli()
	confirmed, err := svc.commitConfirmedTerminalSessionRoute(
		scopedSessionID,
		nodeID,
		reservationID,
		leaseExpires,
		base.Add(time.Second),
	)
	if err != nil || !confirmed {
		t.Fatalf("commit confirmed route: confirmed=%v err=%v", confirmed, err)
	}
	views := svc.ListTerminalSessions("owner-a", base.Add(time.Second))
	if len(views) != 1 || views[0].SessionID != "session-canceled" || views[0].LeaseExpiresUnixMs != leaseExpires {
		t.Fatalf("unexpected confirmed views: %#v", views)
	}
}

func TestGetAndDeleteTerminalSessionOwnerIsolation(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_910_000, 0)
	svc.nowFn = func() time.Time { return base }
	ctx := context.Background()
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-a",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Hour).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, registry.ProxyRoute{
		RouteKey:        "delroute0001",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		NodeID:          "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); err != nil || !inserted {
		t.Fatalf("seed proxy route: inserted=%v err=%v", inserted, err)
	}

	if _, ok := svc.GetTerminalSession("owner-b", "session-a", base); ok {
		t.Fatal("cross-owner get must miss")
	}
	view, ok := svc.GetTerminalSession("owner-a", "session-a", base)
	if !ok {
		t.Fatal("owner get must hit")
	}
	if view.SessionID != "session-a" || view.WorkerID != "node-a" {
		t.Fatalf("unexpected view: %#v", view)
	}

	deleted, err := svc.DeleteTerminalSession("owner-b", "session-a", base)
	if err != nil {
		t.Fatalf("cross-owner delete: %v", err)
	}
	if deleted {
		t.Fatal("cross-owner delete must be a miss")
	}
	deleted, err = svc.DeleteTerminalSession("owner-a", "session-a", base)
	if err != nil {
		t.Fatalf("owner delete: %v", err)
	}
	if !deleted {
		t.Fatal("owner delete must succeed")
	}
	if _, ok := svc.GetTerminalSession("owner-a", "session-a", base); ok {
		t.Fatal("deleted session must not be readable")
	}
	proxyRoutes, err := store.ListActiveProxyRoutes(ctx, "", base.UnixMilli())
	if err != nil {
		t.Fatalf("list active proxy routes: %v", err)
	}
	if len(proxyRoutes) != 0 {
		t.Fatalf("deleted terminal session must cascade-delete proxy routes: %#v", proxyRoutes)
	}
}

func TestListTerminalSessionsOmitsExpiredRoutes(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_920_000, 0)
	svc.nowFn = func() time.Time { return base }
	ctx := context.Background()
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            "owner-a",
		SessionID:          "session-live",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(2 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("persist route: %v", err)
	}

	views := svc.ListTerminalSessions("owner-a", base.Add(3*time.Minute))
	if len(views) != 0 {
		t.Fatalf("expired sessions must be omitted, got %#v", views)
	}
	routes, err := store.LoadActiveTerminalSessionRoutes(ctx, base.Add(3*time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("expired session must be deleted from store, got %#v", routes)
	}
}

func (s *RegistryService) bindTerminalSessionRoute(sessionID string, nodeID string, now time.Time) {
	if s == nil || s.terminalRouteStore == nil {
		return
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(nodeID)
	if normalizedSessionID == "" || normalizedNodeID == "" {
		return
	}
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(normalizedSessionID)
	if !ok {
		return
	}
	nowUnixMs := routeNowUnixMs(now)
	if s.store != nil && s.store.Persistence() != nil {
		_, _ = s.store.Persistence().SQL.ExecContext(context.Background(), `
			INSERT OR IGNORE INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms)
			VALUES (?, ?, ?, 'hash', 'test', 0, ?, ?)
		`, ownerID, ownerID, strings.ToLower(ownerID), nowUnixMs, nowUnixMs)
		_, _ = s.store.Persistence().SQL.ExecContext(context.Background(), `
			INSERT OR IGNORE INTO worker_nodes (node_id, provisioned, owner_id, worker_type, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms)
			VALUES (?, 1, NULL, '', ?, '', '', ?, ?)
		`, normalizedNodeID, normalizedNodeID, nowUnixMs, nowUnixMs)
	}
	ttl := s.terminalRouteTTL
	if ttl <= 0 {
		ttl = defaultTerminalRouteTTL
	}
	s.terminalRoutesMu.Lock()
	delete(s.terminalRouteReservations, normalizedSessionID)
	s.terminalRoutesMu.Unlock()
	ctx := context.Background()
	_, _ = s.terminalRouteStore.DeleteTerminalSessionRouteByOwnerAndSession(ctx, ownerID, externalSessionID)
	_ = s.terminalRouteStore.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            ownerID,
		SessionID:          externalSessionID,
		NodeID:             normalizedNodeID,
		LeaseExpiresUnixMs: nowUnixMs + ttl.Milliseconds(),
		LastUsedUnixMs:     nowUnixMs,
		CreatedAtUnixMs:    nowUnixMs,
		UpdatedAtUnixMs:    nowUnixMs,
	})
}

func (s *RegistryService) touchTerminalSessionRoute(sessionID string, now time.Time) (string, bool) {
	route, ok := s.terminalSessionRouteSnapshot(sessionID, now)
	if !ok || strings.TrimSpace(route.NodeID) == "" {
		return "", false
	}
	return route.NodeID, true
}

func (s *RegistryService) updateTerminalSessionRouteLease(sessionID string, expectedNodeID string, leaseExpiresUnixMs int64, now time.Time) bool {
	if s == nil || s.terminalRouteStore == nil || leaseExpiresUnixMs <= 0 {
		return false
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(expectedNodeID)
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(normalizedSessionID)
	if !ok || normalizedNodeID == "" {
		return false
	}
	nowUnixMs := routeNowUnixMs(now)
	ctx := context.Background()
	existing, found, err := s.terminalRouteStore.GetTerminalSessionRoute(ctx, ownerID, externalSessionID)
	if err != nil || !found || existing.NodeID != normalizedNodeID {
		return false
	}
	_, _ = s.terminalRouteStore.DeleteTerminalSessionRouteByOwnerAndSession(ctx, ownerID, externalSessionID)
	return s.terminalRouteStore.UpsertConfirmedTerminalSessionRoute(ctx, registry.TerminalSessionRoute{
		OwnerID:            ownerID,
		SessionID:          externalSessionID,
		NodeID:             normalizedNodeID,
		LeaseExpiresUnixMs: leaseExpiresUnixMs,
		LastUsedUnixMs:     nowUnixMs,
		CreatedAtUnixMs:    existing.CreatedAtUnixMs,
		UpdatedAtUnixMs:    nowUnixMs,
	}) == nil
}

func (s *RegistryService) beginTerminalSessionRecovery(nodeID string, now time.Time) []*registryv1.TerminalSessionRecoveryCandidate {
	candidates, _ := s.beginTerminalSessionRecoveryWithError(nodeID, now)
	return candidates
}
