package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
)

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), configsource.DefaultFileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	t.Setenv(configFileEnvKey, path)
	return path
}

func TestLoadReadsConfigFile(t *testing.T) {
	path := writeConfigFile(t, `
http_addr = ":9000"
grpc_addr = ":9051"
db_path = "./db/custom.db"
offline_ttl_sec = 30
enable_registration = true
hidden_tools = ["echo", "pythonExec"]
mcp_token_query_param = "access_token"
computer_use_session_id_prefix = "SYS:"
log_level = "debug"

[mcp_tool.python_exec]
description = "run python"

[mcp_tool.python_exec.param.code]
description = ""
`)

	cfg := Load()
	if cfg.ConfigFile != path {
		t.Fatalf("expected config file path %q, got %q", path, cfg.ConfigFile)
	}
	if cfg.HTTPAddr != ":9000" || cfg.GRPCAddr != ":9051" {
		t.Fatalf("unexpected addrs %q/%q", cfg.HTTPAddr, cfg.GRPCAddr)
	}
	if cfg.DBPath != "./db/custom.db" {
		t.Fatalf("unexpected db path %q", cfg.DBPath)
	}
	if cfg.OfflineTTL != 30*time.Second {
		t.Fatalf("unexpected offline ttl %s", cfg.OfflineTTL)
	}
	if !cfg.EnableRegistration {
		t.Fatalf("expected registration enabled")
	}
	if !cfg.HiddenTools["echo"] || !cfg.HiddenTools["pythonexec"] {
		t.Fatalf("unexpected hidden tools %v", cfg.HiddenTools)
	}
	if cfg.MCPTokenQueryParam != "access_token" {
		t.Fatalf("unexpected mcp token query param %q", cfg.MCPTokenQueryParam)
	}
	if cfg.ComputerUseSessionIDPrefix != "SYS:" {
		t.Fatalf("unexpected computer-use session prefix %q", cfg.ComputerUseSessionIDPrefix)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("unexpected log level %q", cfg.LogLevel)
	}

	override, ok := cfg.MCPToolOverrides["pythonExec"]
	if !ok {
		t.Fatalf("expected pythonExec override, got %v", cfg.MCPToolOverrides)
	}
	if override.Description == nil || *override.Description != "run python" {
		t.Fatalf("unexpected description override %v", override.Description)
	}
	code, ok := override.ParamDescriptions["code"]
	if !ok || code == nil || *code != "" {
		t.Fatalf("expected empty code param description override, got %v", override.ParamDescriptions)
	}
}

func TestEnvOverridesConfigFile(t *testing.T) {
	writeConfigFile(t, `
http_addr = ":9000"
log_level = "debug"
`)
	t.Setenv("CONSOLE_HTTP_ADDR", ":9100")
	t.Setenv("CONSOLE_LOG_LEVEL", "warn")

	cfg := Load()
	if cfg.HTTPAddr != ":9100" {
		t.Fatalf("expected env override, got %q", cfg.HTTPAddr)
	}
	if cfg.LogLevel != "warn" {
		t.Fatalf("expected env override, got %q", cfg.LogLevel)
	}
}

func TestEmptyEnvOverridesConfigFile(t *testing.T) {
	writeConfigFile(t, `
http_addr = ":9000"
dashboard_password = "from-file"
hidden_tools = ["echo"]
`)
	t.Setenv("CONSOLE_HTTP_ADDR", "")
	t.Setenv("CONSOLE_DASHBOARD_PASSWORD", "")
	t.Setenv("CONSOLE_HIDDEN_TOOLS", "")

	cfg := Load()
	if cfg.HTTPAddr != defaultHTTPAddr {
		t.Fatalf("expected empty env to select the default address, got %q", cfg.HTTPAddr)
	}
	if cfg.DashboardPassword != "" {
		t.Fatalf("expected empty env to clear dashboard password, got %q", cfg.DashboardPassword)
	}
	if cfg.HiddenTools != nil {
		t.Fatalf("expected empty env to clear hidden tools, got %v", cfg.HiddenTools)
	}
}

func TestLoadReadsPostgresConfigFile(t *testing.T) {
	writeConfigFile(t, `
db_driver = "postgres"
db_dsn = "postgres://user:pass@127.0.0.1:5432/onlyboxes?sslmode=disable"
db_max_open_conns = 32
db_max_idle_conns = 8
db_conn_max_lifetime_sec = 600
db_conn_max_idle_time_sec = 90
`)

	cfg := Load()
	if cfg.DBDriver != "postgres" {
		t.Fatalf("expected db_driver=postgres, got %q", cfg.DBDriver)
	}
	if cfg.DBDSN != "postgres://user:pass@127.0.0.1:5432/onlyboxes?sslmode=disable" {
		t.Fatalf("unexpected db_dsn: %q", cfg.DBDSN)
	}
	if cfg.DBMaxOpenConns != 32 || cfg.DBMaxIdleConns != 8 ||
		cfg.DBConnMaxLifetimeSec != 600 || cfg.DBConnMaxIdleTimeSec != 90 {
		t.Fatal("unexpected db pool settings")
	}
}

func TestLoadKeepsDefaultsWithoutConfigFile(t *testing.T) {
	t.Setenv(configFileEnvKey, filepath.Join(t.TempDir(), "empty.toml"))
	if err := os.WriteFile(os.Getenv(configFileEnvKey), []byte(""), 0o600); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	cfg := Load()
	if cfg.HTTPAddr != defaultHTTPAddr || cfg.GRPCAddr != defaultGRPCAddr {
		t.Fatalf("unexpected defaults %q/%q", cfg.HTTPAddr, cfg.GRPCAddr)
	}
	if cfg.MCPTokenQueryParam != defaultMCPTokenQueryParam {
		t.Fatalf("unexpected default mcp token query param %q", cfg.MCPTokenQueryParam)
	}
}
