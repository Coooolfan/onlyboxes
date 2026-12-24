package runner

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

type pythonExecRunResult = workerbase.PythonExecResult

func buildCommandResult(dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return buildCommandResultWithContext(context.Background(), dispatch)
}

func buildCommandResultWithContext(baseCtx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return workerbase.DispatchCommand(baseCtx, dispatch, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		switch capability {
		case echoCapabilityName:
			return workerbase.HandleEcho(commandID, dispatch)
		case pythonExecCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, pythonExecCapabilityDeclared, func(req *workerbase.PythonExecPayload) string {
				if strings.TrimSpace(req.Code) == "" {
					return "pythonExec code is required"
				}
				return ""
			}, func(ctx context.Context, req workerbase.PythonExecPayload) (pythonExecRunResult, error) {
				return runPythonExec(ctx, req.Code)
			})
		case terminalExecCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, terminalExecCapabilityDeclared, func(req *terminalExecRequest) string {
				if strings.TrimSpace(req.Command) == "" {
					return "terminalExec command is required"
				}
				return ""
			}, runTerminalExec)
		case terminalLeaseRenewCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, terminalLeaseRenewCapabilityDeclared, func(req *terminalLeaseRenewPayload) string {
				if strings.TrimSpace(req.SessionID) == "" || req.LeaseTTLSec <= 0 {
					return "payload_json is not valid terminalLeaseRenew payload"
				}
				return ""
			}, runTerminalLeaseRenew)
		case terminalResourceCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, terminalResourceCapabilityDeclared, func(req *terminalResourceRequest) string {
				if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.FilePath) == "" {
					return "terminalResource session_id and file_path are required"
				}
				if strings.EqualFold(strings.TrimSpace(req.Action), terminalResourceActionExport) && strings.TrimSpace(req.SignedURL) == "" {
					return "terminalResource signed_url is required for export"
				}
				req.Headers = maps.Clone(req.Headers)
				return ""
			}, runTerminalResource)
		case volumeproto.CapabilityNormalized:
			return buildVolumeLifecycleCommandResult(ctx, commandID, dispatch)
		default:
			return nil
		}
	})
}

func buildVolumeLifecycleCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	var req volumeproto.LifecycleRequest
	if json.Unmarshal(dispatch.GetPayloadJson(), &req) != nil || dispatch.GetDeadlineUnixMs() <= 0 {
		return workerbase.CommandErrorResult(commandID, "invalid_payload", "invalid volume operation")
	}
	commandCtx, cancel := workerbase.WithDispatchDeadline(baseCtx, dispatch)
	defer cancel()
	result, err := volume.Manage(commandCtx, getVolumeConfig().Dir, req)
	if errors.Is(err, volume.ErrInUse) {
		return workerbase.CommandErrorResult(commandID, volumeproto.CodeInUse, "volume is in use")
	}
	if errors.Is(err, volume.ErrNoNBDDevice) {
		return workerbase.CommandErrorResult(commandID, volumeproto.CodeNoNBDDevice, err.Error())
	}
	if err != nil {
		workerbase.Warnf("volume operation %s failed: %v", req.Operation, err)
		return workerbase.CommandErrorResult(commandID, volumeproto.CodeOperationFailed, "storage operation could not be completed")
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return workerbase.CommandErrorResult(commandID, "encode_failed", "failed to encode volume operation result")
	}
	return workerbase.CommandSuccessResult(commandID, payload)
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
