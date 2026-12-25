package workerbase

import (
	"errors"
	"strings"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
)

const (
	WorkerEnvPrefix                 = "WORKER_"
	WorkerConfigFileEnvKey          = "WORKER_CONFIG_FILE"
	DefaultConsoleTarget            = "127.0.0.1:50051"
	DefaultHeartbeatIntervalSec     = 5
	DefaultHeartbeatJitterPct       = 20
	DefaultTerminalLeaseMinSec      = 60
	DefaultTerminalLeaseMaxSec      = 1800
	DefaultTerminalOutputLimitBytes = 1024 * 1024
	DefaultLogLevel                 = "info"
	DefaultLogFormat                = "json"
	MaxProtocolInt32                = int64(1<<31 - 1)
)

// BaseConfig holds configuration fields common to every Go worker.
type BaseConfig struct {
	ConfigFile        string
	ConsoleGRPCTarget string
	ConsoleTLS        bool
	WorkerID          string
	WorkerSecret      string
	HeartbeatInterval time.Duration
	HeartbeatJitter   int
	CallTimeout       time.Duration
	NodeName          string
	ExecutorKind      string
	Labels            map[string]string
	LogLevel          string
	LogFormat         string
	LogAddSource      bool
}

// TerminalConfig holds configuration fields common to sandbox workers that
// expose echo, pythonExec, terminalExec, terminalLeaseRenew, and terminalResource.
type TerminalConfig struct {
	TerminalLeaseMinSec         int
	TerminalLeaseMaxSec         int
	TerminalLeaseDefaultSec     int
	TerminalOutputLimitBytes    int
	TerminalExportMaxBytes      int
	TerminalSessionMaxInflight  int
	TerminalMaxActiveSessions   int
	EchoMaxInflight             int
	PythonExecMaxInflight       int
	TerminalExecMaxInflight     int
	TerminalResourceMaxInflight int
	ProxyEnabled                bool
}

type TerminalDefaults struct {
	LeaseDefaultSec             int
	SessionMaxInflight          int
	EchoMaxInflight             int
	PythonExecMaxInflight       int
	TerminalExecMaxInflight     int
	TerminalResourceMaxInflight int
}

func LoadWorkerSource() configsource.Source {
	return configsource.Load(WorkerEnvPrefix, WorkerConfigFileEnvKey)
}

func LoadBase(src configsource.Source, executorKind string) BaseConfig {
	heartbeatSec := src.PositiveInt("WORKER_HEARTBEAT_INTERVAL_SEC", DefaultHeartbeatIntervalSec)
	heartbeatJitter := src.Percent("WORKER_HEARTBEAT_JITTER_PCT", DefaultHeartbeatJitterPct)
	callTimeoutSec := src.PositiveInt("WORKER_CALL_TIMEOUT_SEC", configsource.DefaultCallTimeoutSec(heartbeatSec, DefaultHeartbeatIntervalSec))
	return BaseConfig{
		ConfigFile:        src.Path(),
		ConsoleGRPCTarget: src.TrimmedStringValue("WORKER_CONSOLE_GRPC_TARGET", DefaultConsoleTarget),
		ConsoleTLS:        !src.BoolValue("WORKER_CONSOLE_INSECURE", false),
		WorkerID:          strings.TrimSpace(src.Get("WORKER_ID")),
		WorkerSecret:      strings.TrimSpace(src.Get("WORKER_SECRET")),
		HeartbeatInterval: time.Duration(heartbeatSec) * time.Second,
		HeartbeatJitter:   heartbeatJitter,
		CallTimeout:       time.Duration(callTimeoutSec) * time.Second,
		NodeName:          strings.TrimSpace(src.Get("WORKER_NODE_NAME")),
		ExecutorKind:      executorKind,
		Labels:            configsource.ParseLabels(src.Get("WORKER_LABELS")),
		LogLevel:          src.LogLevel("WORKER_LOG_LEVEL", DefaultLogLevel),
		LogFormat:         src.LogFormat("WORKER_LOG_FORMAT", DefaultLogFormat),
		LogAddSource:      src.BoolValue("WORKER_LOG_ADD_SOURCE", false),
	}
}

func LoadTerminal(src configsource.Source, d TerminalDefaults) TerminalConfig {
	leaseMin := src.PositiveInt("WORKER_TERMINAL_LEASE_MIN_SEC", DefaultTerminalLeaseMinSec)
	leaseMax := src.PositiveInt("WORKER_TERMINAL_LEASE_MAX_SEC", DefaultTerminalLeaseMaxSec)
	if leaseMax < leaseMin {
		leaseMax = leaseMin
	}
	leaseDefault := configsource.ClampInt(
		src.PositiveInt("WORKER_TERMINAL_LEASE_DEFAULT_SEC", d.LeaseDefaultSec),
		leaseMin,
		leaseMax,
	)
	return TerminalConfig{
		TerminalLeaseMinSec:         leaseMin,
		TerminalLeaseMaxSec:         leaseMax,
		TerminalLeaseDefaultSec:     leaseDefault,
		TerminalOutputLimitBytes:    src.PositiveInt("WORKER_TERMINAL_OUTPUT_LIMIT_BYTES", DefaultTerminalOutputLimitBytes),
		TerminalExportMaxBytes:      src.NonNegativeInt("WORKER_TERMINAL_EXPORT_MAX_BYTES", 0),
		TerminalSessionMaxInflight:  src.PositiveInt("WORKER_TERMINAL_SESSION_MAX_INFLIGHT", d.SessionMaxInflight),
		TerminalMaxActiveSessions:   src.NonNegativeInt("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS", 0),
		EchoMaxInflight:             src.BoundedInt("WORKER_ECHO_MAX_INFLIGHT", d.EchoMaxInflight, 1, int(MaxProtocolInt32)),
		PythonExecMaxInflight:       src.BoundedInt("WORKER_PYTHON_EXEC_MAX_INFLIGHT", d.PythonExecMaxInflight, 1, int(MaxProtocolInt32)),
		TerminalExecMaxInflight:     src.BoundedInt("WORKER_TERMINAL_EXEC_MAX_INFLIGHT", d.TerminalExecMaxInflight, 1, int(MaxProtocolInt32)),
		TerminalResourceMaxInflight: src.BoundedInt("WORKER_TERMINAL_RESOURCE_MAX_INFLIGHT", d.TerminalResourceMaxInflight, 1, int(MaxProtocolInt32)),
		ProxyEnabled:                src.BoolValue("WORKER_PROXY_ENABLED", false),
	}
}

func ValidateWorkerIdentity(cfg BaseConfig) error {
	if strings.TrimSpace(cfg.WorkerID) == "" {
		return errors.New("WORKER_ID is required")
	}
	if strings.TrimSpace(cfg.WorkerSecret) == "" {
		return errors.New("WORKER_SECRET is required")
	}
	return nil
}

func ValidateTerminalMaxActiveSessions(maxActiveSessions int) error {
	if maxActiveSessions < 0 || int64(maxActiveSessions) > MaxProtocolInt32 {
		return errors.New("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS must be between 0 and 2147483647")
	}
	return nil
}
