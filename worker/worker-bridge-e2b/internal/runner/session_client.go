package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/config"
)

type sessionDeps struct {
	handlers       workerbase.TerminalHandlers
	resolveProxy   func(context.Context, string, int, time.Time) (terminalProxyRunResult, error)
	activeSessions func() int32
	recover        func(context.Context, []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult
}

func newSessionHooks(cfg config.Config, deps sessionDeps) workerbase.SessionHooks {
	activeSessions := deps.activeSessions
	if activeSessions == nil {
		activeSessions = func() int32 { return 0 }
	}
	recoverFn := deps.recover
	if recoverFn == nil {
		recoverFn = func(_ context.Context, candidates []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
			return workerbase.MissingRecoveryResults(candidates)
		}
	}
	return workerbase.SessionHooks{
		BuildHello:              func() (*registryv1.ConnectHello, error) { return buildHello(cfg, activeSessions()) },
		RecoverTerminalSessions: recoverFn,
		ActiveSessionCount:      activeSessions,
		DispatchSummaryExtra:    terminalProxyDispatchSummary,
		ExecuteCommand: func(ctx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
			return dispatchCommand(ctx, dispatch, deps.handlers, deps.resolveProxy)
		},
	}
}

func terminalProxyDispatchSummary(capability string, payload []byte) (string, bool) {
	if capability != terminalProxyCapabilityName {
		return "", false
	}
	var req terminalProxyPayload
	if json.Unmarshal(payload, &req) != nil {
		return "", true
	}
	return fmt.Sprintf("session_id_present=%t port=%d", strings.TrimSpace(req.SessionID) != "", req.Port), true
}
