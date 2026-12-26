package runner

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestComputerUseExecutorExactModeAllowsExactMatch(t *testing.T) {
	executor := newComputerUseExecutor(1024, "exact", []string{"echo"})

	result, err := executor.Execute(context.Background(), computerUseRequest{Command: "echo"})
	if err != nil {
		t.Fatalf("expected command to be allowed, got error %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("expected exit code 0, got %d", result.ExitCode)
	}
}

func TestComputerUseExecutorExactModeRejectsNonExactCommand(t *testing.T) {
	executor := newComputerUseExecutor(1024, "exact", []string{"echo"})

	_, err := executor.Execute(context.Background(), computerUseRequest{Command: "echo hi"})
	assertCodedErrorCode(t, err, computerUseCodeCommandNotAllowed)
}

func TestComputerUseExecutorPrefixModeAllowsCommand(t *testing.T) {
	executor := newComputerUseExecutor(1024, computerUseWhitelistModePrefix, []string{"echo"})

	result, err := executor.Execute(context.Background(), computerUseRequest{Command: "echo hi"})
	if err != nil {
		t.Fatalf("expected command to be allowed, got error %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("expected exit code 0, got %d", result.ExitCode)
	}
}

func TestComputerUseExecutorPrefixModeRejectsNonMatchingCommand(t *testing.T) {
	executor := newComputerUseExecutor(1024, computerUseWhitelistModePrefix, []string{"echo"})

	_, err := executor.Execute(context.Background(), computerUseRequest{Command: "pwd"})
	assertCodedErrorCode(t, err, computerUseCodeCommandNotAllowed)
}

func TestComputerUseExecutorAllowAllModeIgnoresWhitelist(t *testing.T) {
	executor := newComputerUseExecutor(1024, computerUseWhitelistModeAllowAll, []string{})

	result, err := executor.Execute(context.Background(), computerUseRequest{Command: "printf test"})
	if err != nil {
		t.Fatalf("expected command to be allowed, got error %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("expected exit code 0, got %d", result.ExitCode)
	}
}

func TestComputerUseExecutorEmptyWhitelistRejectsAllInExactMode(t *testing.T) {
	executor := newComputerUseExecutor(1024, "exact", []string{})

	_, err := executor.Execute(context.Background(), computerUseRequest{Command: "echo"})
	assertCodedErrorCode(t, err, computerUseCodeCommandNotAllowed)
}

func TestCommandHandlersMapsCommandNotAllowedError(t *testing.T) {
	handlers := commandHandlers{
		computerUse: func(_ context.Context, _ computerUseRequest) (computerUseRunResult, error) {
			return computerUseRunResult{}, workerbase.NewCodedError(computerUseCodeCommandNotAllowed, "command is blocked by whitelist policy")
		},
	}

	req := handlers.dispatch(context.Background(), &registryv1.CommandDispatch{
		CommandId:   "cmd-whitelist",
		Capability:  computerUseCapabilityDeclared,
		PayloadJson: []byte(`{"command":"echo"}`),
	})
	result := req.GetCommandResult()
	if result == nil || result.GetError() == nil {
		t.Fatalf("expected command error, got %#v", result)
	}
	if result.GetError().GetCode() != computerUseCodeCommandNotAllowed {
		t.Fatalf("expected error code %q, got %q", computerUseCodeCommandNotAllowed, result.GetError().GetCode())
	}
}

// TestComputerUseExecutorReleasesSlotWhenGrandchildOutlivesShell guards the
// fix for worker-sys session-busy leaks: a shell that fork()s a long-running
// grandchild used to block exec.Cmd.Run() until the grandchild finished
// naturally, because the grandchild kept the stdout/stderr pipe open. With
// Setpgid + pgid-kill plus Cmd.WaitDelay, Run() must return shortly after the
// context deadline regardless of the grandchild's lifetime.
func TestComputerUseExecutorReleasesSlotWhenGrandchildOutlivesShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test exercises POSIX shell fork semantics")
	}

	executor := newComputerUseExecutor(1024, computerUseWhitelistModeAllowAll, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	maxAllowed := computerUseShellWaitDelay + 5*time.Second
	start := time.Now()
	_, _ = executor.Execute(ctx, computerUseRequest{Command: "sleep 30 & wait"})
	elapsed := time.Since(start)

	if elapsed > maxAllowed {
		t.Fatalf("Execute did not release slot promptly: took %v (budget %v)", elapsed, maxAllowed)
	}
}

func assertCodedErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()

	if err == nil {
		t.Fatalf("expected error with code %q, got nil", wantCode)
	}

	var coded *workerbase.CodedError
	if !errors.As(err, &coded) {
		t.Fatalf("expected *workerbase.CodedError, got %T", err)
	}
	if coded.Code() != wantCode {
		t.Fatalf("expected error code %q, got %q", wantCode, coded.Code())
	}
}
