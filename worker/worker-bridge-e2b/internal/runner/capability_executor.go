package runner

import (
	"context"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

type terminalProxyPayload struct {
	SessionID string `json:"session_id"`
	Port      int    `json:"port"`
}

func dispatchCommand(
	baseCtx context.Context,
	dispatch *registryv1.CommandDispatch,
	handlers workerbase.TerminalHandlers,
	resolveProxy func(context.Context, string, int, time.Time) (terminalProxyRunResult, error),
) *registryv1.ConnectRequest {
	return workerbase.DispatchTerminalCommand(baseCtx, dispatch, handlers, func(ctx context.Context, commandID, capability string, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
		if capability != terminalProxyCapabilityName {
			return nil
		}
		return workerbase.HandleJSON(ctx, commandID, dispatch, terminalProxyCapabilityDeclared, func(req *terminalProxyPayload) string {
			if strings.TrimSpace(req.SessionID) == "" || req.Port < 1 || req.Port > 65535 {
				return "terminalProxy requires session_id and a port between 1 and 65535"
			}
			return ""
		}, func(ctx context.Context, req terminalProxyPayload) (terminalProxyRunResult, error) {
			if resolveProxy == nil {
				return terminalProxyRunResult{}, workerbase.NewCodedError("execution_failed", terminalExecNotReadyMessage)
			}
			return resolveProxy(ctx, req.SessionID, req.Port, time.Now())
		})
	})
}
