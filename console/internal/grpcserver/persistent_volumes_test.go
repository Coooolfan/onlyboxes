package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestPersistentVolumeLifecycleGuardsMountsAndDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "alice")
	registrytest.SeedAccount(t, store, "bob")
	svc := NewRegistryService(store, nil, 5, 15)
	svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
	hello := &registryv1.ConnectHello{
		NodeId: "volume-node", SupportsManagedVolumes: true,
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: taskCapabilityTerminalExec, MaxInflight: 2},
		},
	}
	hello, _ = svc.configureWorkerVolumes(hello)
	if caps := hello.GetCapabilities(); len(caps) != 2 || normalizeCapability(caps[1].Name) != volumeproto.CapabilityNormalized || caps[1].MaxInflight != 8 {
		t.Fatalf("configured capabilities = %v", caps)
	}
	if err := store.Upsert(hello, "worker-session", time.Now()); err != nil {
		t.Fatal(err)
	}
	worker := newActiveSessionAt(hello.NodeId, "worker-session", hello, time.Now())
	worker.markRecoveryComplete()
	svc.swapSession(worker)

	checkOperation := func(dispatch *registryv1.CommandDispatch, op, backend string) {
		t.Helper()
		var payload volumeproto.LifecycleRequest
		if err := json.Unmarshal(dispatch.GetPayloadJson(), &payload); err != nil {
			t.Fatal(err)
		}
		want := volumeproto.LifecycleRequest{Operation: op, Key: volumeKey("alice", "project"), Backend: backend}
		if dispatch.GetCapability() != volumeproto.CapabilityNormalized || payload != want {
			t.Fatalf("operation got %s %#v, want %#v", dispatch.GetCapability(), payload, want)
		}
	}
	reply := func(dispatch *registryv1.CommandDispatch, payload string, commandErr *registryv1.CommandError) {
		worker.resolvePending(&registryv1.CommandResult{
			CommandId: dispatch.GetCommandId(), PayloadJson: []byte(payload), Error: commandErr,
		})
	}

	created, err := svc.CreateVolume(ctx, "alice", "project")
	if err != nil || created.Status != "creating" {
		t.Fatalf("create = %#v, %v", created, err)
	}
	repeated, err := svc.CreateVolume(ctx, "alice", "project")
	if err != nil || repeated != created {
		t.Fatalf("repeat create = %#v, %v", repeated, err)
	}
	if _, err := svc.GetVolume(ctx, "bob", "project"); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("cross-account get error = %v", err)
	}
	operationDone := make(chan struct{})
	go func() {
		svc.runVolumeOperation(ctx, created)
		close(operationDone)
	}()
	dispatch := receiveCommandDispatch(t, worker)
	checkOperation(dispatch, "create", "")
	reply(dispatch, `{"size_bytes":67108864,"backend":"test-backend"}`, nil)
	<-operationDone
	ready, err := svc.GetVolume(ctx, "alice", "project")
	if err != nil || ready.Status != "ready" || ready.SizeBytes != 67108864 {
		t.Fatalf("ready = %#v, %v", ready, err)
	}

	mountDone := make(chan error, 1)
	go func() {
		outcome, err := svc.dispatchCommand(ctx, taskCapabilityTerminalExec,
			[]byte(`{"command":"pwd","session_id":"obx:alice:session","volume_id":"project"}`),
			5*time.Second, dispatchOptions{ownerID: "alice"})
		mountDone <- errors.Join(err, outcome.err)
	}()
	dispatch = receiveCommandDispatch(t, worker)
	var payload map[string]any
	if err := json.Unmarshal(dispatch.GetPayloadJson(), &payload); err != nil || payload["volume_backend"] != "test-backend" || payload["volume_key"] != volumeKey("alice", "project") || payload["volume_id"] != nil {
		t.Fatalf("terminal payload = %s, %v", dispatch.GetPayloadJson(), err)
	}
	if err := svc.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete during pending mount = %v", err)
	}
	reply(dispatch, `{"session_id":"obx:alice:session","lease_expires_unix_ms":`+strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10)+`}`, nil)
	if err := <-mountDone; err != nil {
		t.Fatalf("mount = %v", err)
	}
	if !worker.tryAcquireCapability(volumeproto.CapabilityNormalized) {
		t.Fatal("could not reserve the background operation slot")
	}
	deleteDone := make(chan error, 1)
	go func() { deleteDone <- svc.DeleteVolume(ctx, "alice", "project") }()
	dispatch = receiveCommandDispatch(t, worker)
	checkOperation(dispatch, "check", "test-backend")
	reply(dispatch, "", &registryv1.CommandError{Code: "volume_in_use", Message: "volume still mounted"})
	if err := <-deleteDone; !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete while mounted = %v", err)
	}
	worker.releaseCapability(volumeproto.CapabilityNormalized)

	go func() { deleteDone <- svc.DeleteVolume(ctx, "alice", "project") }()
	dispatch = receiveCommandDispatch(t, worker)
	checkOperation(dispatch, "check", "test-backend")
	reply(dispatch, `{}`, nil)
	if err := <-deleteDone; err != nil {
		t.Fatalf("delete idle volume = %v", err)
	}
	deleting, err := svc.GetVolume(ctx, "alice", "project")
	if err != nil || deleting.Status != "deleting" {
		t.Fatalf("deleting = %#v, %v", deleting, err)
	}
	outcome, err := svc.dispatchCommand(ctx, taskCapabilityTerminalExec,
		[]byte(`{"command":"pwd","session_id":"obx:alice:next","volume_id":"project"}`),
		time.Second, dispatchOptions{ownerID: "alice"})
	if err != nil || !isCommandErrorCode(outcome.err, "volume_not_ready") {
		t.Fatalf("mount during deletion = %#v, %v", outcome, err)
	}

	operationDone = make(chan struct{})
	go func() {
		svc.runVolumeOperation(ctx, deleting)
		close(operationDone)
	}()
	dispatch = receiveCommandDispatch(t, worker)
	checkOperation(dispatch, "delete", "test-backend")
	reply(dispatch, `{}`, nil)
	<-operationDone
	if _, err := svc.GetVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("get after deletion = %v", err)
	}

	if _, err := svc.CreateVolume(ctx, "alice", "project"); err != nil {
		t.Fatal(err)
	}
	if err := store.Persistence().Queries.CompletePersistentVolumeCreation(ctx, sqlc.CompletePersistentVolumeCreationParams{
		OwnerID: "alice", VolumeID: "project", Backend: "test-backend", SizeBytes: 67108864,
	}); err != nil {
		t.Fatal(err)
	}
	go func() {
		outcome, err := svc.dispatchCommand(ctx, taskCapabilityTerminalExec,
			[]byte(`{"command":"pwd","session_id":"obx:alice:lost","volume_id":"project"}`),
			5*time.Second, dispatchOptions{ownerID: "alice"})
		mountDone <- errors.Join(err, outcome.err)
	}()
	receiveCommandDispatch(t, worker)
	worker.close(errors.New("worker disconnected during attachment"))
	if err := <-mountDone; err == nil {
		t.Fatal("a lost worker result succeeded")
	}
	restarted := NewRegistryService(store, nil, 5, 15)
	if err := restarted.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete after lost mount result and restart = %v", err)
	}
}

func addVolumeWorker(t *testing.T, svc *RegistryService, nodeID string, online bool) *activeSession {
	t.Helper()
	hello := &registryv1.ConnectHello{
		NodeId: nodeID,
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: volumeproto.CapabilityNormalized, MaxInflight: 8},
		},
	}
	if err := svc.store.Upsert(hello, nodeID+"-session", time.Now()); err != nil {
		t.Fatal(err)
	}
	worker := newActiveSessionAt(nodeID, nodeID+"-session", hello, time.Now())
	if online {
		worker.markRecoveryComplete()
		svc.swapSession(worker)
	}
	return worker
}

func TestVolumeCheckAfterWorkerRetirement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "alice")
	registrytest.SeedAccount(t, store, "bob")
	svc := NewRegistryService(store, nil, 5, 15)
	svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
	worker := addVolumeWorker(t, svc, "replacement", true)
	q := store.Persistence().Queries
	if _, err := svc.CreateVolume(ctx, "alice", "project"); err != nil {
		t.Fatal(err)
	}
	if err := q.CompletePersistentVolumeCreation(ctx, sqlc.CompletePersistentVolumeCreationParams{
		OwnerID: "alice", VolumeID: "project", SizeBytes: 64 << 20, Backend: "test-backend",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetPersistentVolumeMount(ctx, sqlc.SetPersistentVolumeMountParams{
		OwnerID: "alice", VolumeID: "project", MountNode: "original", MountSession: "old-session",
	}); err != nil {
		t.Fatal(err)
	}
	addVolumeWorker(t, svc, "original", false)
	if err := svc.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeWorkerUnavailable) {
		t.Fatalf("delete while the original Worker is offline: %v", err)
	}
	if deleted, err := svc.DeleteProvisionedWorker("original"); err != nil || !deleted {
		t.Fatalf("remove Worker: deleted=%t, err=%v", deleted, err)
	}
	if err := q.CreatePersistentVolumeMountAttempt(ctx, sqlc.CreatePersistentVolumeMountAttemptParams{
		OwnerID: "alice", VolumeID: "project", CommandID: "unknown-mount", ExpiresAtUnixMs: time.Now().Add(-time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeWorkerUnavailable) {
		t.Fatalf("delete with an unresolved mount on the retired Worker: %v", err)
	}
	if err := q.CompletePersistentVolumeMountAttempt(ctx, "unknown-mount"); err != nil {
		t.Fatal(err)
	}

	deleteDone := make(chan error, 1)
	for _, reply := range []*registryv1.CommandError{{Code: "volume_in_use"}, nil} {
		go func() { deleteDone <- svc.DeleteVolume(ctx, "alice", "project") }()
		dispatch := receiveCommandDispatch(t, worker)
		var request volumeproto.LifecycleRequest
		if json.Unmarshal(dispatch.GetPayloadJson(), &request) != nil || request.Backend != "test-backend" ||
			request.Operation != "check" || dispatch.GetCapability() != volumeproto.CapabilityNormalized {
			t.Fatalf("unexpected replacement Worker check: %v", dispatch)
		}
		worker.resolvePending(&registryv1.CommandResult{CommandId: dispatch.GetCommandId(), PayloadJson: []byte("{}"), Error: reply})
		err := <-deleteDone
		if reply != nil && !errors.Is(err, ErrVolumeInUse) || reply == nil && err != nil {
			t.Fatalf("deletion after replacement Worker check: %v", err)
		}
	}
	record, err := svc.GetVolume(ctx, "alice", "project")
	if err != nil || record.Status != "deleting" || record.OperationNode != "" {
		t.Fatalf("delete operation remained pinned: %#v, %v", record, err)
	}
	done := make(chan struct{})
	go func() {
		svc.runVolumeOperation(ctx, record)
		close(done)
	}()
	dispatch := receiveCommandDispatch(t, worker)
	if dispatch.GetCapability() != volumeproto.CapabilityNormalized {
		t.Fatalf("unexpected delete dispatch: %v", dispatch)
	}
	worker.resolvePending(&registryv1.CommandResult{CommandId: dispatch.GetCommandId(), PayloadJson: []byte("{}")})
	<-done
	if _, err := svc.GetVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
}

func TestVolumeCreateRetriesOnAnotherWorkerOnlyBeforeNBDMount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := registrytest.NewStore(t)
	registrytest.SeedAccount(t, store, "alice")
	registrytest.SeedAccount(t, store, "bob")
	svc := NewRegistryService(store, nil, 5, 15)
	svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
	available := addVolumeWorker(t, svc, "a-available", true)
	original := addVolumeWorker(t, svc, "z-original", true)

	run := func(record sqlc.PersistentVolume, worker *activeSession, commandError *registryv1.CommandError) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			svc.runVolumeOperation(ctx, record)
			close(done)
		}()
		dispatch := receiveCommandDispatch(t, worker)
		worker.resolvePending(&registryv1.CommandResult{
			CommandId: dispatch.GetCommandId(), PayloadJson: []byte(`{"size_bytes":67108864,"backend":"test-backend"}`),
			Error: commandError,
		})
		<-done
	}

	for _, failure := range []string{"volume_operation_failed", "volume_no_nbd_device"} {
		record, err := svc.CreateVolume(ctx, "alice", failure)
		if err != nil {
			t.Fatal(err)
		}
		record.OperationNode = original.nodeID
		run(record, original, &registryv1.CommandError{Code: failure})
		record, err = svc.GetVolume(ctx, record.OwnerID, record.VolumeID)
		if err != nil {
			t.Fatal(err)
		}
		if failure == "volume_operation_failed" {
			if record.OperationNode != original.nodeID {
				t.Fatal("uncertain operation lost its original Worker")
			}
			continue
		}
		if record.OperationNode != "" || record.LastError != "volume_unavailable" {
			t.Fatalf("failure to reserve an NBD device did not unpin the operation: %#v", record)
		}
		run(record, available, nil)
		if ready, err := svc.GetVolume(ctx, record.OwnerID, record.VolumeID); err != nil || ready.Status != "ready" {
			t.Fatalf("retry on another Worker: %#v, %v", ready, err)
		}
	}
}

func TestVolumeOperationsPauseWhenAssignedWorkerIsRemoved(t *testing.T) {
	for _, state := range []string{"creating", "deleting"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			store := registrytest.NewStore(t)
			registrytest.SeedAccount(t, store, "alice")
			svc := NewRegistryService(store, nil, 5, 15)
			svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
			addVolumeWorker(t, svc, "original", false)
			addVolumeWorker(t, svc, "replacement", true)
			q := store.Persistence().Queries
			if _, err := svc.CreateVolume(ctx, "alice", "project"); err != nil {
				t.Fatal(err)
			}
			if state == "deleting" {
				if err := q.CompletePersistentVolumeCreation(ctx, sqlc.CompletePersistentVolumeCreationParams{
					OwnerID: "alice", VolumeID: "project", SizeBytes: 64 << 20, Backend: "test-backend",
				}); err != nil {
					t.Fatal(err)
				}
				if err := q.BeginPersistentVolumeDeletion(ctx, sqlc.BeginPersistentVolumeDeletionParams{
					OwnerID: "alice", VolumeID: "project",
				}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			svc.nowFn = func() time.Time { return now }
			if err := q.UpdatePersistentVolumeOperation(ctx, sqlc.UpdatePersistentVolumeOperationParams{
				OwnerID: "alice", VolumeID: "project", OperationNode: "original",
				OperationUntilUnixMs: now.Add(-time.Second).UnixMilli(),
			}); err != nil {
				t.Fatal(err)
			}
			pending, err := q.ListPendingVolumeOperations(ctx, now.UnixMilli())
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending operations: %#v, %v", pending, err)
			}
			svc.runVolumeOperation(ctx, pending[0])
			offline, err := svc.GetVolume(ctx, "alice", "project")
			if err != nil || offline.OperationNode != "original" || offline.LastError != "volume_unavailable" {
				t.Fatalf("operation while the registered Worker is offline: %#v, %v", offline, err)
			}
			if deleted, err := svc.DeleteProvisionedWorker("original"); err != nil || !deleted {
				t.Fatalf("remove Worker: deleted=%t, err=%v", deleted, err)
			}
			now = time.UnixMilli(offline.OperationUntilUnixMs + 1)
			pending, err = q.ListPendingVolumeOperations(ctx, now.UnixMilli())
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending operations after removal: %#v, %v", pending, err)
			}
			svc.runVolumeOperation(ctx, pending[0])
			blocked, err := svc.GetVolume(ctx, "alice", "project")
			if err != nil || blocked.Status != "recovery_required" || blocked.OperationNode != "original" ||
				blocked.OperationUntilUnixMs != offline.OperationUntilUnixMs || blocked.LastError != volumeManualRecoveryCode {
				t.Fatalf("operation did not pause for manual recovery: %#v, %v", blocked, err)
			}
			if _, err := svc.CreateVolume(ctx, "alice", "other"); err != nil {
				t.Fatal(err)
			}
			pending, err = q.ListPendingVolumeOperations(ctx, now.Add(time.Hour).UnixMilli())
			if err != nil || len(pending) != 1 || pending[0].VolumeID != "other" {
				t.Fatalf("paused volume remained in the queue: %#v, %v", pending, err)
			}
		})
	}
}

func TestConnectSendsPersistentVolumeConfigOnlyToAuthenticatedSupportedWorker(t *testing.T) {
	store := registrytest.NewStore(t)
	svc := NewRegistryService(store, map[string]string{"worker": "worker-secret"}, 5, 15)
	settings := &registryv1.PersistentVolumeConfig{
		Endpoint: "http://storage.example/", Bucket: "volumes", AccessKeyId: "volume-test",
		SecretAccessKey: "volume-test-secret", Size: "64M", Prefix: "sandbox/prod",
	}
	svc.SetPersistentVolumeConfig(settings)
	client, cleanup := newBufClient(t, svc)
	defer cleanup()

	connect := func(t *testing.T, secret string, supports bool) (*registryv1.ConnectAck, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stream, err := client.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&registryv1.ConnectRequest{Payload: &registryv1.ConnectRequest_Hello{
			Hello: &registryv1.ConnectHello{
				NodeId: "worker", WorkerSecret: secret, SupportsManagedVolumes: supports,
				Capabilities: []*registryv1.CapabilityDeclaration{{Name: "terminalExec", MaxInflight: 1}},
			},
		}}); err != nil {
			t.Fatal(err)
		}
		response, err := stream.Recv()
		return response.GetConnectAck(), err
	}

	t.Run("invalid credential", func(t *testing.T) {
		ack, err := connect(t, "wrong-secret", true)
		if ack != nil || status.Code(err) != codes.Unauthenticated {
			t.Fatalf("invalid worker: received_ack=%t, status=%v", ack != nil, status.Code(err))
		}
	})
	t.Run("legacy worker", func(t *testing.T) {
		ack, err := connect(t, "worker-secret", false)
		if err != nil || ack == nil || ack.GetPersistentVolumeConfig() != nil {
			t.Fatalf("legacy worker: received_ack=%t, received_volume_config=%t, error=%v", ack != nil, ack.GetPersistentVolumeConfig() != nil, err)
		}
	})
	t.Run("supported worker", func(t *testing.T) {
		ack, err := connect(t, "worker-secret", true)
		if err != nil || !proto.Equal(ack.GetPersistentVolumeConfig(), settings) {
			t.Fatalf("supported Worker did not receive its storage configuration: %v", err)
		}
	})
}

func TestVolumeMountChecksPreviousWriter(t *testing.T) {
	for _, tc := range []struct{ name, previousNode, previousSession string }{
		{"node changed", "old", "obx:alice:next"},
		{"session changed", "new", "obx:alice:previous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			store := registrytest.NewStore(t)
			registrytest.SeedAccount(t, store, "alice")
			svc := NewRegistryService(store, nil, 5, 15)
			svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
			old := addVolumeWorker(t, svc, "old", true)
			hello, _ := svc.configureWorkerVolumes(&registryv1.ConnectHello{NodeId: "new", SupportsManagedVolumes: true, Capabilities: []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 1}}})
			if err := store.Upsert(hello, "new-session", time.Now()); err != nil {
				t.Fatal(err)
			}
			next := newActiveSessionAt("new", "new-session", hello, time.Now())
			next.markRecoveryComplete()
			svc.swapSession(next)
			previous := old
			if tc.previousNode == "new" {
				previous = next
			}
			if _, err := svc.CreateVolume(ctx, "alice", "project"); err != nil {
				t.Fatal(err)
			}
			q := store.Persistence().Queries
			if err := q.CompletePersistentVolumeCreation(ctx, sqlc.CompletePersistentVolumeCreationParams{OwnerID: "alice", VolumeID: "project", SizeBytes: 64 << 20, Backend: "storage"}); err != nil {
				t.Fatal(err)
			}
			if err := q.SetPersistentVolumeMount(ctx, sqlc.SetPersistentVolumeMountParams{OwnerID: "alice", VolumeID: "project", MountNode: tc.previousNode, MountSession: tc.previousSession}); err != nil {
				t.Fatal(err)
			}
			for _, busy := range []bool{true, false} {
				done := make(chan error, 1)
				go func() {
					outcome, err := svc.dispatchCommand(ctx, taskCapabilityTerminalExec, []byte(`{"session_id":"obx:alice:next","volume_id":"project","command":"pwd"}`), time.Second, dispatchOptions{ownerID: "alice"})
					done <- errors.Join(err, outcome.err)
				}()
				probe := receiveCommandDispatch(t, previous)
				var req volumeproto.LifecycleRequest
				if probe.GetCapability() != volumeproto.CapabilityNormalized || json.Unmarshal(probe.GetPayloadJson(), &req) != nil || req.Operation != "check" || req.Key != volumeKey("alice", "project") {
					t.Fatalf("unexpected probe %v", probe)
				}
				reply := &registryv1.CommandResult{CommandId: probe.GetCommandId(), PayloadJson: []byte("{}")}
				if busy {
					reply.Error = &registryv1.CommandError{Code: "volume_in_use", Message: "busy"}
				}
				previous.resolvePending(reply)
				if busy {
					if err := <-done; !isCommandErrorCode(err, "volume_in_use") {
						t.Fatalf("mount while busy: %v", err)
					}
					assertNoCommandDispatch(t, next)
				} else {
					cmd := receiveCommandDispatch(t, next)
					if cmd.GetCapability() != taskCapabilityTerminalExec {
						t.Fatalf("unexpected dispatch %v", cmd)
					}
					next.resolvePending(&registryv1.CommandResult{CommandId: cmd.GetCommandId(), PayloadJson: []byte(`{"session_id":"obx:alice:next","lease_expires_unix_ms":` + strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10) + `}`)})
					if err := <-done; err != nil {
						t.Fatal(err)
					}
				}
				node, session := "new", "obx:alice:next"
				if busy {
					node, session = tc.previousNode, tc.previousSession
				}
				row, err := svc.GetVolume(ctx, "alice", "project")
				if err != nil || row.MountNode != node || row.MountSession != session {
					t.Fatalf("mount got (%s,%s), want (%s,%s): %v", row.MountNode, row.MountSession, node, session, err)
				}
			}
		})
	}
}
