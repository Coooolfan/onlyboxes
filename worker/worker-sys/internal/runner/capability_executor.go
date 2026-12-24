package runner

import (
	"context"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

var runComputerUse = runComputerUseUnavailable
var runReadImage = runReadImageUnavailable

func buildCommandResult(dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return buildCommandResultWithContext(context.Background(), dispatch)
}

func buildCommandResultWithContext(baseCtx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return workerbase.DispatchCommand(baseCtx, dispatch, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		switch capability {
		case computerUseCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, computerUseCapabilityDeclared, func(req *computerUseRequest) string {
				if strings.TrimSpace(req.Command) == "" {
					return "computerUse command is required"
				}
				return ""
			}, runComputerUse)
		case readImageCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, readImageCapabilityDeclared, func(req *readImageRequest) string {
				if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.FilePath) == "" {
					return "readImage session_id and file_path are required"
				}
				return ""
			}, runReadImage)
		default:
			return nil
		}
	})
}

func runComputerUseUnavailable(context.Context, computerUseRequest) (computerUseRunResult, error) {
	return computerUseRunResult{}, newComputerUseError("execution_failed", computerUseNotReadyMessage)
}

func runReadImageUnavailable(context.Context, readImageRequest) (readImageRunResult, error) {
	return readImageRunResult{}, newReadImageError("execution_failed", readImageNotReadyMessage)
}
