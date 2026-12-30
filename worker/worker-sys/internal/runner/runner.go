package runner

import (
	"context"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
)

const (
	computerUseCapabilityName     = "computeruse"
	computerUseCapabilityDeclared = "computerUse"
	readImageCapabilityName       = "readimage"
	readImageCapabilityDeclared   = "readImage"
)

func Run(ctx context.Context, cfg config.Config) error {
	if err := workerbase.ValidateWorkerIdentity(cfg.BaseConfig); err != nil {
		return err
	}

	executor := newComputerUseExecutor(cfg.ComputerUseOutputLimitByte, cfg.ComputerUseWhitelistMode, cfg.ComputerUseWhitelist)
	handlers := commandHandlers{
		computerUse: executor.Execute,
		readImage:   newReadImageExecutor(cfg.ReadImageAllowedPaths).Execute,
	}
	workerbase.Infof(
		"computerUse whitelist configured: mode=%s count=%d",
		cfg.ComputerUseWhitelistMode,
		len(cfg.ComputerUseWhitelist),
	)
	workerbase.Infof(
		"readImage allowed paths configured: count=%d",
		len(cfg.ReadImageAllowedPaths),
	)

	return workerbase.RunReconnectLoop(ctx, cfg.BaseConfig, newSessionHooks(cfg, handlers))
}
