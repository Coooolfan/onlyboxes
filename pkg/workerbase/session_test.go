package workerbase

import (
	"context"
	"errors"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase/workerbasetest"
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

func TestRecoverTerminalSessionsWithTimeoutExpires(t *testing.T) {
	_, err := RecoverTerminalSessionsWithTimeout(
		context.Background(),
		10*time.Millisecond,
		nil,
		func(ctx context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
			<-ctx.Done()
			return nil
		},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected recovery deadline, got %v", err)
	}
}

func TestRunReconnectLoopWaitsBeforeReconnectOnSessionFailure(t *testing.T) {
	waitCalls := 0
	err := RunReconnectLoop(context.Background(), BaseConfig{
		ConsoleGRPCTarget: "127.0.0.1:1",
		CallTimeout:       5 * time.Millisecond,
	}, SessionHooks{
		BuildHello:     func() (*registryv1.ConnectHello, error) { return &registryv1.ConnectHello{}, nil },
		ExecuteCommand: func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest { return nil },
		WaitReconnect: func(context.Context, time.Duration) error {
			waitCalls++
			return context.Canceled
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from WaitReconnect, got %v", err)
	}
	if waitCalls != 1 {
		t.Fatalf("expected WaitReconnect to be called once, got %d", waitCalls)
	}
}

func TestHeartbeatLoopToleratesSingleMissAndFailsAfterTwo(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	outbound := make(chan *registryv1.ConnectRequest, 8)
	acks := make(chan *registryv1.HeartbeatAck, 1)
	errCh := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- HeartbeatLoop(ctx, outbound, acks, errCh, "w1", "s1", 20*time.Millisecond, 0, 5*time.Millisecond, func() int32 { return 7 }, noJitter)
	}()
	first := <-outbound
	if first.GetHeartbeat().GetActiveSessionCount() != 7 {
		t.Fatalf("expected active_session_count=7, got %d", first.GetHeartbeat().GetActiveSessionCount())
	}
	second := <-outbound
	if second.GetHeartbeat() == nil {
		t.Fatal("expected second heartbeat after single missed ack")
	}
	acks <- &registryv1.HeartbeatAck{HeartbeatIntervalSec: 1}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected recovery after one missed ack, got %v", err)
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

func TestRunSessionReturnsNotConnectedOnTerminalRecoveryFailure(t *testing.T) {
	tests := []struct {
		name              string
		recoverFn         func(context.Context, []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult
		onAfterConnectAck func(workerbasetest.Stream) error
	}{
		{
			name: "recovery_timeout",
			recoverFn: func(ctx context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				<-ctx.Done()
				return nil
			},
			onAfterConnectAck: func(stream workerbasetest.Stream) error {
				<-stream.Context().Done()
				return stream.Context().Err()
			},
		},
		{
			name: "recovery_ack_recv_error",
			recoverFn: func(_ context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				return []*registryv1.TerminalSessionRecoveryResult{}
			},
			onAfterConnectAck: func(stream workerbasetest.Stream) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return workerbasetest.ErrInternal("recovery failed")
			},
		},
		{
			name: "unexpected_recovery_ack_frame",
			recoverFn: func(_ context.Context, _ []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
				return []*registryv1.TerminalSessionRecoveryResult{}
			},
			onAfterConnectAck: func(stream workerbasetest.Stream) error {
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return workerbasetest.SendHeartbeatAck(stream, 1)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
				if _, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
					SessionId:            "session-recovery-test",
					HeartbeatIntervalSec: 1,
					TerminalSessionRecoveryCandidates: []*registryv1.TerminalSessionRecoveryCandidate{
						{SessionId: "term-1"},
					},
				}, false); err != nil {
					return err
				}
				return tc.onAfterConnectAck(stream)
			})

			base := BaseConfig{
				ConsoleGRPCTarget: addr,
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
