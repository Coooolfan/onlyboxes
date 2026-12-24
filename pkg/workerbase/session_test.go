package workerbase

import (
	"context"
	"testing"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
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
