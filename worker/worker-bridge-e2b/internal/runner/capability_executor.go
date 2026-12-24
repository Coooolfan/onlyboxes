package runner

import (
	"context"
	"maps"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

type pythonExecRunResult = workerbase.PythonExecResult

type terminalProxyPayload struct {
	SessionID string `json:"session_id"`
	Port      int    `json:"port"`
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
		case terminalProxyCapabilityName:
			return workerbase.HandleJSON(ctx, commandID, dispatch, terminalProxyCapabilityDeclared, func(req *terminalProxyPayload) string {
				if strings.TrimSpace(req.SessionID) == "" || req.Port < 1 || req.Port > 65535 {
					return "terminalProxy requires session_id and a port between 1 and 65535"
				}
				return ""
			}, func(ctx context.Context, req terminalProxyPayload) (terminalProxyRunResult, error) {
				return runTerminalProxy(ctx, req.SessionID, req.Port, time.Now())
			})
		default:
			return nil
		}
	})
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

func runTerminalProxyUnavailable(context.Context, string, int, time.Time) (terminalProxyRunResult, error) {
	return terminalProxyRunResult{}, newTerminalExecError("execution_failed", terminalExecNotReadyMessage)
}
