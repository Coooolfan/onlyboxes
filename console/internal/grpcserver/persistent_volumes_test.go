package grpcserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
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
	svc := NewRegistryService(store, nil, 5, 15, time.Minute)
	svc.SetPersistentVolumeConfig(&registryv1.PersistentVolumeConfig{})
	hello := &registryv1.ConnectHello{
		NodeId: "volume-node",
		Capabilities: []*registryv1.CapabilityDeclaration{
			{Name: taskCapabilityTerminalExec, MaxInflight: 2},
			{Name: volumeLifecycleCapability, MaxInflight: 1},
		},
	}
	if err := store.Upsert(hello, "worker-session", time.Now()); err != nil {
		t.Fatal(err)
	}
	worker := newActiveSessionAt(hello.NodeId, "worker-session", hello, time.Now())
	worker.markRecoveryComplete()
	svc.swapSession(worker)

	checkOperation := func(dispatch *registryv1.CommandDispatch, op, backend string) {
		t.Helper()
		var payload volumeLifecycleRequest
		if err := json.Unmarshal(dispatch.GetPayloadJson(), &payload); err != nil {
			t.Fatal(err)
		}
		want := volumeLifecycleRequest{Operation: op, Key: volumeKey("alice", "project"), Backend: backend}
		if dispatch.GetCapability() != volumeLifecycleCapability || payload != want {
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
			[]byte(`{"command":"pwd","session_id":"obx:alice:session","volume_id":"obx:alice:project"}`),
			5*time.Second, dispatchOptions{ownerID: "alice"})
		mountDone <- errors.Join(err, outcome.err)
	}()
	dispatch = receiveCommandDispatch(t, worker)
	var payload map[string]any
	if err := json.Unmarshal(dispatch.GetPayloadJson(), &payload); err != nil || payload["volume_backend"] != "test-backend" {
		t.Fatalf("terminal payload = %s, %v", dispatch.GetPayloadJson(), err)
	}
	if err := svc.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete during pending mount = %v", err)
	}
	reply(dispatch, `{"session_id":"obx:alice:session","lease_expires_unix_ms":`+strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10)+`}`, nil)
	if err := <-mountDone; err != nil {
		t.Fatalf("mount = %v", err)
	}
	deleteDone := make(chan error, 1)
	go func() { deleteDone <- svc.DeleteVolume(ctx, "alice", "project") }()
	dispatch = receiveCommandDispatch(t, worker)
	checkOperation(dispatch, "check", "test-backend")
	reply(dispatch, "", &registryv1.CommandError{Code: "volume_in_use", Message: "volume still mounted"})
	if err := <-deleteDone; !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete while mounted = %v", err)
	}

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
		[]byte(`{"command":"pwd","session_id":"obx:alice:next","volume_id":"obx:alice:project"}`),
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
			[]byte(`{"command":"pwd","session_id":"obx:alice:lost","volume_id":"obx:alice:project"}`),
			5*time.Second, dispatchOptions{ownerID: "alice"})
		mountDone <- errors.Join(err, outcome.err)
	}()
	receiveCommandDispatch(t, worker)
	worker.close(errors.New("worker disconnected during attachment"))
	if err := <-mountDone; err == nil {
		t.Fatal("a lost worker result succeeded")
	}
	restarted := NewRegistryService(store, nil, 5, 15, time.Minute)
	if err := restarted.DeleteVolume(ctx, "alice", "project"); !errors.Is(err, ErrVolumeInUse) {
		t.Fatalf("delete after lost mount result and restart = %v", err)
	}
}

func TestConnectSendsPersistentVolumeConfigOnlyToAuthenticatedSupportedWorker(t *testing.T) {
	store := registrytest.NewStore(t)
	svc := NewRegistryService(store, map[string]string{"worker": "worker-secret"}, 5, 15, time.Minute)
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
