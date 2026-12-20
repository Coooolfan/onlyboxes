package registry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/dbtest"
)

func TestStoreRegisterOverwrite(t *testing.T) {
	store := newTestStore(t)
	start := time.Unix(1_700_000_000, 0)

	store.Upsert(&registryv1.ConnectHello{
		NodeId:       "node-1",
		NodeName:     "node-a",
		ExecutorKind: "docker",
		Capabilities: []*registryv1.CapabilityDeclaration{{
			Name: "echo",
		}},
		Labels:  map[string]string{"zone": "a"},
		Version: "v1",
	}, "session-a", start)

	store.Upsert(&registryv1.ConnectHello{
		NodeId:       "node-1",
		NodeName:     "node-b",
		ExecutorKind: "docker",
		Capabilities: []*registryv1.CapabilityDeclaration{{
			Name: "build",
		}},
		Labels:  map[string]string{"zone": "b"},
		Version: "v2",
	}, "session-b", start.Add(10*time.Second))

	items, total := store.List(StatusAll, 1, 10, start.Add(10*time.Second), 15*time.Second)
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one worker, got total=%d len=%d", total, len(items))
	}
	if items[0].NodeName != "node-b" {
		t.Fatalf("expected latest node name, got %s", items[0].NodeName)
	}
	if items[0].SessionID != "session-b" {
		t.Fatalf("expected latest session, got %s", items[0].SessionID)
	}
	if !items[0].RegisteredAt.Equal(start.Add(10 * time.Second)) {
		t.Fatalf("expected registered_at to reset to latest registration")
	}
	if !items[0].LastSeenAt.Equal(start.Add(10 * time.Second)) {
		t.Fatalf("expected last_seen_at to update on upsert")
	}
}

func TestStoreHeartbeatAndOfflineStatus(t *testing.T) {
	store := newTestStore(t)
	start := time.Unix(1_700_000_100, 0)
	store.Upsert(&registryv1.ConnectHello{NodeId: "node-1", NodeName: "n1"}, "session-1", start)

	if err := store.TouchWithSession("node-1", "session-1", start.Add(5*time.Second)); err != nil {
		t.Fatalf("touch should succeed: %v", err)
	}
	if err := store.TouchWithSession("missing", "session-x", start.Add(5*time.Second)); err != ErrNodeNotFound {
		t.Fatalf("expected ErrNodeNotFound, got %v", err)
	}
	if err := store.TouchWithSession("node-1", "session-x", start.Add(5*time.Second)); err != ErrSessionMismatch {
		t.Fatalf("expected ErrSessionMismatch, got %v", err)
	}

	onlineItems, _ := store.List(StatusOnline, 1, 10, start.Add(10*time.Second), 15*time.Second)
	if len(onlineItems) != 1 || onlineItems[0].Status != StatusOnline {
		t.Fatalf("expected one online worker")
	}
	offlineItems, _ := store.List(StatusOffline, 1, 10, start.Add(25*time.Second), 15*time.Second)
	if len(offlineItems) != 1 || offlineItems[0].Status != StatusOffline {
		t.Fatalf("expected one offline worker")
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	store := newTestStore(t)
	base := time.Unix(1_700_000_200, 0)

	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			nodeID := fmt.Sprintf("node-%d", i%8)
			for j := 0; j < 100; j++ {
				now := base.Add(time.Duration(i*j) * time.Millisecond)
				sessionID := fmt.Sprintf("session-%d", i)
				store.Upsert(&registryv1.ConnectHello{NodeId: nodeID, NodeName: nodeID}, sessionID, now)
				_ = store.TouchWithSession(nodeID, sessionID, now.Add(time.Millisecond))
				_, _ = store.List(StatusAll, 1, 10, now.Add(5*time.Second), 15*time.Second)
			}
		}(i)
	}
	wg.Wait()

	_, total := store.List(StatusAll, 1, 100, base.Add(10*time.Second), 15*time.Second)
	if total == 0 {
		t.Fatalf("expected workers to exist after concurrent writes")
	}
}

func TestStoreStats(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_001_000, 0)

	store.Upsert(&registryv1.ConnectHello{NodeId: "online-node", NodeName: "online-node"}, "session-online", now.Add(-5*time.Second))
	store.Upsert(&registryv1.ConnectHello{NodeId: "offline-node-a", NodeName: "offline-node-a"}, "session-a", now.Add(-20*time.Second))
	store.Upsert(&registryv1.ConnectHello{NodeId: "offline-node-b", NodeName: "offline-node-b"}, "session-b", now.Add(-40*time.Second))

	stats := store.Stats(now, 15*time.Second, 30*time.Second)
	if stats.Total != 3 {
		t.Fatalf("expected total=3, got %d", stats.Total)
	}
	if stats.Online != 1 {
		t.Fatalf("expected online=1, got %d", stats.Online)
	}
	if stats.Offline != 2 {
		t.Fatalf("expected offline=2, got %d", stats.Offline)
	}
	if stats.Stale != 1 {
		t.Fatalf("expected stale=1, got %d", stats.Stale)
	}
}

func TestStorePruneOffline(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_002_000, 0)

	store.Upsert(&registryv1.ConnectHello{NodeId: "online-node", NodeName: "online-node"}, "session-online", now.Add(-5*time.Second))
	store.Upsert(&registryv1.ConnectHello{NodeId: "offline-node-a", NodeName: "offline-node-a"}, "session-a", now.Add(-20*time.Second))
	store.Upsert(&registryv1.ConnectHello{NodeId: "offline-node-b", NodeName: "offline-node-b"}, "session-b", now.Add(-60*time.Second))

	removed := store.PruneOffline(now, 15*time.Second)
	if removed != 2 {
		t.Fatalf("expected removed=2, got %d", removed)
	}

	items, total := store.List(StatusAll, 1, 10, now, 15*time.Second)
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one worker left, got total=%d len=%d", total, len(items))
	}
	if items[0].NodeID != "online-node" {
		t.Fatalf("expected online-node to remain, got %s", items[0].NodeID)
	}
}

func TestStoreSeedProvisionedWorkersCountsAsOffline(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_003_000, 0)

	seeded := store.SeedProvisionedWorkers([]ProvisionedWorker{
		{NodeID: "seed-node-1", Labels: map[string]string{"region": "us"}},
		{NodeID: "seed-node-2"},
	}, now, 15*time.Second)
	if seeded != 2 {
		t.Fatalf("expected seeded=2, got %d", seeded)
	}

	stats := store.Stats(now, 15*time.Second, 30*time.Second)
	if stats.Total != 2 {
		t.Fatalf("expected total=2, got %d", stats.Total)
	}
	if stats.Offline != 2 {
		t.Fatalf("expected offline=2, got %d", stats.Offline)
	}
	if stats.Online != 0 {
		t.Fatalf("expected online=0, got %d", stats.Online)
	}
}

func TestStoreListsMultipleWorkerSysForOwner(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_003_500, 0)
	if store.Persistence().Driver == persistence.DriverSQLite {
		var claimTableCount int
		if err := store.Persistence().SQL.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'worker_sys_owner_claims'").Scan(&claimTableCount); err != nil {
			t.Fatalf("inspect migrated schema: %v", err)
		}
		if claimTableCount != 0 {
			t.Fatalf("worker_sys_owner_claims must be removed by migration 00009")
		}
	}

	seeded := store.SeedProvisionedWorkers([]ProvisionedWorker{
		{
			NodeID: "node-sys-1",
			Labels: map[string]string{
				LabelOwnerIDKey:    "owner-a",
				LabelWorkerTypeKey: WorkerTypeSys,
			},
		},
		{
			NodeID: "node-sys-2",
			Labels: map[string]string{
				LabelOwnerIDKey:    "owner-a",
				LabelWorkerTypeKey: WorkerTypeSys,
			},
		},
	}, now, 15*time.Second)
	if seeded != 2 {
		t.Fatalf("expected seeded=2, got %d", seeded)
	}

	workers := store.ListByOwnerAndType("owner-a", WorkerTypeSys, now, 15*time.Second)
	if len(workers) != 2 || workers[0].NodeID != "node-sys-1" || workers[1].NodeID != "node-sys-2" {
		t.Fatalf("unexpected worker-sys list: %#v", workers)
	}
}

func TestStorePruneOfflineKeepsProvisionedWorkers(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_004_000, 0)

	store.SeedProvisionedWorkers([]ProvisionedWorker{
		{NodeID: "seed-node-1"},
	}, now, 15*time.Second)
	store.Upsert(&registryv1.ConnectHello{NodeId: "offline-runtime-node"}, "session-offline", now.Add(-30*time.Second))

	removed := store.PruneOffline(now, 15*time.Second)
	if removed != 1 {
		t.Fatalf("expected removed=1 runtime node, got %d", removed)
	}

	items, total := store.List(StatusAll, 1, 10, now, 15*time.Second)
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one provisioned worker left, got total=%d len=%d", total, len(items))
	}
	if items[0].NodeID != "seed-node-1" {
		t.Fatalf("expected seed-node-1 to remain, got %s", items[0].NodeID)
	}
	if !items[0].Provisioned {
		t.Fatalf("expected provisioned flag to be true")
	}
}

func TestStoreListOnlineNodeIDsByCapability(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_005_000, 0)

	store.Upsert(&registryv1.ConnectHello{
		NodeId:       "echo-node",
		NodeName:     "echo-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, "session-echo", now.Add(-2*time.Second))
	store.Upsert(&registryv1.ConnectHello{
		NodeId:       "build-node",
		NodeName:     "build-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "build"}},
	}, "session-build", now.Add(-2*time.Second))
	store.Upsert(&registryv1.ConnectHello{
		NodeId:       "offline-echo-node",
		NodeName:     "offline-echo-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, "session-offline", now.Add(-40*time.Second))

	nodeIDs := store.ListOnlineNodeIDsByCapability("echo", now, 15*time.Second)
	if len(nodeIDs) != 1 {
		t.Fatalf("expected one online echo worker, got %d", len(nodeIDs))
	}
	if nodeIDs[0] != "echo-node" {
		t.Fatalf("expected echo-node, got %s", nodeIDs[0])
	}
}

func TestStoreDelete(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_006_000, 0)

	store.SeedProvisionedWorkers([]ProvisionedWorker{
		{NodeID: "node-delete-1"},
	}, now, 15*time.Second)

	if removed := store.Delete("node-delete-1"); !removed {
		t.Fatalf("expected delete to return true")
	}

	if removed := store.Delete("node-delete-1"); removed {
		t.Fatalf("expected delete on missing node to return false")
	}

	if removed := store.Delete("   "); removed {
		t.Fatalf("expected delete on empty node_id to return false")
	}
}

func TestNewStoreWithPersistenceNilReturnsError(t *testing.T) {
	store, err := NewStoreWithPersistence(nil)
	if !errors.Is(err, ErrPersistenceDBRequired) {
		t.Fatalf("expected ErrPersistenceDBRequired, got %v", err)
	}
	if store != nil {
		t.Fatalf("expected nil store when persistence db is nil")
	}
}

func TestStoreUpsertReturnsErrorOnTxFailure(t *testing.T) {
	store := newTestStore(t)
	dbtest.InstallFailTrigger(t, store.Persistence(), "fail_upsert_worker_node", "INSERT", "worker_nodes", "", "forced upsert failure")

	err := store.Upsert(&registryv1.ConnectHello{
		NodeId:       "node-upsert-fail",
		NodeName:     "node-upsert-fail",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, "session-upsert-fail", time.Unix(1_700_007_000, 0))
	if err == nil {
		t.Fatalf("expected upsert to return error on transaction failure")
	}
}

func TestStoreClearSessionReturnsErrorWhenDBClosed(t *testing.T) {
	store := newTestStore(t)
	if err := store.Persistence().Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if err := store.ClearSession("node-1", "session-1"); err == nil {
		t.Fatalf("expected clear session to return error when db is closed")
	}
	if err := store.ClearSessionByNode("node-1"); err == nil {
		t.Fatalf("expected clear session by node to return error when db is closed")
	}
}

func TestProxyRoutesUseTerminalSessionForeignKey(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	switch store.Persistence().Driver {
	case persistence.DriverSQLite:
		rows, err := store.Persistence().SQL.QueryContext(ctx, "PRAGMA foreign_key_list(proxy_routes)")
		if err != nil {
			t.Fatalf("list proxy route foreign keys: %v", err)
		}
		defer rows.Close()

		foundCascadeSession := false
		foundCascadeWorker := false
		for rows.Next() {
			var id, seq int
			var tableName, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &seq, &tableName, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				t.Fatalf("scan proxy route foreign key: %v", err)
			}
			if tableName != "terminal_session_routes" || onDelete != "CASCADE" {
				continue
			}
			switch {
			case from == "scoped_session_id" && to == "scoped_session_id":
				foundCascadeSession = true
			case from == "worker_id" && to == "node_id":
				foundCascadeWorker = true
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate proxy route foreign keys: %v", err)
		}
		if !foundCascadeSession || !foundCascadeWorker {
			t.Fatalf("proxy routes must cascade on terminal session and worker deletion: session=%v worker=%v", foundCascadeSession, foundCascadeWorker)
		}

		var triggerCount int
		if err := store.Persistence().SQL.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND (name = 'ignore_proxy_routes_without_terminal_session' OR name = 'delete_proxy_routes_after_terminal_session_route')").Scan(&triggerCount); err != nil {
			t.Fatalf("count legacy proxy route triggers: %v", err)
		}
		if triggerCount != 0 {
			t.Fatalf("legacy proxy route triggers remain: %d", triggerCount)
		}
	case persistence.DriverPostgres:
		var fkCount int
		if err := store.Persistence().SQL.QueryRowContext(ctx, `
			SELECT COUNT(*)
			FROM pg_constraint c
			JOIN pg_class rel ON rel.oid = c.conrelid
			JOIN pg_class frel ON frel.oid = c.confrelid
			JOIN pg_namespace ns ON ns.oid = rel.relnamespace
			WHERE ns.nspname = current_schema()
			  AND c.contype = 'f'
			  AND rel.relname = 'proxy_routes'
			  AND frel.relname = 'terminal_session_routes'
			  AND c.confdeltype = 'c'
		`).Scan(&fkCount); err != nil {
			t.Fatalf("inspect postgres proxy route foreign keys: %v", err)
		}
		if fkCount != 1 {
			t.Fatalf("expected 1 cascading FK from proxy_routes to terminal_session_routes, got %d", fkCount)
		}
	}
}

func TestDeleteExpiredTerminalSessionRoutesDeletesProxyRoutes(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	base := time.Unix(1_700_900_000, 0)
	if err := store.Persistence().Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "owner-a",
		Username:        "owner-a",
		UsernameKey:     "owner-a",
		PasswordHash:    "hash",
		HashAlgo:        "test",
		IsAdmin:         0,
		CreatedAtUnixMs: base.UnixMilli(),
		UpdatedAtUnixMs: base.UnixMilli(),
	}); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, ProxyRoute{
		RouteKey:        "ceirceix",
		OwnerID:         "owner-a",
		SessionID:       "missing",
		ScopedSessionID: "obx:owner-a:missing",
		WorkerID:        "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route without terminal session: inserted=%v err=%v", inserted, err)
	}
	scopedSessionID := "obx:owner-a:session-a"
	if err := store.UpsertConfirmedTerminalSessionRoute(ctx, TerminalSessionRoute{
		ScopedSessionID:    scopedSessionID,
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("insert terminal session route: %v", err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, ProxyRoute{
		RouteKey:        "ceirceis",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		ScopedSessionID: scopedSessionID,
		WorkerID:        "node-b",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route for wrong worker: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, ProxyRoute{
		RouteKey:        "ceirceit",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		ScopedSessionID: scopedSessionID,
		WorkerID:        "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.Add(2 * time.Minute).UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route for expired terminal session: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, ProxyRoute{
		RouteKey:        "ceirceir",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		ScopedSessionID: scopedSessionID,
		WorkerID:        "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}); err != nil || !inserted {
		t.Fatalf("insert proxy route: inserted=%v err=%v", inserted, err)
	}

	if _, err := store.DeleteExpiredTerminalSessionRoutes(ctx, base.Add(2*time.Minute).UnixMilli()); err != nil {
		t.Fatalf("delete expired terminal session routes: %v", err)
	}
	routes, err := store.LoadActiveProxyRoutes(ctx, base.Add(2*time.Minute).UnixMilli())
	if err != nil {
		t.Fatalf("load proxy routes: %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("expired terminal session retained proxy routes: %#v", routes)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()

	db := dbtest.Open(t)
	store, err := NewStoreWithPersistence(db)
	if err != nil {
		t.Fatalf("new store with persistence: %v", err)
	}
	return store
}
