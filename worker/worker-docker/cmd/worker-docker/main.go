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
	if len(os.Args) > 1 && os.Args[1] == "volume" {
		var err error
		switch {
		case len(os.Args) == 5 && os.Args[2] == "supervise":
			err = volume.Serve(os.Args[3], os.Args[4])
		case len(os.Args) == 5 && os.Args[2] == "provision":
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			err = volume.Provision(ctx, config.Load().VolumeConfigDir, os.Args[3], os.Args[4])
		default:
			err = errors.New("usage: worker-docker volume provision ACCOUNT_ID VOLUME_ID")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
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
