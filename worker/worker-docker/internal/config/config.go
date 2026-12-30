package config

import (
	"strconv"
	"strings"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

const (
	defaultExecutorKind            = "docker"
	DefaultPythonExecDockerImage   = "ghcr.io/astral-sh/uv:python3.12-bookworm-slim"
	defaultPythonExecMemoryMiB     = 256
	DefaultPythonExecMemoryLimit   = "256m"
	DefaultPythonExecCPULimit      = "1.0"
	DefaultPythonExecPidsLimit     = 128
	DefaultTerminalExecDockerImage = "coolfan1024/onlyboxes-runtime:default"
	defaultTerminalExecMemoryMiB   = 256
	DefaultTerminalExecMemoryLimit = "256m"
	DefaultTerminalExecCPULimit    = "1.0"
	DefaultTerminalExecPidsLimit   = 128
	defaultTerminalLeaseTTL        = 60
	defaultTerminalSessionInflight = 1
	defaultProxyListenAddr         = ":8091"
	defaultMaxInflight             = 4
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
		PythonExecDockerImage:   src.StringValue("WORKER_PYTHON_EXEC_DOCKER_IMAGE", DefaultPythonExecDockerImage),
		PythonExecMemoryLimit:   dockerMemoryLimitMiB(src, "WORKER_PYTHON_EXEC_MEMORY_MIB", defaultPythonExecMemoryMiB),
		PythonExecCPULimit:      dockerCPULimit(src, "WORKER_PYTHON_EXEC_CPUS", DefaultPythonExecCPULimit),
		PythonExecPidsLimit:     src.PositiveInt("WORKER_PYTHON_EXEC_MAX_PROCESSES", DefaultPythonExecPidsLimit),
		TerminalExecDockerImage: src.StringValue("WORKER_TERMINAL_EXEC_DOCKER_IMAGE", DefaultTerminalExecDockerImage),
		TerminalExecMemoryLimit: dockerMemoryLimitMiB(src, "WORKER_TERMINAL_EXEC_MEMORY_MIB", defaultTerminalExecMemoryMiB),
		TerminalExecCPULimit:    dockerCPULimit(src, "WORKER_TERMINAL_EXEC_CPUS", DefaultTerminalExecCPULimit),
		TerminalExecPidsLimit:   src.PositiveInt("WORKER_TERMINAL_EXEC_MAX_PROCESSES", DefaultTerminalExecPidsLimit),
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
