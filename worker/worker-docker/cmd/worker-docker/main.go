package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/logging"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/runner"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/volume"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == volume.SupervisorMode {
		if err := volume.Serve(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "worker-docker does not accept arguments")
		os.Exit(2)
	}
	cfg := config.Load()
	logging.Configure(cfg.LogLevel, cfg.LogFormat, cfg.LogAddSource)
	if cfg.ConfigFile != "" {
		logging.Infof("config file loaded: %s", cfg.ConfigFile)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := runner.Run(ctx, cfg); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			logging.Infof("worker stopped: %v", err)
			return
		}
		logging.Fatalf("worker stopped with error: %v", err)
	}
}
