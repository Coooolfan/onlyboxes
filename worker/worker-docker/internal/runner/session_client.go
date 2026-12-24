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

func newSessionHooks(cfg config.Config) workerbase.SessionHooks {
	return workerbase.SessionHooks{
		BuildHello: func() (*registryv1.ConnectHello, error) { return buildHello(cfg) },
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
		IsFatalError:        func(err error) bool { return errors.Is(err, errPersistentVolumeConfig) },
	}
}

func runSession(ctx context.Context, cfg config.Config) error {
	_, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg))
	return err
}

func commandDispatchSummaryForLog(capability string, payload []byte) string {
	return workerbase.TerminalCommandDispatchSummary(capability, payload, func(capName string, raw []byte) (string, bool) {
		if capName != volumeproto.CapabilityNormalized {
			return "", false
		}
		var req volumeproto.LifecycleRequest
		if json.Unmarshal(raw, &req) != nil {
			return "", true
		}
		return fmt.Sprintf("operation=%q", req.Operation), true
	})
}
