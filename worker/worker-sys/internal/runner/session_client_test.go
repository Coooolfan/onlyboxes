package runner

import (
	"context"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
)

func TestHandleCommandDispatchBusyReturnsSessionBusyWithoutExecution(t *testing.T) {
	commandExecSlots := newCommandSlots(config.Config{})
	if !commandExecSlots.tryAcquire(computerUseCapabilityName) {
		t.Fatalf("expected to acquire slot for busy-state setup")
	}
	defer commandExecSlots.release(computerUseCapabilityName)

	outbound := make(chan *registryv1.ConnectRequest, 1)
	errCh := make(chan error, 1)
	executed := make(chan struct{}, 1)

	ok := handleCommandDispatch(
		context.Background(),
		outbound,
		errCh,
		commandExecSlots,
		&registryv1.CommandDispatch{
			CommandId:   "cmd-busy",
			Capability:  computerUseCapabilityDeclared,
			PayloadJson: []byte(`{"command":"pwd"}`),
		},
		func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest {
			executed <- struct{}{}
			return workerbase.CommandErrorResult("cmd-busy", "execution_failed", "unexpected execution")
		},
	)
	if !ok {
		t.Fatalf("expected dispatch handling to continue")
	}

	select {
	case <-executed:
		t.Fatalf("execute function should not run while slot is busy")
	default:
	}

	select {
	case err := <-errCh:
		t.Fatalf("expected no session error, got %v", err)
	default:
	}

	select {
	case req := <-outbound:
		result := req.GetCommandResult()
		if result == nil || result.GetCommandId() != "cmd-busy" || result.GetError() == nil {
			t.Fatalf("unexpected busy result: %#v", result)
		}
		if result.GetError().GetCode() != workerbase.CodeSessionBusy || result.GetError().GetMessage() != sessionBusyErrorMessage {
			t.Fatalf("unexpected busy error: %#v", result.GetError())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for session_busy result")
	}
}

func TestHandleCommandDispatchRunsExecutionAndReleasesSlot(t *testing.T) {
	commandExecSlots := newCommandSlots(config.Config{})

	outbound := make(chan *registryv1.ConnectRequest, 1)
	errCh := make(chan error, 1)
	executed := make(chan struct{}, 1)

	ok := handleCommandDispatch(
		context.Background(),
		outbound,
		errCh,
		commandExecSlots,
		&registryv1.CommandDispatch{
			CommandId:   "cmd-run",
			Capability:  computerUseCapabilityDeclared,
			PayloadJson: []byte(`{"command":"pwd"}`),
		},
		func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest {
			executed <- struct{}{}
			return workerbase.CommandErrorResult("cmd-run", "execution_failed", "forced test failure")
		},
	)
	if !ok {
		t.Fatalf("expected dispatch handling to continue")
	}

	select {
	case <-executed:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for execute function")
	}

	select {
	case req := <-outbound:
		if req.GetCommandResult().GetCommandId() != "cmd-run" {
			t.Fatalf("unexpected command result: %#v", req.GetCommandResult())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for command result enqueue")
	}

	select {
	case err := <-errCh:
		t.Fatalf("expected no session error, got %v", err)
	default:
	}

	if !commandExecSlots.tryAcquire(computerUseCapabilityName) {
		t.Fatalf("expected slot to be released after execution")
	}
}

func TestCommandDispatchTextForLogPayloads(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, capability string
		payload          []byte
		want             string
	}{
		{"computer_use_command", computerUseCapabilityName, []byte(`{"command":"pwd"}`), "pwd"},
		{"computer_use_multiline_command", computerUseCapabilityName, []byte("{\"command\":\"echo first\\necho second\"}"), "echo first\necho second"},
		{"computer_use_invalid_payload", computerUseCapabilityName, []byte("not-json"), "not-json"},
		{"computer_use_empty_command", computerUseCapabilityName, []byte(`{"command":"   "}`), `{"command":"   "}`},
		{"read_image_action_and_path", readImageCapabilityName, []byte(`{"session_id":"computerUse","file_path":"/tmp/a.png","action":"read"}`), "read /tmp/a.png"},
		{"read_image_invalid_action", readImageCapabilityName, []byte(`{"session_id":"computerUse","file_path":"/tmp/a.png","action":"invalid"}`), "/tmp/a.png"},
		{"read_image_empty_path", readImageCapabilityName, []byte(`{"session_id":"computerUse","file_path":"   ","action":"read"}`), `{"session_id":"computerUse","file_path":"   ","action":"read"}`},
		{"unsupported_capability", "unknown", []byte(`{"command":"pwd"}`), `{"command":"pwd"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := commandDispatchTextForLog(tc.capability, tc.payload); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestNewCommandSlotsHandlesMaxProtocolInt32InConstantTime(t *testing.T) {
	slots := newCommandSlots(config.Config{
		ComputerUseMaxInflight: int(workerbase.MaxProtocolInt32),
		ReadImageMaxInflight:   int(workerbase.MaxProtocolInt32),
	})
	if !slots.tryAcquire(computerUseCapabilityName) {
		t.Fatal("expected to acquire slot on large capacity channel")
	}
	slots.release(computerUseCapabilityName)
}
