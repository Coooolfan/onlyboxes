package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

func TestLoadDefaults(t *testing.T) {
	for _, key := range []string{
		"CONSOLE_HTTP_ADDR",
		"CONSOLE_GRPC_ADDR",
		"CONSOLE_OFFLINE_TTL_SEC",
		"CONSOLE_HEARTBEAT_INTERVAL_SEC",
		"CONSOLE_WORKER_CONNECTION_CONFLICT_POLICY",
		"CONSOLE_DB_DRIVER",
		"CONSOLE_DB_DSN",
		"CONSOLE_DB_MAX_OPEN_CONNS",
		"CONSOLE_DB_MAX_IDLE_CONNS",
		"CONSOLE_DB_CONN_MAX_LIFETIME_SEC",
		"CONSOLE_DB_CONN_MAX_IDLE_TIME_SEC",
		"CONSOLE_DB_PATH",
		"CONSOLE_DASHBOARD_USERNAME",
		"CONSOLE_DASHBOARD_PASSWORD",
		"CONSOLE_INITIAL_ADMIN_API_KEY",
		"CONSOLE_JIT_SIGNING_KEY",
		"CONSOLE_EXPORT_FILE_ENDPOINT",
		"CONSOLE_EXPORT_FILE_REGION",
		"CONSOLE_EXPORT_FILE_BUCKET_NAME",
		"CONSOLE_EXPORT_FILE_EXPORT_PREFIX",
		"CONSOLE_EXPORT_FILE_AK",
		"CONSOLE_EXPORT_FILE_SK",
		"CONSOLE_EXPORT_FILE_UPLOAD_PRESIGN_TTL_SEC",
		"CONSOLE_EXPORT_FILE_DOWNLOAD_PRESIGN_TTL_SEC",
		"CONSOLE_ENABLE_REGISTRATION",
		"CONSOLE_MCP_TOKEN_QUERY_PARAM",
		"CONSOLE_COMPUTER_USE_SESSION_ID_PREFIX",
		"CONSOLE_PROXY_ENABLED",
		"CONSOLE_PROXY_PUBLIC_BASE_DOMAIN",
		"CONSOLE_PROXY_PUBLIC_SCHEME",
		"CONSOLE_PROXY_INTERNAL_AUTH_TOKEN",
		"CONSOLE_PROXY_ALLOWED_WORKER_CIDRS",
		"CONSOLE_PROXY_ALLOWED_WORKER_PORTS",
		"CONSOLE_PROXY_ROUTE_TTL_SEC",
		"CONSOLE_PROXY_ROUTE_KEY_LENGTH",
		"CONSOLE_PROXY_ROUTE_MAX_PER_ACCOUNT",
		"CONSOLE_PROXY_ROUTE_MAX_PER_SESSION",
		"CONSOLE_LOG_LEVEL",
		"CONSOLE_LOG_FORMAT",
		"CONSOLE_LOG_ADD_SOURCE",
	} {
		t.Setenv(key, "")
	}

	cfg := Load()
	if cfg.HTTPAddr != defaultHTTPAddr {
		t.Fatalf("expected HTTPAddr=%q, got %q", defaultHTTPAddr, cfg.HTTPAddr)
	}
	if cfg.GRPCAddr != defaultGRPCAddr {
		t.Fatalf("expected GRPCAddr=%q, got %q", defaultGRPCAddr, cfg.GRPCAddr)
	}
	if cfg.OfflineTTL != time.Duration(defaultOfflineTTLSec)*time.Second {
		t.Fatalf("unexpected OfflineTTL: %s", cfg.OfflineTTL)
	}
	if cfg.HeartbeatIntervalSec != int32(defaultHeartbeatIntervalSec) {
		t.Fatalf("unexpected HeartbeatIntervalSec: %d", cfg.HeartbeatIntervalSec)
	}
	if cfg.WorkerConnectionPolicy != registry.WorkerConnectionConflictPolicyReplace {
		t.Fatalf("unexpected WorkerConnectionConflictPolicy: %q", cfg.WorkerConnectionPolicy)
	}
	if cfg.DBDriver != defaultDBDriver {
		t.Fatalf("expected DBDriver=%q, got %q", defaultDBDriver, cfg.DBDriver)
	}
	if cfg.DBPath != defaultDBPath {
		t.Fatalf("expected DBPath=%q, got %q", defaultDBPath, cfg.DBPath)
	}
	if cfg.DBDSN != "" {
		t.Fatalf("expected empty DBDSN by default, got %q", cfg.DBDSN)
	}
	if cfg.DBMaxOpenConns != 25 || cfg.DBMaxIdleConns != 5 ||
		cfg.DBConnMaxLifetimeSec != 300 || cfg.DBConnMaxIdleTimeSec != 60 {
		t.Fatal("unexpected default DB pool settings")
	}
	if cfg.DashboardUsername != "" || cfg.DashboardPassword != "" {
		t.Fatalf("expected empty dashboard credentials, got username=%q password=%q", cfg.DashboardUsername, cfg.DashboardPassword)
	}
	if cfg.InitialAdminAPIKey != "" {
		t.Fatalf("expected empty initial admin api key by default, got %q", cfg.InitialAdminAPIKey)
	}
	if cfg.JITSigningKey != "" {
		t.Fatalf("expected empty jit signing key by default, got %q", cfg.JITSigningKey)
	}
	if cfg.ExportFileEnabled() {
		t.Fatalf("expected exportFile disabled by default")
	}
	if cfg.ExportFileUploadTTL != time.Duration(defaultExportUploadTTLSec)*time.Second {
		t.Fatalf("expected default export upload ttl, got %s", cfg.ExportFileUploadTTL)
	}
	if cfg.ExportFileDownloadTTL != time.Duration(defaultExportDownloadTTLSec)*time.Second {
		t.Fatalf("expected default export download ttl, got %s", cfg.ExportFileDownloadTTL)
	}
	if cfg.EnableRegistration {
		t.Fatalf("expected registration disabled by default")
	}
	if cfg.MCPTokenQueryParam != defaultMCPTokenQueryParam {
		t.Fatalf("expected MCPTokenQueryParam=%q, got %q", defaultMCPTokenQueryParam, cfg.MCPTokenQueryParam)
	}
	if cfg.ProxyEnabled || cfg.ProxyPublicBaseDomain != "" || cfg.ProxyInternalAuthToken != "" || len(cfg.ProxyAllowedWorkerCIDRs) != 0 {
		t.Fatalf("expected proxy disabled by default, got %#v", cfg)
	}
	if cfg.ProxyPublicScheme != defaultProxyPublicScheme {
		t.Fatalf("expected default proxy public scheme %q, got %q", defaultProxyPublicScheme, cfg.ProxyPublicScheme)
	}
	if len(cfg.ProxyAllowedWorkerPorts) != 1 || cfg.ProxyAllowedWorkerPorts[0] != defaultProxyWorkerPort {
		t.Fatalf("unexpected default proxy worker ports: %#v", cfg.ProxyAllowedWorkerPorts)
	}
	if len(cfg.ProxyAllowedDirectDomains) != 1 || cfg.ProxyAllowedDirectDomains[0] != defaultProxyDirectDomain {
		t.Fatalf("unexpected default direct proxy domains: %#v", cfg.ProxyAllowedDirectDomains)
	}
	if cfg.ProxyRouteTTL != time.Duration(defaultProxyRouteTTLSec)*time.Second {
		t.Fatalf("unexpected proxy route TTL: %s", cfg.ProxyRouteTTL)
	}
	if cfg.ProxyRouteKeyLength != defaultProxyRouteKeyLength {
		t.Fatalf("unexpected default proxy route key length: %d", cfg.ProxyRouteKeyLength)
	}
	if cfg.ProxyRouteMaxPerAccount != defaultProxyRouteMaxPerAccount || cfg.ProxyRouteMaxPerSession != defaultProxyRouteMaxPerSession {
		t.Fatalf("unexpected proxy route limits: account=%d session=%d", cfg.ProxyRouteMaxPerAccount, cfg.ProxyRouteMaxPerSession)
	}
	if cfg.LogLevel != defaultLogLevel {
		t.Fatalf("expected LogLevel=%q, got %q", defaultLogLevel, cfg.LogLevel)
	}
	if cfg.LogFormat != defaultLogFormat {
		t.Fatalf("expected LogFormat=%q, got %q", defaultLogFormat, cfg.LogFormat)
	}
	if cfg.LogAddSource != defaultLogAddSource {
		t.Fatalf("expected LogAddSource=%t, got %t", defaultLogAddSource, cfg.LogAddSource)
	}
	if cfg.ComputerUseSessionIDPrefix != defaultComputerUseSessionIDPrefix {
		t.Fatalf("expected default computer-use session prefix %q, got %q", defaultComputerUseSessionIDPrefix, cfg.ComputerUseSessionIDPrefix)
	}
}

func TestLoadComputerUseSessionIDPrefix(t *testing.T) {
	t.Setenv("CONSOLE_COMPUTER_USE_SESSION_ID_PREFIX", " device: ")
	if got := Load().ComputerUseSessionIDPrefix; got != "device:" {
		t.Fatalf("expected trimmed custom computer-use session prefix, got %q", got)
	}
}

func TestLoadReadsDashboardCredentialsAndDurations(t *testing.T) {
	t.Setenv("CONSOLE_DASHBOARD_USERNAME", "admin")
	t.Setenv("CONSOLE_DASHBOARD_PASSWORD", "secret")
	t.Setenv("CONSOLE_INITIAL_ADMIN_API_KEY", "obxk_testkey123")
	t.Setenv("CONSOLE_JIT_SIGNING_KEY", "jit-signing-secret")
	t.Setenv("CONSOLE_OFFLINE_TTL_SEC", "30")
	t.Setenv("CONSOLE_HEARTBEAT_INTERVAL_SEC", "10")
	t.Setenv("CONSOLE_DB_PATH", "/var/lib/onlyboxes/console.db")
	t.Setenv("CONSOLE_EXPORT_FILE_ENDPOINT", "https://minio.example.com")
	t.Setenv("CONSOLE_EXPORT_FILE_REGION", "cn-test-1")
	t.Setenv("CONSOLE_EXPORT_FILE_BUCKET_NAME", "exports")
	t.Setenv("CONSOLE_EXPORT_FILE_EXPORT_PREFIX", "prefix")
	t.Setenv("CONSOLE_EXPORT_FILE_AK", "ak-test")
	t.Setenv("CONSOLE_EXPORT_FILE_SK", "sk-test")
	t.Setenv("CONSOLE_EXPORT_FILE_UPLOAD_PRESIGN_TTL_SEC", "120")
	t.Setenv("CONSOLE_EXPORT_FILE_DOWNLOAD_PRESIGN_TTL_SEC", "900")
	t.Setenv("CONSOLE_ENABLE_REGISTRATION", "true")
	t.Setenv("CONSOLE_MCP_TOKEN_QUERY_PARAM", "access_token")
	t.Setenv("CONSOLE_PROXY_ENABLED", "true")
	t.Setenv("CONSOLE_PROXY_PUBLIC_BASE_DOMAIN", "Public-Preview.Example.COM")
	t.Setenv("CONSOLE_PROXY_PUBLIC_SCHEME", "HTTP")
	t.Setenv("CONSOLE_PROXY_INTERNAL_AUTH_TOKEN", "internal-proxy-secret")
	t.Setenv("CONSOLE_PROXY_ALLOWED_WORKER_CIDRS", "10.0.0.0/8, 2001:db8::/32, invalid,10.0.0.0/8")
	t.Setenv("CONSOLE_PROXY_ALLOWED_WORKER_PORTS", "8091, 18091,invalid,8091")
	t.Setenv("CONSOLE_PROXY_ALLOWED_DIRECT_DOMAINS", "e2b.app, Sandbox.Example.COM.,invalid/path,e2b.app")
	t.Setenv("CONSOLE_PROXY_ROUTE_TTL_SEC", "3600")
	t.Setenv("CONSOLE_PROXY_ROUTE_KEY_LENGTH", "8")
	t.Setenv("CONSOLE_PROXY_ROUTE_MAX_PER_ACCOUNT", "24")
	t.Setenv("CONSOLE_PROXY_ROUTE_MAX_PER_SESSION", "3")
	t.Setenv("CONSOLE_LOG_LEVEL", "debug")
	t.Setenv("CONSOLE_LOG_FORMAT", "text")
	t.Setenv("CONSOLE_LOG_ADD_SOURCE", "true")

	cfg := Load()
	if cfg.DashboardUsername != "admin" {
		t.Fatalf("expected username admin, got %q", cfg.DashboardUsername)
	}
	if cfg.DashboardPassword != "secret" {
		t.Fatalf("expected password secret, got %q", cfg.DashboardPassword)
	}
	if cfg.InitialAdminAPIKey != "obxk_testkey123" {
		t.Fatalf("expected initial admin api key %q, got %q", "obxk_testkey123", cfg.InitialAdminAPIKey)
	}
	if cfg.JITSigningKey != "jit-signing-secret" {
		t.Fatalf("expected JIT signing key %q, got %q", "jit-signing-secret", cfg.JITSigningKey)
	}
	if cfg.OfflineTTL != 30*time.Second {
		t.Fatalf("expected OfflineTTL=30s, got %s", cfg.OfflineTTL)
	}
	if cfg.HeartbeatIntervalSec != 10 {
		t.Fatalf("expected HeartbeatIntervalSec=10, got %d", cfg.HeartbeatIntervalSec)
	}
	if cfg.DBPath != "/var/lib/onlyboxes/console.db" {
		t.Fatalf("expected DBPath override to be used, got %q", cfg.DBPath)
	}
	if cfg.ExportFileEndpoint != "https://minio.example.com" {
		t.Fatalf("expected export endpoint override, got %q", cfg.ExportFileEndpoint)
	}
	if cfg.ExportFileRegion != "cn-test-1" {
		t.Fatalf("expected export region override, got %q", cfg.ExportFileRegion)
	}
	if cfg.ExportFileBucketName != "exports" {
		t.Fatalf("expected export bucket override, got %q", cfg.ExportFileBucketName)
	}
	if cfg.ExportFilePrefix != "prefix" {
		t.Fatalf("expected export prefix override, got %q", cfg.ExportFilePrefix)
	}
	if cfg.ExportFileAK != "ak-test" || cfg.ExportFileSK != "sk-test" {
		t.Fatalf("expected export credentials override, got ak=%q sk=%q", cfg.ExportFileAK, cfg.ExportFileSK)
	}
	if cfg.ExportFileUploadTTL != 120*time.Second {
		t.Fatalf("expected export upload ttl override, got %s", cfg.ExportFileUploadTTL)
	}
	if cfg.ExportFileDownloadTTL != 900*time.Second {
		t.Fatalf("expected export download ttl override, got %s", cfg.ExportFileDownloadTTL)
	}
	if !cfg.ExportFileEnabled() {
		t.Fatalf("expected exportFile enabled when all env vars are present")
	}
	if !cfg.EnableRegistration {
		t.Fatalf("expected registration enabled")
	}
	if cfg.MCPTokenQueryParam != "access_token" {
		t.Fatalf("expected MCPTokenQueryParam access_token, got %q", cfg.MCPTokenQueryParam)
	}
	if !cfg.ProxyEnabled || cfg.ProxyPublicBaseDomain != "public-preview.example.com" || cfg.ProxyPublicScheme != "http" || cfg.ProxyInternalAuthToken != "internal-proxy-secret" {
		t.Fatalf("unexpected proxy config: %#v", cfg)
	}
	if len(cfg.ProxyAllowedWorkerCIDRs) != 2 || cfg.ProxyAllowedWorkerCIDRs[0].String() != "10.0.0.0/8" || cfg.ProxyAllowedWorkerCIDRs[1].String() != "2001:db8::/32" {
		t.Fatalf("unexpected proxy worker CIDRs: %#v", cfg.ProxyAllowedWorkerCIDRs)
	}
	if len(cfg.ProxyAllowedWorkerPorts) != 2 || cfg.ProxyAllowedWorkerPorts[0] != 8091 || cfg.ProxyAllowedWorkerPorts[1] != 18091 {
		t.Fatalf("unexpected proxy worker ports: %#v", cfg.ProxyAllowedWorkerPorts)
	}
	if len(cfg.ProxyAllowedDirectDomains) != 2 || cfg.ProxyAllowedDirectDomains[0] != "e2b.app" || cfg.ProxyAllowedDirectDomains[1] != "sandbox.example.com" {
		t.Fatalf("unexpected direct proxy domains: %#v", cfg.ProxyAllowedDirectDomains)
	}
	if cfg.ProxyRouteTTL != time.Hour {
		t.Fatalf("expected proxy route TTL 1h, got %s", cfg.ProxyRouteTTL)
	}
	if cfg.ProxyRouteKeyLength != 8 {
		t.Fatalf("expected proxy route key length 8, got %d", cfg.ProxyRouteKeyLength)
	}
	if cfg.ProxyRouteMaxPerAccount != 24 || cfg.ProxyRouteMaxPerSession != 3 {
		t.Fatalf("unexpected proxy route limit overrides: account=%d session=%d", cfg.ProxyRouteMaxPerAccount, cfg.ProxyRouteMaxPerSession)
	}
	if cfg.LogLevel != "debug" {
		t.Fatalf("expected LogLevel=debug, got %q", cfg.LogLevel)
	}
	if cfg.LogFormat != "text" {
		t.Fatalf("expected LogFormat=text, got %q", cfg.LogFormat)
	}
	if !cfg.LogAddSource {
		t.Fatalf("expected LogAddSource=true")
	}
}

func TestLoadFallsBackForInvalidNumericEnv(t *testing.T) {
	t.Setenv("CONSOLE_OFFLINE_TTL_SEC", "-1")
	t.Setenv("CONSOLE_HEARTBEAT_INTERVAL_SEC", "0")
	t.Setenv("CONSOLE_EXPORT_FILE_UPLOAD_PRESIGN_TTL_SEC", "0")
	t.Setenv("CONSOLE_EXPORT_FILE_DOWNLOAD_PRESIGN_TTL_SEC", "not-a-number")
	t.Setenv("CONSOLE_PROXY_ROUTE_TTL_SEC", "0")
	t.Setenv("CONSOLE_PROXY_ROUTE_KEY_LENGTH", "7")
	t.Setenv("CONSOLE_PROXY_ROUTE_MAX_PER_ACCOUNT", "-1")
	t.Setenv("CONSOLE_PROXY_ROUTE_MAX_PER_SESSION", "not-a-number")

	cfg := Load()
	if cfg.OfflineTTL != time.Duration(defaultOfflineTTLSec)*time.Second {
		t.Fatalf("expected default offline ttl, got %s", cfg.OfflineTTL)
	}
	if cfg.HeartbeatIntervalSec != int32(defaultHeartbeatIntervalSec) {
		t.Fatalf("expected default heartbeat interval, got %d", cfg.HeartbeatIntervalSec)
	}
	if cfg.ExportFileUploadTTL != time.Duration(defaultExportUploadTTLSec)*time.Second {
		t.Fatalf("expected default export upload ttl, got %s", cfg.ExportFileUploadTTL)
	}
	if cfg.ExportFileDownloadTTL != time.Duration(defaultExportDownloadTTLSec)*time.Second {
		t.Fatalf("expected default export download ttl, got %s", cfg.ExportFileDownloadTTL)
	}
	if cfg.ProxyRouteTTL != time.Duration(defaultProxyRouteTTLSec)*time.Second {
		t.Fatalf("expected default proxy route TTL, got %s", cfg.ProxyRouteTTL)
	}
	if cfg.ProxyRouteKeyLength != defaultProxyRouteKeyLength {
		t.Fatalf("expected default proxy route key length, got %d", cfg.ProxyRouteKeyLength)
	}
	if cfg.ProxyRouteMaxPerAccount != defaultProxyRouteMaxPerAccount || cfg.ProxyRouteMaxPerSession != defaultProxyRouteMaxPerSession {
		t.Fatalf("expected default proxy route limits, got account=%d session=%d", cfg.ProxyRouteMaxPerAccount, cfg.ProxyRouteMaxPerSession)
	}
}

func TestParseProxyWorkerPortsFailsClosedForExplicitInvalidList(t *testing.T) {
	for _, raw := range []string{"invalid,0,65536", `["8091"]`, "[]"} {
		if ports := parsePortList(raw); len(ports) != 0 {
			t.Fatalf("expected invalid explicit port list %q to yield no allowed ports, got %#v", raw, ports)
		}
	}
}

func TestLoadRegistrationFlagFallback(t *testing.T) {
	t.Setenv("CONSOLE_ENABLE_REGISTRATION", "not-a-bool")
	cfg := Load()
	if cfg.EnableRegistration {
		t.Fatalf("expected invalid bool value to fallback to false")
	}
}

func TestLoadWorkerConnectionConflictPolicy(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  registry.WorkerConnectionConflictPolicy
	}{
		{value: "REPLACE", want: registry.WorkerConnectionConflictPolicyReplace},
		{value: " reject ", want: registry.WorkerConnectionConflictPolicyReject},
		{value: "invalid", want: registry.WorkerConnectionConflictPolicyReplace},
	} {
		t.Run(tt.value, func(t *testing.T) {
			t.Setenv("CONSOLE_WORKER_CONNECTION_CONFLICT_POLICY", tt.value)
			if got := Load().WorkerConnectionPolicy; got != tt.want {
				t.Fatalf("expected policy %q, got %q", tt.want, got)
			}
		})
	}
}

func TestLoadLogConfigFallback(t *testing.T) {
	t.Setenv("CONSOLE_LOG_LEVEL", "verbose")
	t.Setenv("CONSOLE_LOG_FORMAT", "yaml")
	t.Setenv("CONSOLE_LOG_ADD_SOURCE", "not-a-bool")

	cfg := Load()
	if cfg.LogLevel != defaultLogLevel {
		t.Fatalf("expected LogLevel fallback=%q, got %q", defaultLogLevel, cfg.LogLevel)
	}
	if cfg.LogFormat != defaultLogFormat {
		t.Fatalf("expected LogFormat fallback=%q, got %q", defaultLogFormat, cfg.LogFormat)
	}
	if cfg.LogAddSource != defaultLogAddSource {
		t.Fatalf("expected LogAddSource fallback=%t, got %t", defaultLogAddSource, cfg.LogAddSource)
	}
}

func TestLoadNormalizesHiddenTools(t *testing.T) {
	t.Setenv("CONSOLE_HIDDEN_TOOLS", " pythonexec, readimage , TERMINALEXEC , exportfile ,, ")

	cfg := Load()

	expected := map[string]bool{
		"pythonexec":   true,
		"readimage":    true,
		"terminalexec": true,
		"exportfile":   true,
	}
	if len(cfg.HiddenTools) != len(expected) {
		t.Fatalf("expected %d hidden tools, got %d: %#v", len(expected), len(cfg.HiddenTools), cfg.HiddenTools)
	}
	for key := range expected {
		if !cfg.HiddenTools[key] {
			t.Fatalf("expected hidden tool key %q to be present in %#v", key, cfg.HiddenTools)
		}
	}
}

func TestLoadMCPToolOverrides(t *testing.T) {
	t.Run("no env returns nil", func(t *testing.T) {
		if got := Load().MCPToolOverrides; got != nil {
			t.Fatalf("expected nil MCPToolOverrides when no env set, got %#v", got)
		}
	})

	cases := []struct {
		name   string
		envKey string
		envVal string
		tool   string
		check  func(*testing.T, MCPToolOverride)
	}{
		{
			name:   "description override",
			envKey: "CONSOLE_MCP_TOOL_ECHO_DESCRIPTION",
			envVal: "custom echo",
			tool:   "echo",
			check: func(t *testing.T, o MCPToolOverride) {
				if o.Description == nil || *o.Description != "custom echo" || o.Title != nil {
					t.Fatalf("unexpected override: %#v", o)
				}
			},
		},
		{
			name:   "title override",
			envKey: "CONSOLE_MCP_TOOL_PYTHON_EXEC_TITLE",
			envVal: "Py Runner",
			tool:   "pythonExec",
			check: func(t *testing.T, o MCPToolOverride) {
				if o.Title == nil || *o.Title != "Py Runner" {
					t.Fatalf("expected Title=Py Runner, got %#v", o.Title)
				}
			},
		},
		{
			name:   "param description override",
			envKey: "CONSOLE_MCP_TOOL_TERMINAL_EXEC_PARAM_SESSION_ID_DESCRIPTION",
			envVal: "session token",
			tool:   "terminalExec",
			check: func(t *testing.T, o MCPToolOverride) {
				if got := o.ParamDescriptions["session_id"]; got == nil || *got != "session token" {
					t.Fatalf("expected session_id=session token, got %#v", o.ParamDescriptions)
				}
			},
		},
		{
			name:   "param hidden empty string",
			envKey: "CONSOLE_MCP_TOOL_TERMINAL_EXEC_PARAM_SESSION_ID_DESCRIPTION",
			envVal: "",
			tool:   "terminalExec",
			check: func(t *testing.T, o MCPToolOverride) {
				if got := o.ParamDescriptions["session_id"]; got == nil || *got != "" {
					t.Fatalf("expected non-nil empty string for hidden param, got %#v", o.ParamDescriptions)
				}
			},
		},
		{
			name:   "name override",
			envKey: "CONSOLE_MCP_TOOL_PYTHON_EXEC_NAME",
			envVal: "py",
			tool:   "pythonExec",
			check: func(t *testing.T, o MCPToolOverride) {
				if o.Name == nil || *o.Name != "py" || o.Title != nil || o.Description != nil {
					t.Fatalf("expected only Name=py, got %#v", o)
				}
			},
		},
		{
			name:   "name empty string preserved",
			envKey: "CONSOLE_MCP_TOOL_ECHO_NAME",
			envVal: "",
			tool:   "echo",
			check: func(t *testing.T, o MCPToolOverride) {
				if o.Name == nil || *o.Name != "" {
					t.Fatalf("expected non-nil empty Name pointer, got %#v", o.Name)
				}
			},
		},
		{
			name:   "description empty string preserved",
			envKey: "CONSOLE_MCP_TOOL_ECHO_DESCRIPTION",
			envVal: "",
			tool:   "echo",
			check: func(t *testing.T, o MCPToolOverride) {
				if o.Description == nil || *o.Description != "" {
					t.Fatalf("expected non-nil empty Description pointer, got %#v", o.Description)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.envKey, tc.envVal)
			o, ok := Load().MCPToolOverrides[tc.tool]
			if !ok {
				t.Fatalf("expected override for tool %q", tc.tool)
			}
			tc.check(t, o)
		})
	}
}

func TestExportFileEnabledRequiresAllFields(t *testing.T) {
	t.Setenv("CONSOLE_EXPORT_FILE_ENDPOINT", "https://minio.example.com")
	t.Setenv("CONSOLE_EXPORT_FILE_REGION", "cn-test-1")
	t.Setenv("CONSOLE_EXPORT_FILE_BUCKET_NAME", "exports")
	t.Setenv("CONSOLE_EXPORT_FILE_EXPORT_PREFIX", "prefix")
	t.Setenv("CONSOLE_EXPORT_FILE_AK", "ak-test")
	t.Setenv("CONSOLE_EXPORT_FILE_SK", "")

	cfg := Load()
	if cfg.ExportFileEnabled() {
		t.Fatalf("expected exportFile disabled when secret key is missing")
	}
}

func TestLoadTOMLProxyAllowedWorkerPortsIntegerArray(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(configPath, []byte("proxy_allowed_worker_ports = [8091, 18091]\n"), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	t.Setenv("CONSOLE_CONFIG_FILE", configPath)

	cfg := Load()
	if len(cfg.ProxyAllowedWorkerPorts) != 2 || cfg.ProxyAllowedWorkerPorts[0] != 8091 || cfg.ProxyAllowedWorkerPorts[1] != 18091 {
		t.Fatalf("expected ports [8091 18091] from TOML integer array, got %#v", cfg.ProxyAllowedWorkerPorts)
	}
}

func TestLoadPostgresDatabaseConfig(t *testing.T) {
	t.Setenv("CONSOLE_DB_DRIVER", " POSTGRES ")
	t.Setenv("CONSOLE_DB_DSN", " postgres://user:pass@localhost:5432/onlyboxes?sslmode=disable ")
	t.Setenv("CONSOLE_DB_MAX_OPEN_CONNS", "40")
	t.Setenv("CONSOLE_DB_MAX_IDLE_CONNS", "10")
	t.Setenv("CONSOLE_DB_CONN_MAX_LIFETIME_SEC", "600")
	t.Setenv("CONSOLE_DB_CONN_MAX_IDLE_TIME_SEC", "120")

	cfg := Load()
	if cfg.DBDriver != "postgres" {
		t.Fatalf("expected DBDriver=postgres, got %q", cfg.DBDriver)
	}
	if cfg.DBDSN != "postgres://user:pass@localhost:5432/onlyboxes?sslmode=disable" {
		t.Fatalf("unexpected DBDSN: %q", cfg.DBDSN)
	}
	if cfg.DBMaxOpenConns != 40 || cfg.DBMaxIdleConns != 10 ||
		cfg.DBConnMaxLifetimeSec != 600 || cfg.DBConnMaxIdleTimeSec != 120 {
		t.Fatalf("unexpected DB pool config: max_open=%d max_idle=%d lifetime=%d idle=%d",
			cfg.DBMaxOpenConns, cfg.DBMaxIdleConns, cfg.DBConnMaxLifetimeSec, cfg.DBConnMaxIdleTimeSec)
	}
}
