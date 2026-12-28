package grpcserver

import (
	"context"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestResolveHelloByWorkerTypeFailsClosedOnDBError(t *testing.T) {
	store := registrytest.NewStore(t)
	now := time.Unix(1_700_970_000, 0)
	registrytest.SeedAccount(t, store, "owner-sys")
	if inserted, err := store.SeedProvisionedWorker(registry.ProvisionedWorker{
		NodeID:     "node-sys-1",
		OwnerID:    "owner-sys",
		WorkerType: registry.WorkerTypeSys,
	}, now, 15*time.Second); err != nil || !inserted {
		t.Fatalf("seed worker-sys: inserted=%v err=%v", inserted, err)
	}

	svc := NewRegistryService(store, 5, 15)
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		ALTER TABLE worker_nodes RENAME TO worker_nodes_broken
	`); err != nil {
		t.Fatalf("break worker_nodes table: %v", err)
	}

	hello := &registryv1.ConnectHello{
		NodeId: "node-sys-1",
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: taskCapabilityTerminalExec, MaxInflight: 4},
		},
	}
	resolved, err := svc.resolveHelloByWorkerType(hello)
	if status.Code(err) != codes.Internal {
		t.Fatalf("expected codes.Internal fail-closed on DB error, got resolved=%#v err=%v", resolved, err)
	}
}

func TestUnactivatedSessionBlocksDuplicateConnectWithoutExposingToDispatchers(t *testing.T) {
	store := registrytest.NewStore(t)
	svc := NewRegistryService(store, 5, 15)
	svc.SetWorkerConnectionConflictPolicy(registry.WorkerConnectionConflictPolicyReject)
	base := time.Unix(1_700_971_000, 0)
	svc.nowFn = func() time.Time { return base }

	hello := &registryv1.ConnectHello{
		NodeId: "node-reject-1",
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: echoCapabilityName, MaxInflight: 2},
		},
	}
	first := newActiveSessionAt("node-reject-1", "sess-1", hello, base)
	first.setActivated(false)

	if !svc.claimSessionIfAvailable(first) {
		t.Fatal("first session claim must succeed")
	}

	// Concurrent second Connect under REJECT must be mutually excluded.
	second := newActiveSessionAt("node-reject-1", "sess-2", hello, base)
	second.setActivated(false)
	if svc.claimSessionIfAvailable(second) {
		t.Fatal("duplicate Connect under REJECT must be rejected while first session is pending activation")
	}

	// Unactivated session must NOT be visible to OnlineNodeIDs, isReady, InflightStats, or dispatchers.
	if first.isReady() {
		t.Fatal("unactivated session must not report isReady() == true")
	}
	if online := svc.OnlineNodeIDs(base); len(online) != 0 {
		t.Fatalf("unactivated session must not appear in OnlineNodeIDs, got %#v", online)
	}
	if stats := svc.InflightStats(); len(stats) != 0 {
		t.Fatalf("unactivated session must not appear in InflightStats, got %#v", stats)
	}
	if _, err := svc.pickSessionForCapability(echoCapabilityName, "", sessionPickOptions{}); err == nil {
		t.Fatal("dispatcher must not pick unactivated session")
	}

	// Once activated (after UpsertIfCredentialExists succeeds), it becomes dispatchable.
	first.setActivated(true)
	if !first.isReady() {
		t.Fatal("activated non-terminalExec session must report isReady() == true")
	}
	if online := svc.OnlineNodeIDs(base); len(online) != 1 {
		t.Fatalf("activated session must appear in OnlineNodeIDs, got %#v", online)
	}
	picked, err := svc.pickSessionForCapability(echoCapabilityName, "", sessionPickOptions{})
	if err != nil || picked != first {
		t.Fatalf("expected activated session to be picked, got picked=%v err=%v", picked, err)
	}
	picked.releaseCapability(echoCapabilityName)
}

func TestClaimSessionIfAvailableRespectsDisabledOfflineTTL(t *testing.T) {
	store := registrytest.NewStore(t)
	base := time.Unix(1_700_972_000, 0)
	now := base
	svc := NewRegistryService(store, 5, 0)
	svc.nowFn = func() time.Time { return now }

	hello := &registryv1.ConnectHello{NodeId: "node-no-ttl"}
	first := newActiveSessionAt("node-no-ttl", "sess-1", hello, base)
	if !svc.claimSessionIfAvailable(first) {
		t.Fatal("initial claim must succeed")
	}

	// Advance clock well past 0s; with offlineTTLSec <= 0, open session must NOT expire.
	now = base.Add(10 * time.Minute)
	second := newActiveSessionAt("node-no-ttl", "sess-2", hello, now)
	if svc.claimSessionIfAvailable(second) {
		t.Fatal("open session must not be evicted when offlineTTLSec <= 0")
	}
	select {
	case <-first.done:
		t.Fatal("first session must remain open when offlineTTLSec <= 0")
	default:
	}
}

func TestCreateProvisionedWorkerForOwnerAtomicRollbackOnCredentialError(t *testing.T) {
	store := registrytest.NewStore(t)
	now := time.Unix(1_700_973_000, 0)
	registrytest.SeedAccount(t, store, "owner-atomic")
	svc := NewRegistryService(store, 5, 15)

	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		CREATE TRIGGER fail_insert_worker_credential
		BEFORE INSERT ON worker_credentials
		BEGIN SELECT RAISE(FAIL, 'credential insert failed'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	workerID, secret, err := svc.CreateProvisionedWorkerForOwner("owner-atomic", registry.WorkerTypeNormal, now, 15*time.Second)
	if err == nil {
		t.Fatalf("expected error on credential insert failure, got workerID=%q secret=%q", workerID, secret)
	}

	var nodeCount int
	if err := store.Persistence().SQL.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM worker_nodes`).Scan(&nodeCount); err != nil {
		t.Fatalf("count worker_nodes: %v", err)
	}
	if nodeCount != 0 {
		t.Fatalf("expected atomic rollback leaving 0 worker_nodes rows, got %d", nodeCount)
	}
}

func TestDeleteProvisionedWorkerPropagatesDBErrorAndRollsBack(t *testing.T) {
	store := registrytest.NewStore(t)
	now := time.Unix(1_700_974_000, 0)
	ctx := context.Background()
	registrytest.SeedAccount(t, store, "owner-del")
	svc := NewRegistryService(store, 5, 15)

	workerID, _, err := svc.CreateProvisionedWorkerForOwner("owner-del", registry.WorkerTypeNormal, now, 15*time.Second)
	if err != nil {
		t.Fatalf("create provisioned worker: %v", err)
	}
	seedTerminalSessionRoute(t, store, sqlc.UpsertTerminalSessionRouteParams{
		OwnerID:            "owner-del",
		SessionID:          "sess-del-err",
		NodeID:             workerID,
		LeaseExpiresUnixMs: now.Add(30 * time.Minute).UnixMilli(),
		LastUsedUnixMs:     now.UnixMilli(),
		CreatedAtUnixMs:    now.UnixMilli(),
		UpdatedAtUnixMs:    now.UnixMilli(),
	})

	if _, err := store.Persistence().SQL.ExecContext(ctx, `
		CREATE TRIGGER fail_delete_worker_node
		BEFORE DELETE ON worker_nodes
		BEGIN SELECT RAISE(FAIL, 'node delete failed'); END
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	deleted, err := svc.DeleteProvisionedWorker(workerID)
	if err == nil {
		t.Fatalf("expected DB error from DeleteProvisionedWorker, got deleted=%v err=nil", deleted)
	}
	if deleted {
		t.Fatal("expected deleted=false on DB error")
	}

	// Both worker_credentials and terminal_session_routes must be preserved by transaction rollback.
	if _, err := store.Persistence().Queries.GetWorkerCredentialByNode(ctx, workerID); err != nil {
		t.Fatalf("expected worker_credentials rollback preservation, got err=%v", err)
	}
	if _, err := store.Persistence().Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   "owner-del",
		SessionID: "sess-del-err",
	}); err != nil {
		t.Fatalf("expected terminal_session_routes rollback preservation, got err=%v", err)
	}
}
