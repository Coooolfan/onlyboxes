package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

var errPersistentVolumeConfig = errors.New("persistent volume configuration")

type sessionDeps struct {
	handlers       workerbase.TerminalHandlers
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
		BuildHello: func() (*registryv1.ConnectHello, error) { return buildHello(cfg, activeSessions()) },
		OnConnectAck: func(ack *registryv1.ConnectAck) error {
			if cfg.PersistentVolumeEnabled {
				settings := ack.GetPersistentVolumeConfig()
				if settings == nil {
					return fmt.Errorf("%w: Console did not supply storage settings; configure CONSOLE_VOLUME_*", errPersistentVolumeConfig)
				}
				installed, err := volume.InstallConfig(settings)
				if err != nil {
					return fmt.Errorf("%w: install settings: %w", errPersistentVolumeConfig, err)
				}
				setVolumeConfig(installed)
			} else {
				clearVolumeConfig()
			}
			return nil
		},
		RecoverTerminalSessions: recoverFn,
		ActiveSessionCount:      activeSessions,
		DispatchSummaryExtra:    volumeDispatchSummary,
		ExecuteCommand: func(ctx context.Context, dispatch *registryv1.CommandDispatch) *registryv1.ConnectRequest {
			return dispatchCommand(ctx, dispatch, deps.handlers)
		},
		IsFatalError: func(err error) bool { return errors.Is(err, errPersistentVolumeConfig) },
	}
}

func volumeDispatchSummary(capability string, payload []byte) (string, bool) {
	if capability != volumeproto.CapabilityNormalized {
		return "", false
	}
	var req volumeproto.LifecycleRequest
	if json.Unmarshal(payload, &req) != nil {
		return "", true
	}
	return fmt.Sprintf("operation=%q", req.Operation), true
}
