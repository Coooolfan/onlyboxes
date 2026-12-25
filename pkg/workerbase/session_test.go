package workerbase

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRunSessionValidatesRequiredHooks(t *testing.T) {
	ctx := context.Background()
	base := BaseConfig{ConsoleGRPCTarget: "127.0.0.1:1"}

	if _, err := RunSession(ctx, base, SessionHooks{}); err == nil {
		t.Fatal("expected error when BuildHello is nil")
	}
	if err := RunReconnectLoop(ctx, base, SessionHooks{}); err == nil {
		t.Fatal("expected reconnect loop error when BuildHello is nil")
	}
	hooksMissingExecutor := SessionHooks{
		BuildHello: func() (*registryv1.ConnectHello, error) { return &registryv1.ConnectHello{}, nil },
	}
	if _, err := RunSession(ctx, base, hooksMissingExecutor); err == nil {
		t.Fatal("expected error when both HandleDispatch and ExecuteCommand are nil")
	}
	if err := RunReconnectLoop(ctx, base, hooksMissingExecutor); err == nil {
		t.Fatal("expected reconnect loop error when both HandleDispatch and ExecuteCommand are nil")
	}
}

func TestRecoverTerminalSessionsWithTimeoutZeroDoesNotExpireImmediately(t *testing.T) {
	candidates := []*registryv1.TerminalSessionRecoveryCandidate{{SessionId: "s1"}}
	called := false
	results, err := RecoverTerminalSessionsWithTimeout(
		context.Background(),
		0,
		candidates,
		func(ctx context.Context, in []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
			called = true
			if ctx.Err() != nil {
				t.Errorf("expected active context when timeout <= 0, got %v", ctx.Err())
			}
			return []*registryv1.TerminalSessionRecoveryResult{{SessionId: in[0].GetSessionId()}}
		},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called || len(results) != 1 || results[0].GetSessionId() != "s1" {
		t.Fatalf("unexpected results: called=%t results=%v", called, results)
	}
}

func TestHeartbeatLoopReturnsSessionErrWhenOutboundFull(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	outbound := make(chan *registryv1.ConnectRequest, 1)
	outbound <- &registryv1.ConnectRequest{} // Fill outbound to capacity.
	ackCh := make(chan *registryv1.HeartbeatAck, 1)
	errCh := make(chan error, 1)
	sentinel := errors.New("sender failed")

	enteringEnqueue := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- HeartbeatLoop(
			context.Background(),
			outbound,
			ackCh,
			errCh,
			"w1",
			"s1",
			time.Second,
			0,
			time.Millisecond,
			func() int32 {
				close(enteringEnqueue)
				return 0
			},
			noJitter,
		)
	}()

	select {
	case <-enteringEnqueue:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for heartbeat loop to reach enqueue")
	}

	errCh <- sentinel

	select {
	case err := <-done:
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected %v, got %v", sentinel, err)
		}
	case <-time.After(time.Second):
		t.Fatal("HeartbeatLoop deadlocked when outbound was full and sessionErrCh received an error")
	}
}

func TestHeartbeatLoopNonPositiveCallTimeoutDoesNotExpireImmediately(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	for _, timeout := range []time.Duration{0, -time.Second} {
		outbound := make(chan *registryv1.ConnectRequest, 4)
		ackCh := make(chan *registryv1.HeartbeatAck, 1)
		errCh := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)

		go func() {
			done <- HeartbeatLoop(
				ctx,
				outbound,
				ackCh,
				errCh,
				"w1",
				"s1",
				timeout,
				0,
				time.Millisecond,
				nil,
				noJitter,
			)
		}()

		select {
		case req := <-outbound:
			if req.GetHeartbeat() == nil {
				t.Fatalf("expected heartbeat request, got %#v", req)
			}
		case <-time.After(time.Second):
			cancel()
			t.Fatalf("timeout=%s: timed out waiting for first heartbeat", timeout)
		}

		select {
		case err := <-done:
			cancel()
			t.Fatalf("timeout=%s: HeartbeatLoop returned unexpectedly without ack: %v", timeout, err)
		case <-time.After(25 * time.Millisecond):
		}

		ackCh <- &registryv1.HeartbeatAck{HeartbeatIntervalSec: 1}
		cancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("timeout=%s: expected context.Canceled, got %v", timeout, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("timeout=%s: timed out waiting for HeartbeatLoop to exit on cancel", timeout)
		}
	}
}

func TestHeartbeatLoopDrainsStaleAckBeforeSending(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	outbound := make(chan *registryv1.ConnectRequest, 8)
	ackCh := make(chan *registryv1.HeartbeatAck, 4)
	errCh := make(chan error, 1)

	// Pre-buffer stale acks with a huge interval; if not drained they would
	// falsely satisfy the first heartbeat and stall the test for 60s.
	ackCh <- &registryv1.HeartbeatAck{HeartbeatIntervalSec: 60}
	ackCh <- &registryv1.HeartbeatAck{HeartbeatIntervalSec: 60}

	done := make(chan error, 1)
	go func() {
		done <- HeartbeatLoop(
			context.Background(),
			outbound,
			ackCh,
			errCh,
			"w1",
			"s1",
			20*time.Millisecond,
			0,
			5*time.Millisecond,
			nil,
			noJitter,
		)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded after stale acks drained, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("HeartbeatLoop accepted stale buffered ack instead of draining it")
	}
	if len(outbound) < 2 {
		t.Fatalf("expected at least 2 heartbeats, got %d", len(outbound))
	}
}

type stubRecoveryRegistryServer struct {
	registryv1.UnimplementedWorkerRegistryServiceServer
	onAfterConnectAck func(grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error
}

func (s *stubRecoveryRegistryServer) Connect(stream grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	if err := stream.Send(&registryv1.ConnectResponse{
		Payload: &registryv1.ConnectResponse_ConnectAck{
			ConnectAck: &registryv1.ConnectAck{
				SessionId:            "session-recovery-test",
				HeartbeatIntervalSec: 1,
				TerminalSessionRecoveryCandidates: []*registryv1.TerminalSessionRecoveryCandidate{
					{SessionId: "term-1"},
				},
			},
		},
	}); err != nil {
		return err
	}
	if s.onAfterConnectAck != nil {
		return s.onAfterConnectAck(stream)
	}
	return nil
}

func TestRunSessionReturnsNotConnectedOnTerminalRecoveryFailure(t *testing.T) {
	tests := []struct {
		name              string
		recoverFn         func(context.Context, []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult
		onAfterConnectAck func(grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error
	}{
		{
			name: "recovery_timeout",
			recoverFn: func(ctx context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				<-ctx.Done()
				return nil
			},
			onAfterConnectAck: func(stream grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error {
				<-stream.Context().Done()
				return stream.Context().Err()
			},
		},
		{
			name: "recovery_ack_recv_error",
			recoverFn: func(_ context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				return []*registryv1.TerminalSessionRecoveryResult{}
			},
			onAfterConnectAck: func(stream grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return status.Error(codes.Internal, "recovery failed")
			},
		},
		{
			name: "unexpected_recovery_ack_frame",
			recoverFn: func(_ context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				return []*registryv1.TerminalSessionRecoveryResult{}
			},
			onAfterConnectAck: func(stream grpc.BidiStreamingServer[registryv1.ConnectRequest, registryv1.ConnectResponse]) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return stream.Send(&registryv1.ConnectResponse{
					Payload: &registryv1.ConnectResponse_HeartbeatAck{
						HeartbeatAck: &registryv1.HeartbeatAck{HeartbeatIntervalSec: 1},
					},
				})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := grpc.NewServer()
			registryv1.RegisterWorkerRegistryServiceServer(srv, &stubRecoveryRegistryServer{
				onAfterConnectAck: tc.onAfterConnectAck,
			})
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			t.Cleanup(func() {
				srv.Stop()
				_ = lis.Close()
			})
			go func() { _ = srv.Serve(lis) }()

			base := BaseConfig{
				ConsoleGRPCTarget: lis.Addr().String(),
				ConsoleTLS:        false,
				WorkerID:          "w1",
				WorkerSecret:      "secret",
				HeartbeatInterval: time.Second,
				CallTimeout:       50 * time.Millisecond,
			}
			hooks := SessionHooks{
				BuildHello: func() (*registryv1.ConnectHello, error) {
					return &registryv1.ConnectHello{NodeId: "w1", NodeName: "w1"}, nil
				},
				RecoverTerminalSessions: tc.recoverFn,
				ExecuteCommand: func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest {
					return nil
				},
			}
			connected, err := RunSession(context.Background(), base, hooks)
			if err == nil {
				t.Fatal("expected recovery failure error")
			}
			if connected {
				t.Fatalf("expected connected=false on recovery failure (%v), got true", err)
			}
		})
	}
}

func TestHeartbeatLoopTimesOutWhenOutboundStaysFull(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	outbound := make(chan *registryv1.ConnectRequest, 1)
	outbound <- &registryv1.ConnectRequest{} // Simulate stalled sender with full outbound buffer.
	ackCh := make(chan *registryv1.HeartbeatAck, 1)
	errCh := make(chan error, 1)

	done := make(chan error, 1)
	go func() {
		done <- HeartbeatLoop(
			context.Background(),
			outbound,
			ackCh,
			errCh,
			"w1",
			"s1",
			20*time.Millisecond,
			0,
			5*time.Millisecond,
			nil,
			noJitter,
		)
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded when outbound stays full, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("HeartbeatLoop blocked indefinitely when outbound stayed full")
	}
}
