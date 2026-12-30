package grpcserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
)

// ---- Persistence fault tests ----

func TestCommitConfirmedRouteFailsOnStoreError(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_700_000, 0)
	svc.nowFn = func() time.Time { return base }

	nodeID, reservationID, err := svc.reserveTerminalSessionRoute("obx:owner-a:session-fault", "node-a", base)
	if err != nil || reservationID == 0 {
		t.Fatalf("expected non-zero reservation ID without error, got id=%d err=%v", reservationID, err)
	}

	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		CREATE TRIGGER fail_upsert_terminal_route
		BEFORE INSERT ON terminal_session_routes
		BEGIN SELECT RAISE(FAIL, 'disk full'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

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
	if _, err := store.Persistence().Queries.GetTerminalSessionRouteByOwnerAndSession(context.Background(), sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   "owner-a",
		SessionID: "session-fault",
	}); err == nil {
		t.Fatal("route must not be persisted when commit fails")
	}
}

func TestRecoveryReportFailsOnStoreError(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_710_000, 0)
	svc.nowFn = func() time.Time { return base }

	svc.bindTerminalSessionRoute("obx:owner-a:session-recovery-fault", "node-a", base)
	svc.updateTerminalSessionRouteLease("obx:owner-a:session-recovery-fault", "node-a", base.Add(time.Minute).UnixMilli(), base)
	candidates := svc.beginTerminalSessionRecovery("node-a", base)
	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, base)
	session.setRecoveryCandidates(candidates)

	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		CREATE TRIGGER fail_delete_terminal_route
		BEFORE DELETE ON terminal_session_routes
		BEGIN SELECT RAISE(FAIL, 'disk full'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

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

	nodeID, reservationID, err := svc.reserveTerminalSessionRoute(scopedID, "node-a", base)
	if err != nil || reservationID == 0 {
		t.Fatalf("expected non-zero reservation ID without error, got id=%d err=%v", reservationID, err)
	}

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

	nodeID, reservationID, err := svc.reserveTerminalSessionRoute("obx:owner-a:session-stale", "node-a", base)
	if err != nil || reservationID == 0 {
		t.Fatalf("expected non-zero reservation ID without error, got id=%d err=%v", reservationID, err)
	}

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

	if err := svc.clearTerminalSessionRoute(scopedID, "node-b"); err != nil {
		t.Fatalf("clear from wrong node should be noop: %v", err)
	}
	if _, ok := svc.terminalSessionRouteSnapshot(scopedID, base); !ok {
		t.Fatal("route must not be deleted by a different node's session_not_found")
	}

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

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-restart",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: lease,
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	svc2 := NewRegistryService(store, 5, 15)
	svc2.nowFn = func() time.Time { return base.Add(time.Second) }

	route, ok := svc2.terminalSessionRouteSnapshot("obx:owner-a:session-restart", base.Add(time.Second))
	if !ok {
		t.Fatal("persisted route not found after restart")
	}
	if route.NodeID != "node-a" || route.RecoveryState != terminalSessionRecoveryUnavailable || route.ReservationID != 0 || route.LeaseExpiresUnixMs != lease || route.CreatedAtUnixMs != base.UnixMilli() {
		t.Fatalf("unexpected restarted route: %#v", route)
	}
}

func TestConsoleRestartDeletesExpiredRoutesOnRead(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_810_000, 0)
	ctx := context.Background()

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-expired",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(-time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.Add(-2 * time.Minute).UnixMilli(),
		CreatedAtUnixMs:    base.Add(-2 * time.Minute).UnixMilli(),
		UpdatedAtUnixMs:    base.Add(-2 * time.Minute).UnixMilli(),
	})

	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return base }

	if _, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-expired", base); ok {
		t.Fatal("expired route must not be returned")
	}

	routes, err := store.Persistence().Queries.ListActiveTerminalSessionRoutes(ctx, sqlc.ListActiveTerminalSessionRoutesParams{
		LeaseExpiresUnixMs: base.UnixMilli(),
	})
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

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-restart-rt",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: lease,
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	svc := NewRegistryService(store, 5, 15)
	restartTime := base.Add(5 * time.Second)
	svc.nowFn = func() time.Time { return restartTime }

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

	candidates := svc.beginTerminalSessionRecovery("node-a", restartTime)
	if len(candidates) != 1 || candidates[0].GetSessionId() != "obx:owner-a:session-restart-rt" || candidates[0].GetLeaseExpiresUnixMs() != lease {
		t.Fatalf("unexpected recovery candidates: %#v", candidates)
	}

	session := newActiveSessionAt("node-a", "worker-session-a", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}},
	}, restartTime)
	session.setRecoveryCandidates(candidates)
	svc.swapSession(session)

	err = svc.applyTerminalSessionRecoveryReport(session, &registryv1.TerminalSessionRecoveryReport{
		Results: []*registryv1.TerminalSessionRecoveryResult{
			{SessionId: "obx:owner-a:session-restart-rt", Status: registryv1.TerminalSessionRecoveryResult_RECOVERED},
		},
	}, restartTime.Add(time.Second))
	if err != nil {
		t.Fatalf("apply recovery report: %v", err)
	}
	session.markRecoveryComplete()

	route, ok := svc.terminalSessionRouteSnapshot("obx:owner-a:session-restart-rt", restartTime.Add(time.Second))
	if !ok || route.RecoveryState != terminalSessionRecoveryReady || route.LeaseExpiresUnixMs != lease {
		t.Fatalf("route should be ready after recovery: %#v ok=%v", route, ok)
	}
}

func TestConsoleRestartExpiredLeaseNotOfferedForRecovery(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	base := time.Unix(1_700_840_000, 0)

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-offline-expired",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	restartTime := base.Add(2 * time.Minute)
	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return restartTime }

	if candidates := svc.beginTerminalSessionRecovery("node-a", restartTime); len(candidates) != 0 {
		t.Fatalf("expired route should not be offered for recovery: %#v", candidates)
	}
}

func TestDeleteProvisionedWorkerRemovesPersistedRoutes(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-delete")
	base := time.Unix(1_700_850_000, 0)
	ctx := context.Background()

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-delete-worker",
		NodeID:             "node-delete",
		LeaseExpiresUnixMs: base.Add(30 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	svc := NewRegistryService(store, 5, 15)
	svc.nowFn = func() time.Time { return base }

	svc.bindTerminalSessionRoute("obx:owner-a:session-delete-worker", "node-delete", base)
	svc.updateTerminalSessionRouteLease("obx:owner-a:session-delete-worker", "node-delete", base.Add(30*time.Minute).UnixMilli(), base)

	removed, err := svc.deleteTerminalSessionRoutesByNode("node-delete")
	if err != nil {
		t.Fatalf("delete routes by node: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed=%d, want 1", removed)
	}

	routes, err := store.Persistence().Queries.ListActiveTerminalSessionRoutes(ctx, sqlc.ListActiveTerminalSessionRoutesParams{
		LeaseExpiresUnixMs: base.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	for _, r := range routes {
		if r.NodeID == "node-delete" {
			t.Fatal("persisted route should be deleted when worker is deleted")
		}
	}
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

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-prune",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})
	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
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

	removed := svc.PruneExpiredTerminalSessionRoutes(base.Add(2 * time.Minute))
	if removed != 1 {
		t.Fatalf("removed=%d, want 1", removed)
	}

	routes, err := store.Persistence().Queries.ListActiveTerminalSessionRoutes(ctx, sqlc.ListActiveTerminalSessionRoutesParams{
		LeaseExpiresUnixMs: base.Add(2 * time.Minute).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	for _, r := range routes {
		if r.OwnerID == "owner-a" && r.SessionID == "session-prune" {
			t.Fatal("expired route should be pruned from database")
		}
	}
	proxyRoutes, err := store.Persistence().Queries.ListActiveProxyRoutes(ctx, sqlc.ListActiveProxyRoutesParams{
		ExpiresAtUnixMs: base.Add(2 * time.Minute).UnixMilli(),
	})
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

	for _, route := range []sqlc.UpsertTerminalSessionRouteParams{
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
		seedTerminalSessionRoute(t, store, route)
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

	nodeID, reservationID, err := svc.reserveTerminalSessionRoute(scopedSessionID, "node-a", base)
	if err != nil || nodeID != "node-a" || reservationID == 0 {
		t.Fatalf("unexpected reservation node=%q id=%d err=%v", nodeID, reservationID, err)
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

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-a",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Hour).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})
	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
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
	if !ok || view.SessionID != "session-a" || view.WorkerID != "node-a" {
		t.Fatalf("unexpected view: %#v ok=%v", view, ok)
	}

	deleted, err := svc.DeleteTerminalSession("owner-b", "session-a", base)
	if err != nil || deleted {
		t.Fatalf("cross-owner delete: deleted=%v err=%v", deleted, err)
	}
	deleted, err = svc.DeleteTerminalSession("owner-a", "session-a", base)
	if err != nil || !deleted {
		t.Fatalf("owner delete: deleted=%v err=%v", deleted, err)
	}
	if _, ok := svc.GetTerminalSession("owner-a", "session-a", base); ok {
		t.Fatal("deleted session must not be readable")
	}
	proxyRoutes, err := store.Persistence().Queries.ListActiveProxyRoutes(ctx, sqlc.ListActiveProxyRoutesParams{
		ExpiresAtUnixMs: base.UnixMilli(),
	})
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

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-live",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(2 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	views := svc.ListTerminalSessions("owner-a", base.Add(3*time.Minute))
	if len(views) != 0 {
		t.Fatalf("expired sessions must be omitted, got %#v", views)
	}
	routes, err := store.Persistence().Queries.ListActiveTerminalSessionRoutes(context.Background(), sqlc.ListActiveTerminalSessionRoutesParams{
		LeaseExpiresUnixMs: base.Add(3 * time.Minute).UnixMilli(),
	})
	if err != nil {
		t.Fatalf("load active routes: %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("expired session must be deleted from store, got %#v", routes)
	}
}

func TestPruneExpiredTerminalSessionRoutesPrunesInMemoryReservations(t *testing.T) {
	base := time.Unix(1_700_930_000, 0)

	// Verify in-memory pruning works even when persistence DB is nil.
	memSvc := NewRegistryService(nil, 5, 15)
	memSvc.terminalRouteTTL = 5 * time.Minute
	memSvc.nowFn = func() time.Time { return base }

	_, expiredResID, err := memSvc.reserveTerminalSessionRoute("obx:owner-a:expired-pinned", "node-a", base)
	if err != nil || expiredResID == 0 {
		t.Fatalf("reserve expired-pinned: id=%d err=%v", expiredResID, err)
	}
	if !memSvc.confirmTerminalSessionRoute("obx:owner-a:expired-pinned", "node-a", expiredResID, base) {
		t.Fatal("confirm expired-pinned failed")
	}

	_, activePinnedID, err := memSvc.reserveTerminalSessionRoute("obx:owner-a:active-pinned", "node-a", base.Add(3*time.Minute))
	if err != nil || activePinnedID == 0 {
		t.Fatalf("reserve active-pinned: id=%d err=%v", activePinnedID, err)
	}
	if !memSvc.confirmTerminalSessionRoute("obx:owner-a:active-pinned", "node-a", activePinnedID, base.Add(3*time.Minute)) {
		t.Fatal("confirm active-pinned failed")
	}

	// Unpinned provisional reservation (ExpiresAtUnixMs == 0) must not be pruned.
	_, provisionalID, err := memSvc.reserveTerminalSessionRoute("obx:owner-a:in-flight", "node-a", base)
	if err != nil || provisionalID == 0 {
		t.Fatalf("reserve in-flight: id=%d err=%v", provisionalID, err)
	}

	pruned := memSvc.PruneExpiredTerminalSessionRoutes(base.Add(6 * time.Minute))
	if pruned != 1 {
		t.Fatalf("expected 1 expired in-memory reservation pruned, got %d", pruned)
	}

	memSvc.terminalRoutesMu.RLock()
	_, expiredStillPresent := memSvc.terminalRouteReservations["obx:owner-a:expired-pinned"]
	_, activeStillPresent := memSvc.terminalRouteReservations["obx:owner-a:active-pinned"]
	_, provisionalStillPresent := memSvc.terminalRouteReservations["obx:owner-a:in-flight"]
	memSvc.terminalRoutesMu.RUnlock()

	if expiredStillPresent {
		t.Fatal("expired pinned reservation must be removed by PruneExpiredTerminalSessionRoutes")
	}
	if !activeStillPresent {
		t.Fatal("unexpired pinned reservation must be retained")
	}
	if !provisionalStillPresent {
		t.Fatal("in-flight provisional reservation must be retained")
	}
}

func TestLateCommandResultDoesNotRecreateDeletedSession(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_940_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-del-race")

	// Seed an already-confirmed session route.
	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-del-race",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(10 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	// Simulate an in-flight command claiming the existing confirmed route (reservationID == 0).
	nodeID, reservationID, ok, err := svc.claimTerminalSessionRoute(scopedID, base.Add(time.Second))
	if err != nil || !ok || nodeID != "node-a" || reservationID != 0 {
		t.Fatalf("expected existing confirmed route claim, got node=%q res=%d ok=%v err=%v", nodeID, reservationID, ok, err)
	}

	// Delete the session while the command is in flight.
	deleted, err := svc.DeleteTerminalSession("owner-a", "session-del-race", base.Add(2*time.Second))
	if err != nil || !deleted {
		t.Fatalf("DeleteTerminalSession: deleted=%v err=%v", deleted, err)
	}

	// Late command result arrives and attempts to commit lease update.
	confirmed, err := svc.commitConfirmedTerminalSessionRoute(
		scopedID,
		nodeID,
		reservationID,
		base.Add(20*time.Minute).UnixMilli(),
		base.Add(3*time.Second),
	)
	if err != nil {
		t.Fatalf("unexpected error committing late result: %v", err)
	}
	if confirmed {
		t.Fatal("late command result must not confirm or recreate a deleted terminal session")
	}

	if _, exists := svc.GetTerminalSession("owner-a", "session-del-race", base.Add(3*time.Second)); exists {
		t.Fatal("deleted terminal session was recreated by late command result")
	}
}

func TestPinnedInMemoryReservationGraduatesViaSubsequentClaim(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_945_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-pinned-grad")

	nodeID, reservationID, err := svc.reserveTerminalSessionRoute(scopedID, "node-a", base)
	if err != nil || reservationID == 0 {
		t.Fatalf("reserve: id=%d err=%v", reservationID, err)
	}
	// First request cancels/times out and pins the reservation in memory.
	if !svc.confirmTerminalSessionRoute(scopedID, nodeID, reservationID, base) {
		t.Fatal("confirm pinned reservation failed")
	}
	// Second request claims the pinned reservation (gets reservationID == 0).
	claimedNode, claimedResID, ok, err := svc.claimTerminalSessionRoute(scopedID, base.Add(time.Second))
	if err != nil || !ok || claimedNode != "node-a" || claimedResID != 0 {
		t.Fatalf("claim pinned reservation: node=%q res=%d ok=%v err=%v", claimedNode, claimedResID, ok, err)
	}
	// Second request finishes with authoritative lease and persists it to SQLite.
	leaseExpires := base.Add(30 * time.Minute).UnixMilli()
	confirmed, err := svc.commitConfirmedTerminalSessionRoute(scopedID, claimedNode, claimedResID, leaseExpires, base.Add(2*time.Second))
	if err != nil || !confirmed {
		t.Fatalf("commit pinned reservation: confirmed=%v err=%v", confirmed, err)
	}
	view, exists := svc.GetTerminalSession("owner-a", "session-pinned-grad", base.Add(2*time.Second))
	if !exists || view.WorkerID != "node-a" || view.LeaseExpiresUnixMs != leaseExpires {
		t.Fatalf("expected graduated session in SQLite, got %#v exists=%v", view, exists)
	}
}

func TestTerminalSessionRouteDBReadErrorDoesNotMisroute(t *testing.T) {
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "owner-a")
	registrytest.SeedWorker(t, store, "node-a")
	registrytest.SeedWorker(t, store, "node-b")
	svc := NewRegistryService(store, 5, 15)
	base := time.Unix(1_700_950_000, 0)
	svc.nowFn = func() time.Time { return base }
	scopedID := scopeTerminalSessionID("owner-a", "session-db-err")

	// Register node-b as online & ready so a misroute would otherwise pick node-b.
	sessionB := newActiveSessionAt("node-b", "worker-session-b", &registryv1.ConnectHello{
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 2}},
	}, base)
	sessionB.markRecoveryComplete()
	svc.swapSession(sessionB)

	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-db-err",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(30 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	})

	// Inject a SQLite read failure on terminal_session_routes.
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		ALTER TABLE terminal_session_routes RENAME TO terminal_session_routes_broken
	`); err != nil {
		t.Fatalf("break terminal_session_routes table: %v", err)
	}

	if _, _, _, err := svc.claimTerminalSessionRoute(scopedID, base.Add(time.Second)); err == nil {
		t.Fatal("claimTerminalSessionRoute must return error on SQLite read failure")
	}
	if _, _, err := svc.reserveTerminalSessionRoute(scopedID, "node-b", base.Add(time.Second)); err == nil {
		t.Fatal("reserveTerminalSessionRoute must return error on SQLite read failure")
	}
	picked, _, err := svc.pickSessionForDispatch(taskCapabilityTerminalExec, "owner-a", scopedID, sessionPickOptions{})
	if err == nil {
		t.Fatalf("pickSessionForDispatch must fail on DB read error instead of misrouting to %v", picked)
	}
	if picked != nil {
		t.Fatalf("expected nil session on DB read error, got %q", picked.nodeID)
	}
	svc.terminalRoutesMu.RLock()
	_, reserved := svc.terminalRouteReservations[scopedID]
	svc.terminalRoutesMu.RUnlock()
	if reserved {
		t.Fatal("must not create fallback reservation when DB lookup failed")
	}
}

func (s *RegistryService) bindTerminalSessionRoute(sessionID string, nodeID string, now time.Time) {
	db := s.persistenceDB()
	if db == nil {
		return
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	normalizedNodeID := strings.TrimSpace(nodeID)
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(normalizedSessionID)
	if !ok || normalizedNodeID == "" {
		return
	}
	nowUnixMs := routeNowUnixMs(now)
	ctx := context.Background()
	_, _ = db.SQL.ExecContext(ctx, `
		INSERT OR IGNORE INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms)
		VALUES (?, ?, ?, 'hash', 'test', 0, ?, ?)
	`, ownerID, ownerID, strings.ToLower(ownerID), nowUnixMs, nowUnixMs)
	_, _ = db.SQL.ExecContext(ctx, `
		INSERT OR IGNORE INTO worker_nodes (node_id, provisioned, owner_id, worker_type, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms)
		VALUES (?, 1, NULL, '', ?, '', '', ?, ?)
	`, normalizedNodeID, normalizedNodeID, nowUnixMs, nowUnixMs)

	ttl := s.terminalRouteTTL
	if ttl <= 0 {
		ttl = defaultTerminalRouteTTL
	}
	s.terminalRoutesMu.Lock()
	delete(s.terminalRouteReservations, normalizedSessionID)
	s.terminalRoutesMu.Unlock()
	_, _ = db.SQL.ExecContext(ctx, `DELETE FROM terminal_session_routes WHERE owner_id = ? AND session_id = ?`, ownerID, externalSessionID)
	_, _ = db.Queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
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
	db := s.persistenceDB()
	if db == nil || leaseExpiresUnixMs <= 0 {
		return false
	}
	normalizedNodeID := strings.TrimSpace(expectedNodeID)
	ownerID, externalSessionID, ok := parseScopedTerminalSessionID(strings.TrimSpace(sessionID))
	if !ok || normalizedNodeID == "" {
		return false
	}
	nowUnixMs := routeNowUnixMs(now)
	ctx := context.Background()
	existing, err := db.Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   ownerID,
		SessionID: externalSessionID,
	})
	if err != nil || existing.NodeID != normalizedNodeID {
		return false
	}
	_, _ = db.SQL.ExecContext(ctx, `DELETE FROM terminal_session_routes WHERE owner_id = ? AND session_id = ?`, ownerID, externalSessionID)
	rows, err := db.Queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            ownerID,
		SessionID:          externalSessionID,
		NodeID:             normalizedNodeID,
		LeaseExpiresUnixMs: leaseExpiresUnixMs,
		LastUsedUnixMs:     nowUnixMs,
		CreatedAtUnixMs:    existing.CreatedAtUnixMs,
		UpdatedAtUnixMs:    nowUnixMs,
	})
	return err == nil && rows > 0
}

func (s *RegistryService) beginTerminalSessionRecovery(nodeID string, now time.Time) []*registryv1.TerminalSessionRecoveryCandidate {
	candidates, _ := s.beginTerminalSessionRecoveryWithError(nodeID, now)
	return candidates
}
