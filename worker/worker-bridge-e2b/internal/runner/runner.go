package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/config"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

const (
	echoCapabilityName              = workerbase.CapEcho
	pythonExecCapabilityName        = workerbase.CapPythonExec
	pythonExecCapabilityDeclared    = workerbase.CapPythonExecDeclared
	terminalProxyCapabilityName     = "terminalproxy"
	terminalProxyCapabilityDeclared = "terminalProxy"
)

var waitReconnect = workerbase.WaitReconnectDelay
var applyJitter = workerbase.JitterDuration
var runPythonExec = func(context.Context, string) (pythonExecRunResult, error) {
	return pythonExecRunResult{}, errors.New("E2B python executor is unavailable")
}
var runTerminalExec = runTerminalExecUnavailable
var runTerminalLeaseRenew = runTerminalLeaseRenewUnavailable
var runTerminalResource = runTerminalResourceUnavailable
var runTerminalProxy = runTerminalProxyUnavailable
var activeSessionCountFn = func() int32 { return 0 }

func Run(ctx context.Context, cfg config.Config) error {
	if err := workerbase.ValidateWorkerIdentity(cfg.BaseConfig); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.E2BAPIKey) == "" {
		return errors.New("WORKER_E2B_API_KEY is required")
	}
	if strings.TrimSpace(cfg.E2BPythonTemplate) == "" {
		return errors.New("WORKER_E2B_PYTHON_TEMPLATE is required")
	}
	if strings.TrimSpace(cfg.E2BTerminalTemplate) == "" {
		return errors.New("WORKER_E2B_TERMINAL_TEMPLATE is required")
	}
	if err := workerbase.ValidateTerminalMaxActiveSessions(cfg.TerminalMaxActiveSessions); err != nil {
		return err
	}

	backend, err := e2b.NewClient(e2b.Config{
		APIKey:                cfg.E2BAPIKey,
		APIURL:                cfg.E2BAPIURL,
		Domain:                cfg.E2BDomain,
		SandboxURL:            cfg.E2BSandboxURL,
		RequestTimeout:        cfg.E2BRequestTimeout,
		RestrictPublicTraffic: cfg.ProxyEnabled,
	})
	if err != nil {
		return fmt.Errorf("configure E2B client: %w", err)
	}

	terminalManager := newTerminalSessionManager(terminalSessionManagerConfig{
		Backend:            backend,
		Template:           cfg.E2BTerminalTemplate,
		LeaseMinSec:        cfg.TerminalLeaseMinSec,
		LeaseMaxSec:        cfg.TerminalLeaseMaxSec,
		LeaseDefaultSec:    cfg.TerminalLeaseDefaultSec,
		OutputLimitBytes:   cfg.TerminalOutputLimitBytes,
		ExportMaxBytes:     cfg.TerminalExportMaxBytes,
		ExportMode:         cfg.TerminalExportMode,
		SessionMaxInflight: cfg.TerminalSessionMaxInflight,
		MaxActiveSessions:  cfg.TerminalMaxActiveSessions,
		PreserveOnClose:    true,
	})
	pythonRunner := newPythonExecRunner(backend, cfg.E2BPythonTemplate, cfg.E2BPythonTimeoutSec)
	originalRunPythonExec := runPythonExec
	runPythonExec = pythonRunner.Execute
	originalRunTerminalExec := runTerminalExec
	runTerminalExec = terminalManager.Execute
	originalRunTerminalLeaseRenew := runTerminalLeaseRenew
	runTerminalLeaseRenew = terminalManager.RenewLease
	originalRunTerminalResource := runTerminalResource
	runTerminalResource = terminalManager.ResolveResource
	originalRunTerminalProxy := runTerminalProxy
	runTerminalProxy = terminalManager.ResolveProxy
	originalActiveSessionCountFn := activeSessionCountFn
	activeSessionCountFn = terminalManager.ActiveSessionCount
	originalRecoverTerminalSessionsFn := recoverTerminalSessionsFn
	recoverTerminalSessionsFn = terminalManager.Recover
	defer func() {
		runPythonExec = originalRunPythonExec
		runTerminalExec = originalRunTerminalExec
		runTerminalLeaseRenew = originalRunTerminalLeaseRenew
		runTerminalResource = originalRunTerminalResource
		runTerminalProxy = originalRunTerminalProxy
		activeSessionCountFn = originalActiveSessionCountFn
		recoverTerminalSessionsFn = originalRecoverTerminalSessionsFn
		terminalManager.Close()
	}()

	workerbase.Infof("pythonExec configured: backend=e2b template=%s", cfg.E2BPythonTemplate)
	workerbase.Infof("terminalExec configured: backend=e2b template=%s", cfg.E2BTerminalTemplate)
	workerbase.Infof(
		"terminalExec configured: lease_min_sec=%d lease_max_sec=%d lease_default_sec=%d output_limit_bytes=%d export_mode=%s session_max_inflight=%d max_active_sessions=%d",
		terminalManager.lease.MinSec,
		terminalManager.lease.MaxSec,
		terminalManager.lease.DefaultSec,
		terminalManager.outputLimitBytes,
		terminalManager.exportMode,
		terminalManager.sessionMaxInflight,
		terminalManager.maxActiveSessions,
	)

	return workerbase.RunReconnectLoop(ctx, cfg.BaseConfig, newSessionHooks(cfg))
}
