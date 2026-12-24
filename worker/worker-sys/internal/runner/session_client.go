package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
)

const (
	sessionBusyErrorCode    = "session_busy"
	sessionBusyErrorMessage = "session busy"
)

// commandSlots bounds concurrent command execution per capability. The slots are
// kept separate so a readImage call cannot block a computerUse call.
type commandSlots struct {
	slots map[string]chan struct{}
}

func newCommandSlots(cfg config.Config) *commandSlots {
	return &commandSlots{
		slots: map[string]chan struct{}{
			computerUseCapabilityName: newSlotChannel(cfg.ComputerUseMaxInflight),
			readImageCapabilityName:   newSlotChannel(cfg.ReadImageMaxInflight),
		},
	}
}

func newSlotChannel(capacity int) chan struct{} {
	capacity = max(capacity, 1)
	slots := make(chan struct{}, capacity)
	for i := 0; i < capacity; i++ {
		slots <- struct{}{}
	}
	return slots
}

// tryAcquire reserves a slot for the capability. Unknown capabilities are let
// through so the executor can report unsupported_capability rather than
// session_busy.
func (s *commandSlots) tryAcquire(capability string) bool {
	if s == nil {
		return false
	}
	slots, ok := s.slots[capability]
	if !ok {
		return true
	}
	select {
	case <-slots:
		return true
	default:
		return false
	}
}

func (s *commandSlots) release(capability string) {
	if s == nil {
		return
	}
	slots, ok := s.slots[capability]
	if !ok {
		return
	}
	select {
	case slots <- struct{}{}:
	default:
	}
}

func newSessionHooks(cfg config.Config) workerbase.SessionHooks {
	// Shared across reconnects so per-capability concurrency caps continue to
	// guard host executions that are still running when a stream drops.
	slots := newCommandSlots(cfg)
	return workerbase.SessionHooks{
		BuildHello:          func() (*registryv1.ConnectHello, error) { return buildHello(cfg) },
		ActiveSessionCount:  func() int32 { return 1 },
		ResetDelayOnConnect: true,
		LogDispatch: func(commandID, capability string, payload []byte) {
			workerbase.Infof(
				"command dispatch received: command_id=%s capability=%s command=%s",
				commandID,
				capability,
				commandDispatchTextForLog(capability, payload),
			)
		},
		HandleDispatch: func(ctx context.Context, outbound chan<- *registryv1.ConnectRequest, errCh chan<- error, dispatch *registryv1.CommandDispatch) bool {
			return handleCommandDispatch(ctx, outbound, errCh, slots, dispatch, buildCommandResultWithContext)
		},
	}
}

func commandDispatchTextForLog(capability string, payload []byte) string {
	rawPayload := strings.TrimSpace(string(payload))
	switch capability {
	case computerUseCapabilityName:
		var decoded computerUseRequest
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.Command) == "" {
			return rawPayload
		}
		return strings.TrimSpace(decoded.Command)
	case readImageCapabilityName:
		var decoded readImageRequest
		if json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.FilePath) == "" {
			return rawPayload
		}
		filePath := strings.TrimSpace(decoded.FilePath)
		if action := workerbase.NormalizeResourceAction(decoded.Action); action != "" {
			return action + " " + filePath
		}
		return filePath
	default:
		return rawPayload
	}
}

func handleCommandDispatch(
	ctx context.Context,
	outbound chan<- *registryv1.ConnectRequest,
	errCh chan<- error,
	commandExecSlots *commandSlots,
	dispatch *registryv1.CommandDispatch,
	executeFn func(context.Context, *registryv1.CommandDispatch) *registryv1.ConnectRequest,
) bool {
	if dispatch == nil {
		workerbase.ReportSessionErr(errCh, errors.New("command dispatch is required"))
		return false
	}
	if executeFn == nil {
		executeFn = buildCommandResultWithContext
	}

	capability := strings.ToLower(strings.TrimSpace(dispatch.GetCapability()))
	if !commandExecSlots.tryAcquire(capability) {
		busyReq := workerbase.CommandErrorResult(strings.TrimSpace(dispatch.GetCommandId()), sessionBusyErrorCode, sessionBusyErrorMessage)
		if workerbase.TryEnqueueRequest(ctx, outbound, busyReq) {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		workerbase.ReportSessionErr(errCh, errors.New("enqueue session_busy result: outbound queue is full"))
		return false
	}

	go func(dispatch *registryv1.CommandDispatch) {
		defer commandExecSlots.release(capability)
		resultReq := executeFn(ctx, dispatch)
		if sendErr := workerbase.EnqueueRequest(ctx, outbound, resultReq); sendErr != nil {
			if errors.Is(sendErr, context.Canceled) || errors.Is(sendErr, context.DeadlineExceeded) {
				return
			}
			workerbase.ReportSessionErr(errCh, fmt.Errorf("enqueue command result: %w", sendErr))
		}
	}(dispatch)
	return true
}
