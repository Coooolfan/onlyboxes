package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/dbtest"
)

func seedAccountForTest(t *testing.T, store *Store, accountID string) {
	t.Helper()
	nowMS := time.Now().UnixMilli()
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		INSERT INTO accounts (
			account_id, username, username_key, password_hash, hash_algo,
			is_admin, created_at_unix_ms, updated_at_unix_ms
		) VALUES ($1, $2, $3, 'hash', 'test', 0, $4, $5) ON CONFLICT DO NOTHING
	`, accountID, accountID, strings.ToLower(accountID), nowMS, nowMS); err != nil {
		t.Fatalf("seed account %q: %v", accountID, err)
	}
}

func upsertWorkerForTest(store *Store, hello *registryv1.ConnectHello, now time.Time) error {
	nodeID := strings.TrimSpace(hello.GetNodeId())
	nowMS := now.UnixMilli()
	ctx := context.Background()
	if _, err := store.Persistence().SQL.ExecContext(ctx, `
		INSERT INTO worker_nodes (
			node_id, provisioned, owner_id, worker_type,
			node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms
		) VALUES ($1, 0, NULL, '', $2, '', '', $3, $4) ON CONFLICT DO NOTHING
	`, nodeID, nodeID, nowMS, nowMS); err != nil {
		return err
	}
	if _, err := store.Persistence().Queries.InsertWorkerCredentialIfAbsent(ctx, sqlc.InsertWorkerCredentialIfAbsentParams{
		NodeID:          nodeID,
		SecretHash:      "test-cred-hash",
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	}); err != nil {
		return err
	}
	return store.UpsertIfCredentialExists(hello, "", now)
}

func TestStoreRegisterOverwrite(t *testing.T) {
	store := newTestStore(t)
	start := time.Unix(1_700_000_000, 0)

	if err := upsertWorkerForTest(store, &registryv1.ConnectHello{
		NodeId:       "node-1",
		NodeName:     "node-a",
		ExecutorKind: "docker",
		Capabilities: []*registryv1.CapabilityDeclaration{{
			Name: "echo",
		}},
		Labels:  map[string]string{"zone": "a"},
		Version: "v1",
	}, start); err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	if err := upsertWorkerForTest(store, &registryv1.ConnectHello{
		NodeId:       "node-1",
		NodeName:     "node-b",
		ExecutorKind: "docker",
		Capabilities: []*registryv1.CapabilityDeclaration{{
			Name: "build",
		}},
		Labels:  map[string]string{"zone": "b"},
		Version: "v2",
	}, start.Add(10*time.Second)); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	items, total := store.List(StatusAll, 1, 10, start.Add(10*time.Second), 15*time.Second, "", "")
	if total != 1 || len(items) != 1 {
		t.Fatalf("expected one worker, got total=%d len=%d", total, len(items))
	}
	if items[0].NodeName != "node-b" {
		t.Fatalf("expected latest node name, got %s", items[0].NodeName)
	}
	if len(items[0].Capabilities) != 1 || items[0].Capabilities[0].MaxInflight != DefaultCapabilityMaxInflight {
		t.Fatalf("expected default max_inflight=%d, got %#v", DefaultCapabilityMaxInflight, items[0].Capabilities)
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
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "node-1", NodeName: "n1"}, start)

	if err := store.TouchLastSeen("node-1", start.Add(5*time.Second)); err != nil {
		t.Fatalf("touch should succeed: %v", err)
	}
	if err := store.TouchLastSeen("missing", start.Add(5*time.Second)); err != ErrNodeNotFound {
		t.Fatalf("expected ErrNodeNotFound, got %v", err)
	}

	onlineItems, _ := store.List(StatusOnline, 1, 10, start.Add(10*time.Second), 15*time.Second, "", "")
	if len(onlineItems) != 1 || onlineItems[0].Status != StatusOnline {
		t.Fatalf("expected one online worker")
	}
	offlineItems, _ := store.List(StatusOffline, 1, 10, start.Add(25*time.Second), 15*time.Second, "", "")
	if len(offlineItems) != 1 || offlineItems[0].Status != StatusOffline {
		t.Fatalf("expected one offline worker")
	}

	// When an online provider is attached, liveness is governed exclusively by it.
	store.SetOnlineNodesProvider(func(time.Time) map[string]struct{} {
		return map[string]struct{}{}
	})
	onlineWithProvider, _ := store.List(StatusOnline, 1, 10, start.Add(10*time.Second), 15*time.Second, "", "")
	if len(onlineWithProvider) != 0 {
		t.Fatalf("expected worker to be offline when absent from online provider, got %d", len(onlineWithProvider))
	}
	store.SetOnlineNodesProvider(func(time.Time) map[string]struct{} {
		return map[string]struct{}{"node-1": {}}
	})
	onlineWithProvider, _ = store.List(StatusOnline, 1, 10, start.Add(25*time.Second), 15*time.Second, "", "")
	if len(onlineWithProvider) != 1 || onlineWithProvider[0].Status != StatusOnline {
		t.Fatalf("expected worker to be online when present in online provider")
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
				_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: nodeID, NodeName: nodeID}, now)
				_ = store.TouchLastSeen(nodeID, now.Add(time.Millisecond))
				_, _ = store.List(StatusAll, 1, 10, now.Add(5*time.Second), 15*time.Second, "", "")
			}
		}(i)
	}
	wg.Wait()

	_, total := store.List(StatusAll, 1, 100, base.Add(10*time.Second), 15*time.Second, "", "")
	if total == 0 {
		t.Fatalf("expected workers to exist after concurrent writes")
	}
}

func TestStoreStats(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_001_000, 0)

	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "online-node", NodeName: "online-node"}, now.Add(-5*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "offline-node-a", NodeName: "offline-node-a"}, now.Add(-20*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "offline-node-b", NodeName: "offline-node-b"}, now.Add(-40*time.Second))

	stats := store.Stats(now, 15*time.Second, 30*time.Second, "", "")
	if stats.Total != 3 || stats.Online != 1 || stats.Offline != 2 || stats.Stale != 1 {
		t.Fatalf("unexpected stats: %#v", stats)
	}
}

func TestStorePruneOffline(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_002_000, 0)

	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "online-node", NodeName: "online-node"}, now.Add(-5*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "offline-node-a", NodeName: "offline-node-a"}, now.Add(-20*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "offline-node-b", NodeName: "offline-node-b"}, now.Add(-60*time.Second))

	removed := store.PruneOffline(now, 15*time.Second)
	if removed != 2 {
		t.Fatalf("expected removed=2, got %d", removed)
	}

	items, total := store.List(StatusAll, 1, 10, now, 15*time.Second, "", "")
	if total != 1 || len(items) != 1 || items[0].NodeID != "online-node" {
		t.Fatalf("expected only online-node to remain, got total=%d items=%#v", total, items)
	}
}

func seedProvisionedWorkersForTest(t *testing.T, store *Store, workers []ProvisionedWorker, now time.Time, offlineTTL time.Duration) int {
	t.Helper()
	added := 0
	for _, worker := range workers {
		inserted, err := store.SeedProvisionedWorker(worker, now, offlineTTL)
		if err != nil {
			t.Fatalf("seed provisioned worker %s: %v", worker.NodeID, err)
		}
		if inserted {
			added++
		}
	}
	return added
}

func TestStoreSeedProvisionedWorkersCountsAsOffline(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_003_000, 0)

	seeded := seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{
		{NodeID: "seed-node-1"},
		{NodeID: "seed-node-2"},
	}, now, 15*time.Second)
	if seeded != 2 {
		t.Fatalf("expected seeded=2, got %d", seeded)
	}

	stats := store.Stats(now, 15*time.Second, 30*time.Second, "", "")
	if stats.Total != 2 || stats.Offline != 2 || stats.Online != 0 {
		t.Fatalf("unexpected stats: %#v", stats)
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

	seedAccountForTest(t, store, "owner-a")

	seeded := seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{
		{NodeID: "node-sys-1", OwnerID: "owner-a", WorkerType: WorkerTypeSys},
		{NodeID: "node-sys-2", OwnerID: "owner-a", WorkerType: WorkerTypeSys},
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

	seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{
		{NodeID: "seed-node-1"},
	}, now, 15*time.Second)
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "offline-runtime-node"}, now.Add(-30*time.Second))

	removed := store.PruneOffline(now, 15*time.Second)
	if removed != 1 {
		t.Fatalf("expected removed=1 runtime node, got %d", removed)
	}

	items, total := store.List(StatusAll, 1, 10, now, 15*time.Second, "", "")
	if total != 1 || len(items) != 1 || items[0].NodeID != "seed-node-1" || !items[0].Provisioned {
		t.Fatalf("expected seed-node-1 provisioned worker to remain, got total=%d items=%#v", total, items)
	}
}

func TestStoreListOnlineNodeIDsByCapability(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_005_000, 0)

	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{
		NodeId:       "echo-node",
		NodeName:     "echo-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, now.Add(-2*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{
		NodeId:       "build-node",
		NodeName:     "build-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "build"}},
	}, now.Add(-2*time.Second))
	_ = upsertWorkerForTest(store, &registryv1.ConnectHello{
		NodeId:       "offline-echo-node",
		NodeName:     "offline-echo-node",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, now.Add(-40*time.Second))

	nodeIDs := store.ListOnlineNodeIDsByCapability("echo", now, 15*time.Second, "", "")
	if len(nodeIDs) != 1 || nodeIDs[0] != "echo-node" {
		t.Fatalf("expected [echo-node], got %#v", nodeIDs)
	}
}

func TestStoreDelete(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_006_000, 0)

	seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{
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
	now := time.Unix(1_700_007_000, 0)
	seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{{NodeID: "node-upsert-fail"}}, now, 15*time.Second)
	if _, err := store.Persistence().Queries.InsertWorkerCredentialIfAbsent(context.Background(), sqlc.InsertWorkerCredentialIfAbsentParams{
		NodeID:          "node-upsert-fail",
		SecretHash:      "hash-fail",
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		CreatedAtUnixMs: now.UnixMilli(),
		UpdatedAtUnixMs: now.UnixMilli(),
	}); err != nil {
		t.Fatalf("insert credential: %v", err)
	}
	dbtest.InstallFailTrigger(t, store.Persistence(), "fail_upsert_worker_capability", "INSERT", "worker_capabilities", "", "forced upsert failure")

	err := store.UpsertIfCredentialExists(&registryv1.ConnectHello{
		NodeId:       "node-upsert-fail",
		NodeName:     "node-upsert-fail",
		Capabilities: []*registryv1.CapabilityDeclaration{{Name: "echo"}},
	}, "hash-fail", now)
	if err == nil {
		t.Fatalf("expected upsert to return error on transaction failure")
	}
}

func TestSQLiteProxyRouteMigration(t *testing.T) {
	if dbtest.Driver(t) != persistence.DriverSQLite {
		t.Skip("SQLite schema inspection")
	}
	store := newTestStore(t)
	ctx := context.Background()
	rows, err := store.Persistence().SQL.QueryContext(ctx, "PRAGMA foreign_key_list(proxy_routes)")
	if err != nil {
		t.Fatalf("list proxy route foreign keys: %v", err)
	}
	defer rows.Close()

	foundCascadeOwner := false
	foundCascadeSession := false
	foundCascadeNode := false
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
		case from == "owner_id" && to == "owner_id":
			foundCascadeOwner = true
		case from == "session_id" && to == "session_id":
			foundCascadeSession = true
		case from == "node_id" && to == "node_id":
			foundCascadeNode = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate proxy route foreign keys: %v", err)
	}
	if !foundCascadeOwner || !foundCascadeSession || !foundCascadeNode {
		t.Fatalf("proxy routes must cascade on terminal session and worker deletion: owner=%v session=%v node=%v", foundCascadeOwner, foundCascadeSession, foundCascadeNode)
	}

	var triggerCount int
	if err := store.Persistence().SQL.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND (name = 'ignore_proxy_routes_without_terminal_session' OR name = 'delete_proxy_routes_after_terminal_session_route')").Scan(&triggerCount); err != nil {
		t.Fatalf("count legacy proxy route triggers: %v", err)
	}
	if triggerCount != 0 {
		t.Fatalf("legacy proxy route triggers remain: %d", triggerCount)
	}
}

func TestDeleteExpiredTerminalSessionRoutesDeletesProxyRoutes(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	q := store.Persistence().Queries
	base := time.Unix(1_700_900_000, 0)
	seedAccountForTest(t, store, "owner-a")
	seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{{NodeID: "node-a"}}, base, 15*time.Second)

	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
		RouteKey:        "ceirceix",
		OwnerID:         "owner-a",
		SessionID:       "missing",
		NodeID:          "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route without terminal session: inserted=%v err=%v", inserted, err)
	}
	if _, err := q.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-a",
		SessionID:          "session-a",
		NodeID:             "node-a",
		LeaseExpiresUnixMs: base.Add(time.Minute).UnixMilli(),
		LastUsedUnixMs:     base.UnixMilli(),
		CreatedAtUnixMs:    base.UnixMilli(),
		UpdatedAtUnixMs:    base.UnixMilli(),
	}); err != nil {
		t.Fatalf("insert terminal session route: %v", err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
		RouteKey:        "ceirceis",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		NodeID:          "node-b",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route for wrong worker: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
		RouteKey:        "ceirceit",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		NodeID:          "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.Add(2 * time.Minute).UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); inserted || !errors.Is(err, ErrProxyRouteTerminalSessionNotFound) {
		t.Fatalf("insert proxy route for expired terminal session: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
		RouteKey:        "ceirceir",
		OwnerID:         "owner-a",
		SessionID:       "session-a",
		NodeID:          "node-a",
		Port:            8080,
		CreatedAtUnixMs: base.UnixMilli(),
		ExpiresAtUnixMs: base.Add(time.Hour).UnixMilli(),
	}, 16, 2); err != nil || !inserted {
		t.Fatalf("insert proxy route: inserted=%v err=%v", inserted, err)
	}

	if _, err := q.DeleteExpiredTerminalSessionRoutes(ctx, base.Add(2*time.Minute).UnixMilli()); err != nil {
		t.Fatalf("delete expired terminal session routes: %v", err)
	}
	routes, err := q.ListActiveProxyRoutes(ctx, sqlc.ListActiveProxyRoutesParams{ExpiresAtUnixMs: base.Add(2 * time.Minute).UnixMilli()})
	if err != nil {
		t.Fatalf("load proxy routes: %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("expired terminal session retained proxy routes: %#v", routes)
	}
}

func TestStorePruneOfflineKeepsRuntimeWorkerWithTerminalSessionRoute(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Unix(1_700_005_000, 0)

	seedAccountForTest(t, store, "owner-prune")

	if err := upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "rt-with-session"}, now.Add(-time.Minute)); err != nil {
		t.Fatalf("upsert rt-with-session: %v", err)
	}
	if err := upsertWorkerForTest(store, &registryv1.ConnectHello{NodeId: "rt-idle"}, now.Add(-time.Minute)); err != nil {
		t.Fatalf("upsert rt-idle: %v", err)
	}
	if _, err := store.Persistence().Queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-prune",
		SessionID:          "sess-1",
		NodeID:             "rt-with-session",
		LeaseExpiresUnixMs: now.Add(time.Hour).UnixMilli(),
		LastUsedUnixMs:     now.UnixMilli(),
		CreatedAtUnixMs:    now.UnixMilli(),
		UpdatedAtUnixMs:    now.UnixMilli(),
	}); err != nil {
		t.Fatalf("upsert terminal session route: %v", err)
	}

	removed := store.PruneOffline(now, 15*time.Second)
	if removed != 1 {
		t.Fatalf("expected only idle offline runtime worker to be pruned, got removed=%d", removed)
	}
	if _, found := store.GetByNodeID("rt-with-session", now, 15*time.Second); !found {
		t.Fatal("expected rt-with-session to remain while terminal session route exists")
	}
	if _, found := store.GetByNodeID("rt-idle", now, 15*time.Second); found {
		t.Fatal("expected rt-idle to be pruned")
	}
}

func TestStoreSeedProvisionedWorkerPropagatesFKError(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_005_500, 0)

	inserted, err := store.SeedProvisionedWorker(ProvisionedWorker{
		NodeID:     "fk-fail-node",
		OwnerID:    "nonexistent-account",
		WorkerType: WorkerTypeNormal,
	}, now, 15*time.Second)
	if err == nil || inserted {
		t.Fatalf("expected FK error for nonexistent owner, got inserted=%v err=%v", inserted, err)
	}
}

func TestStoreUpsertIfCredentialExistsPreventsResurrection(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_006_000, 0)

	// Missing node and credential must fail without inserting a row.
	err := store.UpsertIfCredentialExists(&registryv1.ConnectHello{
		NodeId:   "deleted-node",
		NodeName: "deleted-node",
	}, "hash-1", now)
	if !errors.Is(err, ErrWorkerCredentialMissing) {
		t.Fatalf("expected ErrWorkerCredentialMissing, got %v", err)
	}
	if _, found := store.GetByNodeID("deleted-node", now, 15*time.Second); found {
		t.Fatal("UpsertIfCredentialExists must not resurrect deleted worker node")
	}

	// Provision worker + credential, verify matching hash succeeds and wrong hash fails.
	if inserted, err := store.SeedProvisionedWorker(ProvisionedWorker{
		NodeID:     "prov-node",
		WorkerType: WorkerTypeNormal,
	}, now, 15*time.Second); err != nil || !inserted {
		t.Fatalf("seed provisioned worker: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := store.Persistence().Queries.InsertWorkerCredentialIfAbsent(context.Background(), sqlc.InsertWorkerCredentialIfAbsentParams{
		NodeID:          "prov-node",
		SecretHash:      "hash-good",
		HashAlgo:        "hmac-sha256",
		CreatedAtUnixMs: now.UnixMilli(),
		UpdatedAtUnixMs: now.UnixMilli(),
	}); err != nil || inserted != 1 {
		t.Fatalf("put credential hash failed: inserted=%d err=%v", inserted, err)
	}
	if err := store.UpsertIfCredentialExists(&registryv1.ConnectHello{
		NodeId:   "prov-node",
		NodeName: "prov-node",
	}, "hash-wrong", now); !errors.Is(err, ErrWorkerCredentialMissing) {
		t.Fatalf("expected ErrWorkerCredentialMissing on hash mismatch, got %v", err)
	}
	if err := store.UpsertIfCredentialExists(&registryv1.ConnectHello{
		NodeId:   "prov-node",
		NodeName: "prov-node",
	}, "hash-good", now); err != nil {
		t.Fatalf("expected UpsertIfCredentialExists to succeed, got %v", err)
	}
	view, found := store.GetByNodeID("prov-node", now, 15*time.Second)
	if !found || view.NodeName != "prov-node" || !view.Provisioned {
		t.Fatalf("unexpected worker view after upsert: found=%v view=%#v", found, view)
	}
}

func TestStoreListFiltersWorkerTypeWithoutOwnerID(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_007_000, 0)
	ctx := context.Background()

	for _, accID := range []string{"owner-1", "owner-2"} {
		if _, err := store.Persistence().Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
			AccountID:       accID,
			Username:        accID,
			UsernameKey:     accID,
			PasswordHash:    "hash",
			HashAlgo:        "bcrypt",
			IsAdmin:         0,
			CreatedAtUnixMs: now.UnixMilli(),
			UpdatedAtUnixMs: now.UnixMilli(),
		}); err != nil {
			t.Fatalf("seed account %s: %v", accID, err)
		}
	}

	for _, w := range []ProvisionedWorker{
		{NodeID: "node-sys-1", OwnerID: "owner-1", WorkerType: WorkerTypeSys},
		{NodeID: "node-sys-2", OwnerID: "owner-2", WorkerType: WorkerTypeSys},
		{NodeID: "node-normal-1", OwnerID: "owner-1", WorkerType: WorkerTypeNormal},
	} {
		if inserted, err := store.SeedProvisionedWorker(w, now, 15*time.Second); err != nil || !inserted {
			t.Fatalf("seed worker %s: inserted=%v err=%v", w.NodeID, inserted, err)
		}
	}

	sysItems, sysTotal := store.List(StatusAll, 1, 20, now, 15*time.Second, "", WorkerTypeSys)
	if sysTotal != 2 || len(sysItems) != 2 {
		t.Fatalf("expected 2 worker-sys entries without owner filter, got total=%d items=%#v", sysTotal, sysItems)
	}
	for _, item := range sysItems {
		if item.WorkerType != WorkerTypeSys {
			t.Fatalf("expected only worker-sys, got %#v", item)
		}
	}

	normalItems, normalTotal := store.List(StatusAll, 1, 20, now, 15*time.Second, "", WorkerTypeNormal)
	if normalTotal != 1 || len(normalItems) != 1 || normalItems[0].NodeID != "node-normal-1" {
		t.Fatalf("expected 1 normal worker without owner filter, got total=%d items=%#v", normalTotal, normalItems)
	}

	sysStats := store.Stats(now, 15*time.Second, time.Minute, "", WorkerTypeSys)
	if sysStats.Total != 2 {
		t.Fatalf("expected Stats(ownerID='', workerType='worker-sys').Total=2, got %#v", sysStats)
	}
}

func TestStoreWorkerTypeByNodeIDPropagatesDBError(t *testing.T) {
	store := newTestStore(t)
	now := time.Unix(1_700_008_000, 0)

	if inserted, err := store.SeedProvisionedWorker(ProvisionedWorker{
		NodeID:     "node-sys-1",
		WorkerType: WorkerTypeSys,
	}, now, 15*time.Second); err != nil || !inserted {
		t.Fatalf("seed worker: inserted=%v err=%v", inserted, err)
	}

	wt, err := store.WorkerTypeByNodeID("node-sys-1")
	if err != nil || wt != WorkerTypeSys {
		t.Fatalf("expected worker-sys, got %q err=%v", wt, err)
	}
	wt, err = store.WorkerTypeByNodeID("missing-node")
	if err != nil || wt != "" {
		t.Fatalf("expected empty worker type without error for missing node, got %q err=%v", wt, err)
	}

	if err := store.Persistence().Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	wt, err = store.WorkerTypeByNodeID("node-sys-1")
	if err == nil {
		t.Fatalf("expected DB error after closing database, got workerType=%q err=nil", wt)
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

func TestConcurrentProxyRouteQuota(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	now := time.Now()
	seedAccountForTest(t, store, "owner")
	seedProvisionedWorkersForTest(t, store, []ProvisionedWorker{{NodeID: "node"}}, now, time.Second)
	if _, err := store.Persistence().Queries.UpsertTerminalSessionRoute(ctx, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID: "owner", SessionID: "session", NodeID: "node", LeaseExpiresUnixMs: now.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}

	const attempts = 8
	start := make(chan struct{})
	results := make(chan error, attempts)
	for i := range attempts {
		go func() {
			<-start
			ok, err := store.InsertProxyRoute(ctx, sqlc.ProxyRoute{
				RouteKey: fmt.Sprintf("route%d", i), OwnerID: "owner", SessionID: "session", NodeID: "node",
				Port: 8080, CreatedAtUnixMs: now.UnixMilli(), ExpiresAtUnixMs: now.Add(time.Minute).UnixMilli(),
			}, 1, 0)
			if !ok && err == nil {
				err = errors.New("unexpected key collision")
			}
			results <- err
		}()
	}
	close(start)
	created := 0
	for range attempts {
		if err := <-results; err == nil {
			created++
		} else if !errors.Is(err, ErrProxyRouteAccountLimitReached) {
			t.Errorf("insert proxy route: %v", err)
		}
	}
	if created != 1 {
		t.Fatalf("expected one route, created %d", created)
	}
}
