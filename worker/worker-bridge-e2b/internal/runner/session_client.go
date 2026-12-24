package runner

import (
	"context"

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
		ActiveSessionCount:  func() int32 { return activeSessionCountFn() },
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
