package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestLoadDockerImagesAndNetwork(t *testing.T) {
	t.Setenv("WORKER_PYTHON_EXEC_DOCKER_IMAGE", "")
	t.Setenv("WORKER_TERMINAL_EXEC_DOCKER_IMAGE", "")
	t.Setenv("WORKER_DOCKER_NETWORK", "")
	cfg := Load()
	if cfg.PythonExecDockerImage != DefaultPythonExecDockerImage || cfg.TerminalExecDockerImage != DefaultTerminalExecDockerImage || cfg.DockerNetwork != "" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	t.Setenv("WORKER_PYTHON_EXEC_DOCKER_IMAGE", "python:3.12-alpine")
	t.Setenv("WORKER_TERMINAL_EXEC_DOCKER_IMAGE", "debian:bookworm-slim")
	t.Setenv("WORKER_DOCKER_NETWORK", "  onlyboxes-sandbox-custom  ")
	cfg = Load()
	if cfg.PythonExecDockerImage != "python:3.12-alpine" || cfg.TerminalExecDockerImage != "debian:bookworm-slim" || cfg.DockerNetwork != "onlyboxes-sandbox-custom" {
		t.Fatalf("unexpected custom docker config: %+v", cfg)
	}
}

func TestLoadTerminalMaxActiveSessions(t *testing.T) {
	tests := []struct {
		name, value string
		want        int
	}{
		{"default", "", 0},
		{"unlimited", "0", 0},
		{"finite", "12", 12},
		{"negative_falls_back", "-1", 0},
		{"invalid_falls_back", "many", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WORKER_TERMINAL_MAX_ACTIVE_SESSIONS", tc.value)
			if got := Load().TerminalMaxActiveSessions; got != tc.want {
				t.Fatalf("want %d, got %d", tc.want, got)
			}
		})
	}
}

func TestLoadProxyConfigAndDefaults(t *testing.T) {
	t.Setenv("WORKER_PROXY_ENABLED", "")
	t.Setenv("WORKER_PROXY_LISTEN_ADDR", "")
	t.Setenv("WORKER_PROXY_ADVERTISE_ADDR", "")
	cfg := Load()
	if cfg.ProxyEnabled || cfg.ProxyListenAddr != defaultProxyListenAddr || cfg.ProxyAdvertiseAddr != "" {
		t.Fatalf("unexpected proxy defaults: %+v", cfg)
	}

	t.Setenv("WORKER_PROXY_ENABLED", "true")
	t.Setenv("WORKER_PROXY_LISTEN_ADDR", "127.0.0.1:18091")
	t.Setenv("WORKER_PROXY_ADVERTISE_ADDR", "10.0.0.5:18091")
	cfg = Load()
	if !cfg.ProxyEnabled || cfg.ProxyListenAddr != "127.0.0.1:18091" || cfg.ProxyAdvertiseAddr != "10.0.0.5:18091" {
		t.Fatalf("unexpected proxy config: %+v", cfg)
	}
}

func TestLoadReadsDockerConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), configsource.DefaultFileName)
	content := `
python_exec_memory_mib = 512
terminal_exec_docker_image = "debian:bookworm-slim"
docker_network = "onlyboxes-sandbox-custom"
terminal_max_active_sessions = 9
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	t.Setenv(workerbase.WorkerConfigFileEnvKey, path)

	cfg := Load()
	if cfg.PythonExecMemoryLimit != "512m" || cfg.TerminalExecDockerImage != "debian:bookworm-slim" || cfg.DockerNetwork != "onlyboxes-sandbox-custom" || cfg.TerminalMaxActiveSessions != 9 {
		t.Fatalf("unexpected file config: %+v", cfg)
	}
}
