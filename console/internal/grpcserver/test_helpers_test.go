package grpcserver

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type workerConnectStream = grpc.BidiStreamingClient[registryv1.ConnectRequest, registryv1.ConnectResponse]

func newActiveSession(nodeID string, sessionID string, hello *registryv1.ConnectHello) *activeSession {
	session := newActiveSessionAt(nodeID, sessionID, hello, time.Now())
	session.markRecoveryComplete()
	return session
}

func newTestRegistryServiceWithCredentials(
	t testing.TB,
	store *registry.Store,
	creds map[string]string,
	heartbeatIntervalSec int32,
	offlineTTLSec int32,
) *RegistryService {
	t.Helper()
	if store == nil {
		store = registrytest.NewStore(t)
	}
	for nodeID, secret := range creds {
		registrytest.SeedWorkerWithSecret(t, store, nodeID, secret)
	}
	return NewRegistryService(store, heartbeatIntervalSec, offlineTTLSec)
}

func newBufClient(t *testing.T, svc registryv1.WorkerRegistryServiceServer) registryv1.WorkerRegistryServiceClient {
	t.Helper()

	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	registryv1.RegisterWorkerRegistryServiceServer(server, svc)
	go func() {
		_ = server.Serve(listener)
	}()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return listener.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		server.Stop()
		_ = listener.Close()
		t.Fatalf("failed to dial bufnet: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
		_ = listener.Close()
	})
	return registryv1.NewWorkerRegistryServiceClient(conn)
}

func hasWorkerCredential(store *registry.Store, nodeID string) bool {
	cred, err := store.Persistence().Queries.GetWorkerCredentialByNode(context.Background(), strings.TrimSpace(nodeID))
	return err == nil && strings.TrimSpace(cred.SecretHash) != ""
}

func seedTerminalSessionRoute(t testing.TB, store *registry.Store, route sqlc.UpsertTerminalSessionRouteParams) {
	t.Helper()
	if _, err := store.Persistence().Queries.UpsertTerminalSessionRoute(context.Background(), route); err != nil {
		t.Fatalf("seed terminal session route %s/%s: %v", route.OwnerID, route.SessionID, err)
	}
}

type testTerminalSessionRouteSnapshot struct {
	NodeID             string
	LastUsedUnixMs     int64
	LeaseExpiresUnixMs int64
	CreatedAtUnixMs    int64
	RecoveryState      terminalSessionRecoveryState
	ReservationID      uint64
}

func (s *RegistryService) terminalSessionRouteSnapshot(sessionID string, now time.Time) (testTerminalSessionRouteSnapshot, bool) {
	if s == nil {
		return testTerminalSessionRouteSnapshot{}, false
	}
	normalizedSessionID := strings.TrimSpace(sessionID)
	if normalizedSessionID == "" {
		return testTerminalSessionRouteSnapshot{}, false
	}
	nowUnixMs := routeNowUnixMs(now)

	s.terminalRoutesMu.Lock()
	defer s.terminalRoutesMu.Unlock()

	if res, ok := s.terminalRouteReservations[normalizedSessionID]; ok {
		if res.ExpiresAtUnixMs > 0 && res.ExpiresAtUnixMs <= nowUnixMs {
			delete(s.terminalRouteReservations, normalizedSessionID)
		} else {
			return testTerminalSessionRouteSnapshot{
				NodeID:        res.NodeID,
				RecoveryState: s.terminalSessionRecoveryStateForNode(res.NodeID),
				ReservationID: res.ReservationID,
			}, true
		}
	}

	persisted, found, err := s.loadActiveConfirmedRoute(normalizedSessionID, nowUnixMs)
	if err != nil || !found {
		return testTerminalSessionRouteSnapshot{}, false
	}
	return testTerminalSessionRouteSnapshot{
		NodeID:             persisted.NodeID,
		LastUsedUnixMs:     persisted.LastUsedUnixMs,
		LeaseExpiresUnixMs: persisted.LeaseExpiresUnixMs,
		CreatedAtUnixMs:    persisted.CreatedAtUnixMs,
		RecoveryState:      s.terminalSessionRecoveryStateForNode(persisted.NodeID),
	}, true
}

func connectWorker(
	client registryv1.WorkerRegistryServiceClient,
	workerID string,
	secret string,
	capabilities []string,
) (workerConnectStream, string, error) {
	hello := &registryv1.ConnectHello{
		NodeId:       workerID,
		WorkerSecret: secret,
	}
	for _, capability := range capabilities {
		hello.Capabilities = append(hello.Capabilities, &registryv1.CapabilityDeclaration{Name: capability})
	}
	return connectWorkerWithHello(client, hello)
}

func connectWorkerWithHello(
	client registryv1.WorkerRegistryServiceClient,
	hello *registryv1.ConnectHello,
) (workerConnectStream, string, error) {
	stream, err := client.Connect(context.Background())
	if err != nil {
		return nil, "", err
	}

	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_Hello{Hello: hello},
	}); err != nil {
		return nil, "", err
	}

	resp, err := stream.Recv()
	if err != nil {
		return nil, "", err
	}
	ack := resp.GetConnectAck()
	if ack == nil {
		return nil, "", fmt.Errorf("expected connect_ack, got %#v", resp.GetPayload())
	}
	hasTerminalExec := false
	for _, capability := range hello.GetCapabilities() {
		if normalizeCapability(capability.GetName()) == taskCapabilityTerminalExec {
			hasTerminalExec = true
			break
		}
	}
	if hasTerminalExec {
		results := make([]*registryv1.TerminalSessionRecoveryResult, 0, len(ack.GetTerminalSessionRecoveryCandidates()))
		for _, candidate := range ack.GetTerminalSessionRecoveryCandidates() {
			results = append(results, &registryv1.TerminalSessionRecoveryResult{
				SessionId: candidate.GetSessionId(),
				Status:    registryv1.TerminalSessionRecoveryResult_RECOVERED,
			})
		}
		if err := stream.Send(&registryv1.ConnectRequest{
			Payload: &registryv1.ConnectRequest_TerminalSessionRecoveryReport{
				TerminalSessionRecoveryReport: &registryv1.TerminalSessionRecoveryReport{Results: results},
			},
		}); err != nil {
			return nil, "", err
		}
		recoveryAck, err := stream.Recv()
		if err != nil {
			return nil, "", err
		}
		if recoveryAck.GetTerminalSessionRecoveryAck() == nil {
			return nil, "", fmt.Errorf("expected terminal_session_recovery_ack, got %#v", recoveryAck.GetPayload())
		}
	}
	return stream, ack.GetSessionId(), nil
}

func connectTerminalWorker(
	t *testing.T,
	client registryv1.WorkerRegistryServiceClient,
	nodeID string,
	secret string,
	capacity *registryv1.TerminalSessionCapacity,
) (workerConnectStream, string) {
	t.Helper()
	stream, sessionID, err := connectWorkerWithHello(client, &registryv1.ConnectHello{
		NodeId:                  nodeID,
		WorkerSecret:            secret,
		Capabilities:            []*registryv1.CapabilityDeclaration{{Name: taskCapabilityTerminalExec, MaxInflight: 4}},
		TerminalSessionCapacity: capacity,
	})
	if err != nil {
		t.Fatalf("connect terminal worker %s: %v", nodeID, err)
	}
	t.Cleanup(func() {
		_ = stream.CloseSend()
	})
	return stream, sessionID
}

func sendHeartbeatAndExpectAck(t *testing.T, stream workerConnectStream, frame *registryv1.HeartbeatFrame) {
	t.Helper()
	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_Heartbeat{Heartbeat: frame},
	}); err != nil {
		t.Fatalf("send heartbeat for %s: %v", frame.GetNodeId(), err)
	}
	response, err := stream.Recv()
	if err != nil || response.GetHeartbeatAck() == nil {
		t.Fatalf("expected heartbeat_ack for %s: response=%#v err=%v", frame.GetNodeId(), response, err)
	}
}

func waitForTaskSucceeded(t *testing.T, svc *RegistryService, taskID string, ownerID string) TaskSnapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshot, found := svc.GetTask(taskID, ownerID)
		if !found {
			t.Fatalf("task %s disappeared", taskID)
		}
		if snapshot.Status == TaskStatusSucceeded {
			return snapshot
		}
		if isTaskTerminal(snapshot.Status) {
			t.Fatalf("task %s ended unsuccessfully: %#v", taskID, snapshot)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for task %s: %#v", taskID, snapshot)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func receiveCommandDispatch(t *testing.T, session *activeSession) *registryv1.CommandDispatch {
	t.Helper()
	select {
	case response := <-session.commandOutbound:
		dispatch := response.GetCommandDispatch()
		if dispatch == nil {
			t.Fatalf("expected command dispatch, got %#v", response.GetPayload())
		}
		return dispatch
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for command dispatch on %s", session.nodeID)
		return nil
	}
}

func assertNoCommandDispatch(t *testing.T, session *activeSession) {
	t.Helper()
	select {
	case response := <-session.commandOutbound:
		t.Fatalf("unexpected command dispatch on %s: %#v", session.nodeID, response.GetPayload())
	case <-time.After(50 * time.Millisecond):
	}
}

func recvStreamCommandDispatch(t *testing.T, stream workerConnectStream) *registryv1.CommandDispatch {
	t.Helper()
	response, err := stream.Recv()
	if err != nil || response.GetCommandDispatch() == nil {
		t.Fatalf("receive command dispatch: response=%#v err=%v", response, err)
	}
	return response.GetCommandDispatch()
}

func sendStreamCommandResult(t *testing.T, stream workerConnectStream, result *registryv1.CommandResult) {
	t.Helper()
	if err := stream.Send(&registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_CommandResult{CommandResult: result},
	}); err != nil {
		t.Fatalf("send command result %s: %v", result.GetCommandId(), err)
	}
}

func capacityExceededCommandResult(commandID string, now time.Time) *registryv1.CommandResult {
	return &registryv1.CommandResult{
		CommandId: commandID,
		Error: &registryv1.CommandError{
			Code:    terminalSessionCapacityExceededCode,
			Message: "terminal session capacity exceeded",
		},
		CompletedUnixMs: now.UnixMilli(),
	}
}

func terminalExecSuccessResult(commandID string, sessionID string, now time.Time) *registryv1.CommandResult {
	return &registryv1.CommandResult{
		CommandId:       commandID,
		PayloadJson:     []byte(`{"session_id":"` + sessionID + `","stdout":"ok","lease_expires_unix_ms":4102444800000}`),
		CompletedUnixMs: now.UnixMilli(),
	}
}
