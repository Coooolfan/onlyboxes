package runner

import (
	"context"
	"encoding/json"
	"errors"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func dispatchCommand(baseCtx context.Context, dispatch *registryv1.CommandDispatch, handlers workerbase.TerminalHandlers) *registryv1.ConnectRequest {
	return workerbase.DispatchTerminalCommand(baseCtx, dispatch, handlers, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		if capability == volumeproto.CapabilityNormalized {
			return buildVolumeLifecycleCommandResult(ctx, commandID, dispatch)
		}
		return nil
	})
}

func buildVolumeLifecycleCommandResult(baseCtx context.Context, commandID string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	var req volumeproto.LifecycleRequest
	if json.Unmarshal(dispatch.GetPayloadJson(), &req) != nil || dispatch.GetDeadlineUnixMs() <= 0 {
		return workerbase.CommandErrorResult(commandID, workerbase.CodeInvalidPayload, "invalid volume operation")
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
