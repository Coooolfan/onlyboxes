package main

import (
	"context"
	"fmt"
	"os"

	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/runner"
)

func main() {
	if volume.MaybeRunSupervisor() {
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "worker-docker does not accept arguments")
		os.Exit(2)
	}
	cfg := config.Load()
	workerbase.RunMain(cfg.BaseConfig, func(ctx context.Context) error {
		return runner.Run(ctx, cfg)
	})
}
