package runner

import (
	"context"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

type commandHandlers struct {
	computerUse func(context.Context, computerUseRequest) (computerUseRunResult, error)
	readImage   func(context.Context, workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error)
}

func (h commandHandlers) dispatch(baseCtx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
	return workerbase.DispatchCommand(baseCtx, dispatch, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		switch capability {
		case computerUseCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, computerUseCapabilityDeclared, func(req *computerUseRequest) string {
				if strings.TrimSpace(req.Command) == "" {
					return "computerUse command is required"
				}
				return ""
			}, func(ctx context.Context, req computerUseRequest) (computerUseRunResult, error) {
				if h.computerUse == nil {
					return computerUseRunResult{}, workerbase.NewCodedError("execution_failed", computerUseNotReadyMessage)
				}
				return h.computerUse(ctx, req)
			})
		case readImageCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, readImageCapabilityDeclared, func(req *workerbase.TerminalResourcePayload) string {
				if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.FilePath) == "" {
					return "readImage session_id and file_path are required"
				}
				return ""
			}, func(ctx context.Context, req workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
				if h.readImage == nil {
					return workerbase.TerminalResourceResult{}, workerbase.NewCodedError("execution_failed", readImageNotReadyMessage)
				}
				return h.readImage(ctx, req)
			})
		default:
			return nil
		}
	})
}
