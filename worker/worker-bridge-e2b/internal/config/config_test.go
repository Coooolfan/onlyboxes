package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), configsource.DefaultFileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	t.Setenv(workerbase.WorkerConfigFileEnvKey, path)
	return path
}

func TestLoadReadsE2BConfigFile(t *testing.T) {
	writeConfigFile(t, `
e2b_api_key = "test-api-key"
e2b_python_template = "python-template"
e2b_terminal_template = "terminal-template"
e2b_request_timeout_sec = 12
terminal_max_active_sessions = 7
terminal_export_mode = "sandbox"
`)

	cfg := Load()
	if cfg.E2BAPIKey != "test-api-key" || cfg.E2BPythonTemplate != "python-template" || cfg.E2BTerminalTemplate != "terminal-template" {
		t.Fatalf("unexpected E2B config: %+v", cfg)
	}
	if cfg.E2BRequestTimeout != 12*time.Second || cfg.TerminalExportMode != "sandbox" || cfg.TerminalMaxActiveSessions != 7 {
		t.Fatalf("unexpected E2B timings/export/capacity: %s/%q/%d", cfg.E2BRequestTimeout, cfg.TerminalExportMode, cfg.TerminalMaxActiveSessions)
	}
}

func TestCloudDefaultsAndTerminalExportMode(t *testing.T) {
	writeConfigFile(t, `terminal_export_mode = "invalid"`)

	cfg := Load()
	if cfg.TerminalExportMode != defaultTerminalExportMode ||
		cfg.TerminalSessionMaxInflight != defaultTerminalSessionInflight ||
		cfg.TerminalMaxActiveSessions != 0 ||
		cfg.TerminalLeaseMaxSec != workerbase.DefaultTerminalLeaseMaxSec ||
		cfg.TerminalLeaseDefaultSec != defaultTerminalLeaseTTL ||
		cfg.TerminalOutputLimitBytes != workerbase.DefaultTerminalOutputLimitBytes ||
		cfg.EchoMaxInflight != defaultEchoMaxInflight ||
		cfg.PythonExecMaxInflight != defaultPythonExecMaxInflight ||
		cfg.TerminalExecMaxInflight != defaultTerminalExecMaxInflight ||
		cfg.TerminalResourceMaxInflight != defaultResourceMaxInflight {
		t.Fatalf("unexpected cloud defaults: %+v", cfg)
	}

	t.Setenv("WORKER_TERMINAL_EXPORT_MODE", "WORKER")
	if got := Load().TerminalExportMode; got != "worker" {
		t.Fatalf("expected case-insensitive worker mode, got %q", got)
	}
}

func TestE2BStandardEnvironmentAliases(t *testing.T) {
	writeConfigFile(t, `
e2b_api_key = "from-file"
e2b_python_template = "python-from-file"
e2b_terminal_template = "terminal-from-file"
`)
	t.Setenv("E2B_API_KEY", "from-env")
	t.Setenv("E2B_PYTHON_EXEC_TEMPLATE", "python-from-env")
	t.Setenv("E2B_TERMINAL_EXEC_TEMPLATE", "terminal-from-env")
	t.Setenv("E2B_SANDBOX_TIMEOUT_SEC", "420")

	cfg := Load()
	if cfg.E2BAPIKey != "from-env" || cfg.E2BPythonTemplate != "python-from-env" || cfg.E2BTerminalTemplate != "terminal-from-env" || cfg.E2BPythonTimeoutSec != 420 {
		t.Fatalf("unexpected aliased config: %+v", cfg)
	}

	t.Setenv("WORKER_E2B_API_KEY", "from-worker")
	if got := Load().E2BAPIKey; got != "from-worker" {
		t.Fatalf("expected canonical worker variable, got %q", got)
	}
}
