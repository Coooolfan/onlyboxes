package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/logging"
)

const volumeLifecycleCapabilityName = "volumelifecycle"

func buildCommandResult(dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return buildCommandResultWithContext(context.Background(), dispatch)
}

func buildCommandResultWithContext(baseCtx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	commandID := strings.TrimSpace(dispatch.GetCommandId())
	if commandID == "" {
		return &registryv1.ConnectRequest{
			Payload: &registryv1.ConnectRequest_CommandResult{
				CommandResult: &registryv1.CommandResult{
					CommandId: commandID,
					Error: &registryv1.CommandError{
						Code:    "invalid_command_id",
						Message: "command_id is required",
					},
				},
			},
		}
	}

	if deadline := dispatch.GetDeadlineUnixMs(); deadline > 0 && time.Now().UnixMilli() > deadline {
		return commandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
	}

	capability := strings.TrimSpace(strings.ToLower(dispatch.GetCapability()))
	switch capability {
	case echoCapabilityName:
		return buildEchoCommandResult(commandID, dispatch)
	case pythonExecCapabilityName:
		return buildPythonExecCommandResult(baseCtx, commandID, dispatch)
	case terminalExecCapabilityName:
		return buildTerminalExecCommandResult(baseCtx, commandID, dispatch)
	case terminalLeaseRenewCapabilityName:
		return buildTerminalLeaseRenewCommandResult(baseCtx, commandID, dispatch)
	case terminalResourceCapabilityName:
		return buildTerminalResourceCommandResult(baseCtx, commandID, dispatch)
	case volumeLifecycleCapabilityName:
		return buildVolumeLifecycleCommandResult(baseCtx, commandID, dispatch)
	default:
		return commandErrorResult(commandID, "unsupported_capability", fmt.Sprintf("capability %q is not supported", dispatch.GetCapability()))
	}
}

func withDispatchDeadline(baseCtx context.Context, dispatch *registryv1.CommandDispatch) (context.Context, context.CancelFunc) {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if deadlineUnixMS := dispatch.GetDeadlineUnixMs(); deadlineUnixMS > 0 {
		return context.WithDeadline(baseCtx, time.UnixMilli(deadlineUnixMS))
	}
	return baseCtx, func() {}
}

func buildVolumeLifecycleCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	var req volumeproto.LifecycleRequest
	if json.Unmarshal(dispatch.GetPayloadJson(), &req) != nil || dispatch.GetDeadlineUnixMs() <= 0 {
		return commandErrorResult(commandID, "invalid_payload", "invalid volume operation")
	}
	commandCtx, cancel := withDispatchDeadline(baseCtx, dispatch)
	defer cancel()
	result, err := runVolumeLifecycle(commandCtx, req)
	if errors.Is(err, volume.ErrInUse) {
		return commandErrorResult(commandID, volumeproto.CodeInUse, "volume is in use")
	}
	if errors.Is(err, volume.ErrNoNBDDevice) {
		return commandErrorResult(commandID, volumeproto.CodeNoNBDDevice, err.Error())
	}
	if err != nil {
		logging.Warnf("volume operation %s failed: %v", req.Operation, err)
		return commandErrorResult(commandID, volumeproto.CodeOperationFailed, "storage operation could not be completed")
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return commandErrorResult(commandID, "encode_failed", "failed to encode volume operation result")
	}
	return commandSuccessResult(commandID, payload)
}

func buildTerminalLeaseRenewCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	payload := dispatch.GetPayloadJson()
	decoded := terminalLeaseRenewPayload{}
	if len(payload) == 0 || json.Unmarshal(payload, &decoded) != nil || strings.TrimSpace(decoded.SessionID) == "" || decoded.LeaseTTLSec <= 0 {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "payload_json is not valid terminalLeaseRenew payload")
	}
	commandCtx, cancel := withDispatchDeadline(baseCtx, dispatch)
	defer cancel()
	result, err := runTerminalLeaseRenew(commandCtx, decoded)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return commandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
		}
		var terminalErr *terminalExecError
		if errors.As(err, &terminalErr) {
			return commandErrorResult(commandID, terminalErr.Code(), terminalErr.Error())
		}
		return commandErrorResult(commandID, "execution_failed", fmt.Sprintf("terminalLeaseRenew failed: %v", err))
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return commandErrorResult(commandID, "encode_failed", "failed to encode terminalLeaseRenew payload")
	}
	return commandSuccessResult(commandID, encoded)
}

func buildEchoCommandResult(commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	message := ""
	resultPayload := append([]byte(nil), dispatch.GetPayloadJson()...)
	if len(resultPayload) > 0 {
		decoded := struct {
			Message string `json:"message"`
		}{}
		if err := json.Unmarshal(resultPayload, &decoded); err != nil {
			return commandErrorResult(commandID, "invalid_payload", "payload_json is not valid echo payload")
		}
		message = decoded.Message
	}
	if strings.TrimSpace(message) == "" {
		return commandErrorResult(commandID, "invalid_payload", "echo payload is required")
	}
	if len(resultPayload) == 0 {
		encoded, err := json.Marshal(struct {
			Message string `json:"message"`
		}{
			Message: message,
		})
		if err != nil {
			return commandErrorResult(commandID, "encode_failed", "failed to encode echo payload")
		}
		resultPayload = encoded
	}
	return commandSuccessResult(commandID, resultPayload)
}

type pythonExecPayload struct {
	Code string `json:"code"`
}

type pythonExecResult struct {
	Output   string `json:"output"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
}

type pythonExecRunResult struct {
	Output   string
	Stderr   string
	ExitCode int
}

func buildPythonExecCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	payload := dispatch.GetPayloadJson()
	if len(payload) == 0 {
		return commandErrorResult(commandID, "invalid_payload", "pythonExec payload is required")
	}

	decoded := pythonExecPayload{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return commandErrorResult(commandID, "invalid_payload", "payload_json is not valid pythonExec payload")
	}
	if strings.TrimSpace(decoded.Code) == "" {
		return commandErrorResult(commandID, "invalid_payload", "pythonExec code is required")
	}

	commandCtx, cancel := withDispatchDeadline(baseCtx, dispatch)
	defer cancel()

	execResult, err := runPythonExec(commandCtx, decoded.Code)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return commandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
		}
		return commandErrorResult(commandID, "execution_failed", fmt.Sprintf("pythonExec execution failed: %v", err))
	}

	resultPayload, err := json.Marshal(pythonExecResult{
		Output:   execResult.Output,
		Stderr:   execResult.Stderr,
		ExitCode: execResult.ExitCode,
	})
	if err != nil {
		return commandErrorResult(commandID, "encode_failed", "failed to encode pythonExec payload")
	}
	return commandSuccessResult(commandID, resultPayload)
}

func buildTerminalExecCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	payload := dispatch.GetPayloadJson()
	if len(payload) == 0 {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "terminalExec payload is required")
	}

	decoded := terminalExecPayload{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "payload_json is not valid terminalExec payload")
	}
	if strings.TrimSpace(decoded.Command) == "" {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "terminalExec command is required")
	}

	commandCtx, cancel := withDispatchDeadline(baseCtx, dispatch)
	defer cancel()

	execResult, err := runTerminalExec(commandCtx, decoded)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return commandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
		}
		var terminalErr *terminalExecError
		if errors.As(err, &terminalErr) {
			return commandErrorResult(commandID, terminalErr.Code(), terminalErr.Error())
		}
		return commandErrorResult(commandID, "execution_failed", fmt.Sprintf("terminalExec execution failed: %v", err))
	}

	resultPayload, err := json.Marshal(execResult)
	if err != nil {
		return commandErrorResult(commandID, "encode_failed", "failed to encode terminalExec payload")
	}
	return commandSuccessResult(commandID, resultPayload)
}

func buildTerminalResourceCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	payload := dispatch.GetPayloadJson()
	if len(payload) == 0 {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "terminalResource payload is required")
	}

	decoded := terminalResourcePayload{}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "payload_json is not valid terminalResource payload")
	}
	if strings.TrimSpace(decoded.SessionID) == "" || strings.TrimSpace(decoded.FilePath) == "" {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "terminalResource session_id and file_path are required")
	}
	if strings.EqualFold(strings.TrimSpace(decoded.Action), terminalResourceActionExport) && strings.TrimSpace(decoded.SignedURL) == "" {
		return commandErrorResult(commandID, terminalExecCodeInvalidPayload, "terminalResource signed_url is required for export")
	}

	commandCtx, cancel := withDispatchDeadline(baseCtx, dispatch)
	defer cancel()

	resourceResult, err := runTerminalResource(commandCtx, terminalResourceRequest{
		SessionID: decoded.SessionID,
		FilePath:  decoded.FilePath,
		Action:    decoded.Action,
		SignedURL: decoded.SignedURL,
		Headers:   cloneStringMap(decoded.Headers),
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return commandErrorResult(commandID, "deadline_exceeded", "command deadline exceeded")
		}
		var terminalErr *terminalExecError
		if errors.As(err, &terminalErr) {
			return commandErrorResult(commandID, terminalErr.Code(), terminalErr.Error())
		}
		return commandErrorResult(commandID, "execution_failed", fmt.Sprintf("terminalResource execution failed: %v", err))
	}

	resultPayload, err := json.Marshal(resourceResult)
	if err != nil {
		return commandErrorResult(commandID, "encode_failed", "failed to encode terminalResource payload")
	}
	return commandSuccessResult(commandID, resultPayload)
}

func cloneStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func commandSuccessResult(commandID string, payload []byte) *registryv1.ConnectRequest {
	return &registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_CommandResult{
			CommandResult: &registryv1.CommandResult{
				CommandId:       commandID,
				PayloadJson:     payload,
				CompletedUnixMs: time.Now().UnixMilli(),
			},
		},
	}
}

func commandErrorResult(commandID string, code string, message string) *registryv1.ConnectRequest {
	return &registryv1.ConnectRequest{
		Payload: &registryv1.ConnectRequest_CommandResult{
			CommandResult: &registryv1.CommandResult{
				CommandId:       commandID,
				CompletedUnixMs: time.Now().UnixMilli(),
				Error: &registryv1.CommandError{
					Code:    code,
					Message: message,
				},
			},
		},
	}
}

func runTerminalExecUnavailable(context.Context, terminalExecRequest) (terminalExecRunResult, error) {
	return terminalExecRunResult{}, newTerminalExecError("execution_failed", terminalExecNotReadyMessage)
}

func runTerminalLeaseRenewUnavailable(context.Context, terminalLeaseRenewPayload) (terminalLeaseRenewResult, error) {
	return terminalLeaseRenewResult{}, newTerminalExecError("execution_failed", terminalExecNotReadyMessage)
}

func runTerminalResourceUnavailable(context.Context, terminalResourceRequest) (terminalResourceRunResult, error) {
	return terminalResourceRunResult{}, newTerminalExecError("execution_failed", terminalExecNotReadyMessage)
}

func runVolumeLifecycleUnavailable(context.Context, volumeproto.LifecycleRequest) (volumeproto.LifecycleResult, error) {
	return volumeproto.LifecycleResult{}, errors.New("volume executor is unavailable")
}
