package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/config"
)

func newSessionHooks(cfg config.Config) workerbase.SessionHooks {
	return workerbase.SessionHooks{
		BuildHello: func() (*registryv1.ConnectHello, error) { return buildHello(cfg) },
		RecoverTerminalSessions: func(ctx context.Context, candidates []*registryv1.TerminalSessionRecoveryCandidate) []*registryv1.TerminalSessionRecoveryResult {
			return recoverTerminalSessionsFn(ctx, candidates)
		},
		ActiveSessionCount: func() int32 { return activeSessionCountFn() },
		LogDispatch: func(commandID, capability string, payload []byte) {
			workerbase.Infof(
				"command dispatch received: command_id=%s capability=%s summary=%s",
				commandID,
				capability,
				commandDispatchSummaryForLog(capability, payload),
			)
		},
		ExecuteCommand:      buildCommandResultWithContext,
		WaitReconnect:       waitReconnect,
		ApplyJitter:         applyJitter,
		ResetDelayOnConnect: true,
	}
}

func runSession(ctx context.Context, cfg config.Config) error {
	_, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg))
	return err
}

func commandDispatchSummaryForLog(capability string, payload []byte) string {
	return workerbase.TerminalCommandDispatchSummary(capability, payload, func(capName string, raw []byte) (string, bool) {
		if capName != terminalProxyCapabilityName {
			return "", false
		}
		var req terminalProxyPayload
		if json.Unmarshal(raw, &req) != nil {
			return "", true
		}
		return fmt.Sprintf("session_id_present=%t port=%d", strings.TrimSpace(req.SessionID) != "", req.Port), true
	})
}
