package grpcserver

import (
	"context"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func insertTestAccountForEviction(t *testing.T, store *registry.Store, accountID string) {
	t.Helper()
	nowMS := time.Now().UnixMilli()
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		INSERT INTO accounts (
			account_id, username, username_key, password_hash, hash_algo,
			is_admin, created_at_unix_ms, updated_at_unix_ms
		) VALUES (?, ?, ?, 'hash', 'test', 0, ?, ?)
	`, accountID, accountID, accountID, nowMS, nowMS); err != nil {
		t.Fatalf("insert account %s: %v", accountID, err)
	}
}

func TestOfflineDeletedAccountWorkerCannotReconnect(t *testing.T) {
	store := registrytest.NewStore(t)
	insertTestAccountForEviction(t, store, "acc-owner")

	svc := NewRegistryService(store, nil, 5, 15)
	svc.SetHasher(store.Persistence().Hasher)
	now := time.Now()

	nodeID, secret, err := svc.CreateProvisionedWorkerForOwner("acc-owner", registry.WorkerTypeSys, now, 15*time.Second)
	if err != nil {
		t.Fatalf("create provisioned worker: %v", err)
	}
	if _, ok := svc.GetWorkerSecret(nodeID); !ok {
		t.Fatal("expected worker credential to exist before account deletion")
	}

	// Delete the owner account while the worker is offline.
	if _, err := store.Persistence().Queries.DeleteNonAdminAccountByID(context.Background(), "acc-owner"); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	svc.EvictAccountRuntime("acc-owner")

	if _, ok := svc.GetWorkerSecret(nodeID); ok {
		t.Fatal("expected offline worker credential to be rejected after owner account deletion")
	}

	client, cleanup := newBufClient(t, svc)
	defer cleanup()

	stream, err := client.Connect(context.Background())
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_Hello{
			Hello: &registryv1.ConnectHello{
				NodeId:       nodeID,
				WorkerSecret: secret,
				NodeName:     "sys-box",
				ExecutorKind: "sys",
				Version:      "v1",
				Capabilities: []*registryv1.CapabilityDeclaration{
					{Name: "computerUse", MaxInflight: 1},
				},
			},
		},
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	_, err = stream.Recv()
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated reconnect error, got %v", err)
	}
	if _, found := store.GetByNodeID(nodeID, now, 15*time.Second); found {
		t.Fatal("deleted worker must not be re-inserted into worker_nodes")
	}
}

func TestEvictAccountRuntimeRemovesCrossTenantRoutesOnDeletedWorker(t *testing.T) {
	store := registrytest.NewStore(t)
	insertTestAccountForEviction(t, store, "acc-worker-owner")
	insertTestAccountForEviction(t, store, "acc-tenant")

	svc := NewRegistryService(store, nil, 5, 15)
	now := time.Now()
	nodeID, _, err := svc.CreateProvisionedWorkerForOwner("acc-worker-owner", registry.WorkerTypeNormal, now, 15*time.Second)
	if err != nil {
		t.Fatalf("create worker: %v", err)
	}

	scopedSessionID := scopeTerminalSessionID("acc-tenant", "sess-cross")
	svc.terminalRoutesMu.Lock()
	svc.terminalSessionToNode[scopedSessionID] = terminalSessionRoute{
		NodeID:             nodeID,
		LeaseExpiresUnixMs: now.Add(time.Hour).UnixMilli(),
		LastUsedUnixMs:     now.UnixMilli(),
		CreatedAtUnixMs:    now.UnixMilli(),
	}
	svc.terminalNodeToSessionIDIndex[nodeID] = map[string]struct{}{scopedSessionID: {}}
	svc.terminalRoutesMu.Unlock()

	if _, err := store.Persistence().Queries.DeleteNonAdminAccountByID(context.Background(), "acc-worker-owner"); err != nil {
		t.Fatalf("delete owner account: %v", err)
	}
	svc.EvictAccountRuntime("acc-worker-owner")

	svc.terminalRoutesMu.RLock()
	_, routeStillPresent := svc.terminalSessionToNode[scopedSessionID]
	_, nodeIndexStillPresent := svc.terminalNodeToSessionIDIndex[nodeID]
	svc.terminalRoutesMu.RUnlock()

	if routeStillPresent || nodeIndexStillPresent {
		t.Fatalf("expected cross-tenant in-memory routes on deleted worker to be evicted (route=%v index=%v)", routeStillPresent, nodeIndexStillPresent)
	}
}

func TestExecuteTaskClosesRuntimeWhenTaskRowCascadeDeleted(t *testing.T) {
	store := registrytest.NewStore(t)
	svc := NewRegistryService(store, nil, 5, 15)

	ctx, cancel := context.WithCancel(context.Background())
	record := &taskRecord{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	svc.setTaskRuntime("deleted-task-id", record)

	// Row does not exist in DB (simulating ON DELETE CASCADE right before dispatch).
	svc.executeTask(ctx, "deleted-task-id", "acc-deleted", "echo", []byte(`{}`), 0, "")

	select {
	case <-record.done:
	default:
		t.Fatal("expected task runtime done channel to close when task row is missing")
	}
	if svc.getTaskRuntime("deleted-task-id") != nil {
		t.Fatal("expected task runtime entry to be cleaned up from s.tasks")
	}
}
