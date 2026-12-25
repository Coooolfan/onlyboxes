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

func TestConnectDoesNotResurrectWorkerDeletedConcurrently(t *testing.T) {
	testCases := []struct {
		name      string
		deleteRow func(t *testing.T, svc *RegistryService, store *registry.Store, nodeID string)
	}{
		{
			name: "account_deleted_mid_connect",
			deleteRow: func(t *testing.T, svc *RegistryService, store *registry.Store, _ string) {
				t.Helper()
				if _, err := store.Persistence().Queries.DeleteNonAdminAccountByID(context.Background(), "acc-owner"); err != nil {
					t.Fatalf("delete owner account: %v", err)
				}
				svc.EvictAccountRuntime("acc-owner")
			},
		},
		{
			name: "worker_deleted_mid_connect",
			deleteRow: func(t *testing.T, svc *RegistryService, _ *registry.Store, nodeID string) {
				t.Helper()
				deleted, err := svc.DeleteProvisionedWorker(nodeID)
				if err != nil || !deleted {
					t.Fatalf("delete provisioned worker: deleted=%v err=%v", deleted, err)
				}
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			store := registrytest.NewStore(t)
			insertTestAccountForEviction(t, store, "acc-owner")

			svc := NewRegistryService(store, nil, 5, 15)
			svc.SetHasher(store.Persistence().Hasher)
			now := time.Now()

			nodeID, secret, err := svc.CreateProvisionedWorkerForOwner("acc-owner", registry.WorkerTypeSys, now, 15*time.Second)
			if err != nil {
				t.Fatalf("create provisioned worker: %v", err)
			}

			// Simulate deletion occurring after Connect authenticated the credential
			// and before Connect persists the registration via Store.Upsert.
			svc.newSessionIDFn = func() (string, error) {
				tc.deleteRow(t, svc, store, nodeID)
				return "session-after-delete", nil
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
				t.Fatalf("expected Unauthenticated when worker deleted concurrently, got %v", err)
			}
			if _, found := store.GetByNodeID(nodeID, now, 15*time.Second); found {
				t.Fatal("concurrent Connect must not resurrect deleted worker row")
			}
			if svc.getSession(nodeID) != nil {
				t.Fatal("concurrent Connect must not leave an active session for deleted worker")
			}
		})
	}
}

func TestEvictAccountRuntimeCancelsInflightTaskOnSharedNormalWorker(t *testing.T) {
	store := registrytest.NewStore(t)
	insertTestAccountForEviction(t, store, "acc-admin")
	insertTestAccountForEviction(t, store, "acc-tenant")

	svc := NewRegistryService(store, nil, 5, 15)
	svc.SetHasher(store.Persistence().Hasher)
	now := time.Now()

	nodeID, secret, err := svc.CreateProvisionedWorkerForOwner("acc-admin", registry.WorkerTypeNormal, now, 15*time.Second)
	if err != nil {
		t.Fatalf("create normal worker: %v", err)
	}

	client, cleanup := newBufClient(t, svc)
	defer cleanup()

	stream, _, err := connectWorker(client, nodeID, secret, "", []string{"echo"})
	if err != nil {
		t.Fatalf("connect normal worker: %v", err)
	}
	defer func() {
		_ = stream.CloseSend()
	}()

	cmdReceived := make(chan struct{}, 1)
	go func() {
		for {
			frame, recvErr := stream.Recv()
			if recvErr != nil {
				return
			}
			if frame.GetCommandDispatch() != nil {
				select {
				case cmdReceived <- struct{}{}:
				default:
				}
			}
		}
	}()

	submitResult, err := svc.SubmitTask(context.Background(), SubmitTaskRequest{
		Capability: "echo",
		InputJSON:  []byte(`{"message":"hello"}`),
		Mode:       TaskModeAsync,
		Timeout:    30 * time.Second,
		OwnerID:    "acc-tenant",
	})
	if err != nil {
		t.Fatalf("submit task: %v", err)
	}
	taskID := submitResult.Task.TaskID
	runtimeRecord := svc.getTaskRuntime(taskID)
	if runtimeRecord == nil {
		t.Fatalf("expected active runtime record for task %s", taskID)
	}

	select {
	case <-cmdReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker to receive task command")
	}

	// Delete the tenant account and evict its runtime state.
	if _, err := store.Persistence().Queries.DeleteNonAdminAccountByID(context.Background(), "acc-tenant"); err != nil {
		t.Fatalf("delete tenant account: %v", err)
	}
	svc.EvictAccountRuntime("acc-tenant")

	select {
	case <-runtimeRecord.done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected inflight task runtime to be canceled and closed on account eviction")
	}
	if svc.getTaskRuntime(taskID) != nil {
		t.Fatal("expected evicted task runtime to be removed from s.tasks")
	}

	session := svc.getSession(nodeID)
	if session == nil {
		t.Fatal("shared normal worker owned by admin must remain connected")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		inflight, _, ok := session.inflightSnapshot("echo")
		if ok && inflight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected shared normal worker inflight to release to 0 after eviction, got %d (ok=%v)", inflight, ok)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEvictAccountRuntimeDoesNotEvictWorkersOnDBError(t *testing.T) {
	store := registrytest.NewStore(t)
	insertTestAccountForEviction(t, store, "acc-other")
	insertTestAccountForEviction(t, store, "acc-deleted")

	svc := NewRegistryService(store, nil, 5, 15)
	now := time.Now()
	nodeID, _, err := svc.CreateProvisionedWorkerForOwner("acc-other", registry.WorkerTypeNormal, now, 15*time.Second)
	if err != nil {
		t.Fatalf("create worker: %v", err)
	}

	session := newActiveSession(nodeID, "conn-healthy", &registryv1.ConnectHello{
		NodeId:       nodeID,
		NodeName:     "shared-worker",
		ExecutorKind: "docker",
	})
	svc.swapSession(session)

	otherTenantSession := scopeTerminalSessionID("acc-other", "sess-alive")
	svc.terminalRoutesMu.Lock()
	svc.terminalSessionToNode[otherTenantSession] = terminalSessionRoute{
		NodeID:             nodeID,
		LeaseExpiresUnixMs: now.Add(time.Hour).UnixMilli(),
		LastUsedUnixMs:     now.UnixMilli(),
		CreatedAtUnixMs:    now.UnixMilli(),
	}
	svc.terminalNodeToSessionIDIndex[nodeID] = map[string]struct{}{otherTenantSession: {}}
	svc.terminalRoutesMu.Unlock()

	// Close the underlying SQL handle to simulate a DB failure during lookup.
	if err := store.Persistence().Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	svc.EvictAccountRuntime("acc-deleted")

	select {
	case <-session.done:
		t.Fatal("healthy worker session must not be disconnected when DB lookup fails")
	default:
	}

	svc.terminalRoutesMu.RLock()
	_, routePresent := svc.terminalSessionToNode[otherTenantSession]
	svc.terminalRoutesMu.RUnlock()
	if !routePresent {
		t.Fatal("other tenant's terminal route must not be dropped when DB lookup fails")
	}
}
