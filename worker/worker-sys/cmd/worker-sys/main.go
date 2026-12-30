package main

import (
	"context"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/runner"
)

func main() {
	cfg := config.Load()
	workerbase.RunMain(cfg.BaseConfig, func(ctx context.Context) error {
		return runner.Run(ctx, cfg)
	})
}
