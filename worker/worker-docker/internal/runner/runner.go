package runner

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-docker/internal/config"
)

const (
	echoCapabilityName             = workerbase.CapEcho
	pythonExecCapabilityName       = workerbase.CapPythonExec
	pythonExecCapabilityDeclared   = workerbase.CapPythonExecDeclared
	defaultPythonExecDockerImage   = "ghcr.io/astral-sh/uv:python3.12-bookworm-slim"
	defaultPythonExecMemoryLimit   = "256m"
	defaultPythonExecCPULimit      = "1.0"
	defaultPythonExecPidsLimit     = 128
	defaultTerminalExecDockerImage = "coolfan1024/onlyboxes-runtime:default"
	defaultTerminalExecMemoryLimit = "256m"
	defaultTerminalExecCPULimit    = "1.0"
	defaultTerminalExecPidsLimit   = 128
	pythonExecContainerPrefix      = "onlyboxes-pythonexec-"
	pythonExecManagedLabel         = "onlyboxes.managed=true"
	pythonExecCapabilityLabel      = "onlyboxes.capability=pythonExec"
	pythonExecRuntimeLabel         = "onlyboxes.runtime=worker-docker"
	pythonExecCleanupTimeout       = 3 * time.Second
	pythonExecInspectTimeout       = 2 * time.Second
	defaultMaxInflight             = 4
)

var waitReconnect = workerbase.WaitReconnectDelay
var applyJitter = workerbase.JitterDuration
var runPythonExec = newPythonExecRunner("", "", "", 0, "").Execute
var runTerminalExec = runTerminalExecUnavailable
var runTerminalLeaseRenew = runTerminalLeaseRenewUnavailable
var runTerminalResource = runTerminalResourceUnavailable
var runDockerCommand = runDockerCommandCLI
var pythonExecContainerNameFn = newPythonExecContainerName
var activeSessionCountFn = func() int32 { return 0 }

func Run(ctx context.Context, cfg config.Config) error {
	if err := workerbase.ValidateWorkerIdentity(cfg.BaseConfig); err != nil {
		return err
	}
	if err := workerbase.ValidateTerminalMaxActiveSessions(cfg.TerminalMaxActiveSessions); err != nil {
		return err
	}
	if err := validateProxyConfig(cfg); err != nil {
		return err
	}
	if cfg.PersistentVolumeEnabled {
		if err := volume.ValidateHost(); err != nil {
			return fmt.Errorf("WORKER_PERSISTENT_VOLUME_ENABLED: %w", err)
		}
	}
	terminalDockerNetwork, pythonDockerNetwork := resolveDockerNetworks(cfg)
	if terminalDockerNetwork != "" {
		if err := ensureSandboxDockerNetwork(ctx, terminalDockerNetwork); err != nil {
			return fmt.Errorf("initialize sandbox docker network: %w", err)
		}
	}

	terminalManager := newTerminalSessionManager(terminalSessionManagerConfig{
		WorkerID:           cfg.WorkerID,
		LeaseMinSec:        cfg.TerminalLeaseMinSec,
		LeaseMaxSec:        cfg.TerminalLeaseMaxSec,
		LeaseDefaultSec:    cfg.TerminalLeaseDefaultSec,
		OutputLimitBytes:   cfg.TerminalOutputLimitBytes,
		ExportMaxBytes:     cfg.TerminalExportMaxBytes,
		DockerImage:        cfg.TerminalExecDockerImage,
		MemoryLimit:        cfg.TerminalExecMemoryLimit,
		CPULimit:           cfg.TerminalExecCPULimit,
		PidsLimit:          cfg.TerminalExecPidsLimit,
		DockerNetwork:      terminalDockerNetwork,
		SessionMaxInflight: cfg.TerminalSessionMaxInflight,
		MaxActiveSessions:  cfg.TerminalMaxActiveSessions,
		PreserveOnClose:    true,
	})
	pythonRunner := newPythonExecRunner(
		cfg.PythonExecDockerImage,
		cfg.PythonExecMemoryLimit,
		cfg.PythonExecCPULimit,
		cfg.PythonExecPidsLimit,
		pythonDockerNetwork,
	)
	originalRunPythonExec := runPythonExec
	runPythonExec = pythonRunner.Execute
	originalRunTerminalExec := runTerminalExec
	runTerminalExec = terminalManager.Execute
	originalRunTerminalLeaseRenew := runTerminalLeaseRenew
	runTerminalLeaseRenew = terminalManager.RenewLease
	originalRunTerminalResource := runTerminalResource
	runTerminalResource = terminalManager.ResolveResource
	originalActiveSessionCountFn := activeSessionCountFn
	activeSessionCountFn = terminalManager.ActiveSessionCount
	originalRecoverTerminalSessionsFn := recoverTerminalSessionsFn
	recoverTerminalSessionsFn = terminalManager.Recover
	defer func() {
		runPythonExec = originalRunPythonExec
		runTerminalExec = originalRunTerminalExec
		runTerminalLeaseRenew = originalRunTerminalLeaseRenew
		runTerminalResource = originalRunTerminalResource
		activeSessionCountFn = originalActiveSessionCountFn
		recoverTerminalSessionsFn = originalRecoverTerminalSessionsFn
		clearVolumeConfig()
		terminalManager.Close()
	}()

	pythonImage := strings.TrimSpace(cfg.PythonExecDockerImage)
	if pythonImage == "" {
		pythonImage = defaultPythonExecDockerImage
	}
	workerbase.Infof("pythonExec configured: image=%s", pythonImage)
	workerbase.Infof("terminalExec configured: image=%s", terminalManager.dockerImage)
	workerbase.Infof(
		"terminalExec configured: lease_min_sec=%d lease_max_sec=%d lease_default_sec=%d output_limit_bytes=%d session_max_inflight=%d max_active_sessions=%d",
		terminalManager.lease.MinSec,
		terminalManager.lease.MaxSec,
		terminalManager.lease.DefaultSec,
		terminalManager.outputLimitBytes,
		terminalManager.sessionMaxInflight,
		terminalManager.maxActiveSessions,
	)

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	var proxyErrCh chan error
	proxyWaited := false
	if cfg.ProxyEnabled {
		proxyHandler, err := newSandboxProxyHandler(cfg.WorkerID, cfg.WorkerSecret, terminalManager)
		if err != nil {
			return fmt.Errorf("initialize sandbox proxy: %w", err)
		}
		proxyErrCh = make(chan error, 1)
		proxyReadyCh := make(chan net.Addr, 1)
		go func() {
			err := runSandboxProxyServer(runCtx, cfg, proxyHandler, proxyReadyCh)
			proxyErrCh <- err
			cancelRun()
		}()
		select {
		case address := <-proxyReadyCh:
			workerbase.Infof("sandbox proxy listening: addr=%s advertise_addr=%s", address.String(), cfg.ProxyAdvertiseAddr)
		case err := <-proxyErrCh:
			proxyWaited = true
			return fmt.Errorf("sandbox proxy server: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() {
			cancelRun()
			if !proxyWaited {
				<-proxyErrCh
			}
		}()
	}

	err := workerbase.RunReconnectLoop(runCtx, cfg.BaseConfig, newSessionHooks(cfg))
	if err != nil && runCtx.Err() != nil && ctx.Err() == nil && proxyErrCh != nil {
		proxyErr := <-proxyErrCh
		proxyWaited = true
		return fmt.Errorf("sandbox proxy server: %w", proxyErr)
	}
	return err
}

func resolveDockerNetworks(cfg config.Config) (terminal string, python string) {
	if configured := strings.TrimSpace(cfg.DockerNetwork); configured != "" {
		return configured, configured
	}
	if cfg.ProxyEnabled {
		return terminalProxyDockerNetwork, ""
	}
	return "", ""
}
