package config

import (
	"strconv"
	"strings"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	defaultExecutorKind             = "docker"
	defaultPythonExecImage          = "ghcr.io/astral-sh/uv:python3.12-bookworm-slim"
	defaultPythonExecMemoryMiB      = 256
	defaultPythonExecCPULimit       = "1.0"
	defaultPythonExecMaxProcesses   = 128
	defaultTerminalExecImage        = "coolfan1024/onlyboxes-runtime:default"
	defaultTerminalExecMemoryMiB    = 256
	defaultTerminalExecCPULimit     = "1.0"
	defaultTerminalExecMaxProcesses = 128
	defaultTerminalLeaseTTL         = 60
	defaultTerminalSessionInflight  = 1
	defaultProxyListenAddr          = ":8091"
	defaultMaxInflight              = 4
)

type Config struct {
	workerbase.BaseConfig
	workerbase.TerminalConfig
	PythonExecDockerImage   string
	PythonExecMemoryLimit   string
	PythonExecCPULimit      string
	PythonExecPidsLimit     int
	TerminalExecDockerImage string
	TerminalExecMemoryLimit string
	TerminalExecCPULimit    string
	TerminalExecPidsLimit   int
	DockerNetwork           string
	PersistentVolumeEnabled bool
	ProxyListenAddr         string
	ProxyAdvertiseAddr      string
}

func Load() Config {
	src := workerbase.LoadWorkerSource()
	return Config{
		BaseConfig: workerbase.LoadBase(src, defaultExecutorKind),
		TerminalConfig: workerbase.LoadTerminal(src, workerbase.TerminalDefaults{
			LeaseDefaultSec:             defaultTerminalLeaseTTL,
			SessionMaxInflight:          defaultTerminalSessionInflight,
			EchoMaxInflight:             defaultMaxInflight,
			PythonExecMaxInflight:       defaultMaxInflight,
			TerminalExecMaxInflight:     defaultMaxInflight,
			TerminalResourceMaxInflight: defaultMaxInflight,
		}),
		PythonExecDockerImage:   src.StringValue("WORKER_PYTHON_EXEC_DOCKER_IMAGE", defaultPythonExecImage),
		PythonExecMemoryLimit:   dockerMemoryLimitMiB(src, "WORKER_PYTHON_EXEC_MEMORY_MIB", defaultPythonExecMemoryMiB),
		PythonExecCPULimit:      dockerCPULimit(src, "WORKER_PYTHON_EXEC_CPUS", defaultPythonExecCPULimit),
		PythonExecPidsLimit:     src.PositiveInt("WORKER_PYTHON_EXEC_MAX_PROCESSES", defaultPythonExecMaxProcesses),
		TerminalExecDockerImage: src.StringValue("WORKER_TERMINAL_EXEC_DOCKER_IMAGE", defaultTerminalExecImage),
		TerminalExecMemoryLimit: dockerMemoryLimitMiB(src, "WORKER_TERMINAL_EXEC_MEMORY_MIB", defaultTerminalExecMemoryMiB),
		TerminalExecCPULimit:    dockerCPULimit(src, "WORKER_TERMINAL_EXEC_CPUS", defaultTerminalExecCPULimit),
		TerminalExecPidsLimit:   src.PositiveInt("WORKER_TERMINAL_EXEC_MAX_PROCESSES", defaultTerminalExecMaxProcesses),
		DockerNetwork:           strings.TrimSpace(src.Get("WORKER_DOCKER_NETWORK")),
		PersistentVolumeEnabled: src.BoolValue("WORKER_PERSISTENT_VOLUME_ENABLED", false),
		ProxyListenAddr:         src.TrimmedStringValue("WORKER_PROXY_LISTEN_ADDR", defaultProxyListenAddr),
		ProxyAdvertiseAddr:      strings.TrimSpace(src.Get("WORKER_PROXY_ADVERTISE_ADDR")),
	}
}

func dockerCPULimit(src configsource.Source, key, defaultValue string) string {
	value := strings.TrimSpace(src.Get(key))
	if value == "" {
		return defaultValue
	}
	if parsed, err := strconv.ParseFloat(value, 64); err != nil || parsed <= 0 {
		return defaultValue
	}
	return value
}

func dockerMemoryLimitMiB(src configsource.Source, key string, defaultValueMiB int) string {
	return strconv.Itoa(src.PositiveInt(key, defaultValueMiB)) + "m"
}
