package config

import (
	"encoding/json"
	"log"
	"net/netip"
	"strconv"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

type WorkerConnectionConflictPolicy = registry.WorkerConnectionConflictPolicy

const (
	WorkerConnectionConflictPolicyReplace = registry.WorkerConnectionConflictPolicyReplace
	WorkerConnectionConflictPolicyReject  = registry.WorkerConnectionConflictPolicyReject

	defaultHTTPAddr                   = ":8089"
	defaultGRPCAddr                   = ":50051"
	defaultOfflineTTLSec              = 15
	defaultReplayWindowSec            = 60
	defaultHeartbeatIntervalSec       = 5
	defaultDBDriver                   = "sqlite"
	defaultDBPath                     = "./db/onlyboxes-console.db"
	defaultDBBusyTimeoutMS            = 5000
	defaultDBMaxOpenConns             = 25
	defaultDBMaxIdleConns             = 5
	defaultDBConnMaxLifetimeSec       = 300
	defaultDBConnMaxIdleTimeSec       = 60
	defaultTaskRetentionDays          = 30
	defaultExportUploadTTLSec         = 15 * 60
	defaultExportDownloadTTLSec       = 60 * 60
	defaultMCPTokenQueryParam         = "token"
	defaultComputerUseSessionIDPrefix = "CU:"
	defaultProxyRouteTTLSec           = 24 * 60 * 60
	defaultProxyRouteKeyLength        = 26
	minProxyRouteKeyLength            = 8
	maxProxyRouteKeyLength            = 26
	defaultProxyRouteMaxPerAccount    = 16
	defaultProxyRouteMaxPerSession    = 2
	defaultProxyWorkerPort            = 8091
	defaultProxyPublicScheme          = "https"
	defaultProxyDirectDomain          = "e2b.app"
	defaultLogLevel                   = "info"
	defaultLogFormat                  = "json"
	defaultLogAddSource               = false
)

type Config struct {
	volume                     *registryv1.PersistentVolumeConfig
	ConfigFile                 string
	HTTPAddr                   string
	GRPCAddr                   string
	OfflineTTL                 time.Duration
	ReplayWindow               time.Duration
	HeartbeatIntervalSec       int32
	WorkerConnectionPolicy     WorkerConnectionConflictPolicy
	DashboardUsername          string
	DashboardPassword          string
	InitialAdminAPIKey         string
	JITSigningKey              string
	DashboardJITSigningKey     string
	DBDriver                   string
	DBPath                     string
	DBDSN                      string
	DBBusyTimeoutMS            int
	DBMaxOpenConns             int
	DBMaxIdleConns             int
	DBConnMaxLifetimeSec       int
	DBConnMaxIdleTimeSec       int
	HashKey                    string
	TaskRetentionDays          int
	ExportFileEndpoint         string
	ExportFileRegion           string
	ExportFileBucketName       string
	ExportFilePrefix           string
	ExportFileAK               string
	ExportFileSK               string
	ExportFileUploadTTL        time.Duration
	ExportFileDownloadTTL      time.Duration
	ExportReturnSchema         string
	EnableRegistration         bool
	HiddenTools                map[string]bool
	MCPTokenQueryParam         string
	ComputerUseSessionIDPrefix string
	MCPToolOverrides           map[string]MCPToolOverride
	ProxyEnabled               bool
	ProxyPublicBaseDomain      string
	ProxyPublicScheme          string
	ProxyInternalAuthToken     string
	ProxyAllowedWorkerCIDRs    []netip.Prefix
	ProxyAllowedWorkerPorts    []uint16
	ProxyAllowedDirectDomains  []string
	ProxyRouteTTL              time.Duration
	ProxyRouteKeyLength        int
	ProxyRouteMaxPerAccount    int
	ProxyRouteMaxPerSession    int
	LogLevel                   string
	LogFormat                  string
	LogAddSource               bool
}

// MCPToolOverride holds optional env-driven overrides for a single MCP tool's
// Name, Title, Description, and per-parameter descriptions.
//
// Pointer semantics:
//   - nil       → env not set, use built-in default.
//   - non-nil   → env set. For Name/Title/Description: empty string is treated
//     as invalid (fallback + warn at the handler layer). Name is
//     additionally validated against an MCP-compatible regex; an
//     override that collides with another tool's built-in default
//     name (or another tool's exposed name) also falls back. For
//     ParamDescriptions: empty string means "hide this parameter
//     from tools/list inputSchema".
type MCPToolOverride struct {
	Name              *string
	Title             *string
	Description       *string
	ParamDescriptions map[string]*string
}

func Load() Config {
	src := newSource()

	offlineTTLSec := src.positiveInt("CONSOLE_OFFLINE_TTL_SEC", defaultOfflineTTLSec)
	replayWindowSec := src.positiveInt("CONSOLE_REPLAY_WINDOW_SEC", defaultReplayWindowSec)
	heartbeatIntervalSec := src.positiveInt("CONSOLE_HEARTBEAT_INTERVAL_SEC", defaultHeartbeatIntervalSec)
	dbBusyTimeoutMS := src.positiveInt("CONSOLE_DB_BUSY_TIMEOUT_MS", defaultDBBusyTimeoutMS)
	dbMaxOpenConns := src.positiveInt("CONSOLE_DB_MAX_OPEN_CONNS", defaultDBMaxOpenConns)
	dbMaxIdleConns := src.positiveInt("CONSOLE_DB_MAX_IDLE_CONNS", defaultDBMaxIdleConns)
	dbConnMaxLifetimeSec := src.positiveInt("CONSOLE_DB_CONN_MAX_LIFETIME_SEC", defaultDBConnMaxLifetimeSec)
	dbConnMaxIdleTimeSec := src.positiveInt("CONSOLE_DB_CONN_MAX_IDLE_TIME_SEC", defaultDBConnMaxIdleTimeSec)
	taskRetentionDays := src.positiveInt("CONSOLE_TASK_RETENTION_DAYS", defaultTaskRetentionDays)
	exportUploadTTLSec := src.positiveInt("CONSOLE_EXPORT_FILE_UPLOAD_PRESIGN_TTL_SEC", defaultExportUploadTTLSec)
	exportDownloadTTLSec := src.positiveInt("CONSOLE_EXPORT_FILE_DOWNLOAD_PRESIGN_TTL_SEC", defaultExportDownloadTTLSec)
	proxyRouteTTLSec := src.positiveInt("CONSOLE_PROXY_ROUTE_TTL_SEC", defaultProxyRouteTTLSec)
	proxyRouteKeyLength := src.boundedInt("CONSOLE_PROXY_ROUTE_KEY_LENGTH", defaultProxyRouteKeyLength, minProxyRouteKeyLength, maxProxyRouteKeyLength)
	proxyRouteMaxPerAccount := src.positiveInt("CONSOLE_PROXY_ROUTE_MAX_PER_ACCOUNT", defaultProxyRouteMaxPerAccount)
	proxyRouteMaxPerSession := src.positiveInt("CONSOLE_PROXY_ROUTE_MAX_PER_SESSION", defaultProxyRouteMaxPerSession)

	return Config{
		volume:                     loadVolumeConfig(src),
		ConfigFile:                 src.Path(),
		HTTPAddr:                   src.stringValue("CONSOLE_HTTP_ADDR", defaultHTTPAddr),
		GRPCAddr:                   src.stringValue("CONSOLE_GRPC_ADDR", defaultGRPCAddr),
		OfflineTTL:                 time.Duration(offlineTTLSec) * time.Second,
		ReplayWindow:               time.Duration(replayWindowSec) * time.Second,
		HeartbeatIntervalSec:       int32(heartbeatIntervalSec),
		WorkerConnectionPolicy:     src.workerConnectionConflictPolicy("CONSOLE_WORKER_CONNECTION_CONFLICT_POLICY"),
		DashboardUsername:          src.get("CONSOLE_DASHBOARD_USERNAME"),
		DashboardPassword:          src.get("CONSOLE_DASHBOARD_PASSWORD"),
		InitialAdminAPIKey:         src.get("CONSOLE_INITIAL_ADMIN_API_KEY"),
		JITSigningKey:              src.get("CONSOLE_JIT_SIGNING_KEY"),
		DashboardJITSigningKey:     src.get("CONSOLE_DASHBOARD_JIT_SIGNING_KEY"),
		DBDriver:                   strings.ToLower(src.trimmedStringValue("CONSOLE_DB_DRIVER", defaultDBDriver)),
		DBPath:                     src.stringValue("CONSOLE_DB_PATH", defaultDBPath),
		DBDSN:                      strings.TrimSpace(src.get("CONSOLE_DB_DSN")),
		DBBusyTimeoutMS:            dbBusyTimeoutMS,
		DBMaxOpenConns:             dbMaxOpenConns,
		DBMaxIdleConns:             dbMaxIdleConns,
		DBConnMaxLifetimeSec:       dbConnMaxLifetimeSec,
		DBConnMaxIdleTimeSec:       dbConnMaxIdleTimeSec,
		HashKey:                    src.get("CONSOLE_HASH_KEY"),
		TaskRetentionDays:          taskRetentionDays,
		ExportFileEndpoint:         strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_ENDPOINT")),
		ExportFileRegion:           strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_REGION")),
		ExportFileBucketName:       strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_BUCKET_NAME")),
		ExportFilePrefix:           strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_EXPORT_PREFIX")),
		ExportFileAK:               strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_AK")),
		ExportFileSK:               strings.TrimSpace(src.get("CONSOLE_EXPORT_FILE_SK")),
		ExportFileUploadTTL:        time.Duration(exportUploadTTLSec) * time.Second,
		ExportFileDownloadTTL:      time.Duration(exportDownloadTTLSec) * time.Second,
		ExportReturnSchema:         src.exportReturnSchema("CONSOLE_EXPORT_RETURN_SCHEMA"),
		EnableRegistration:         src.boolValue("CONSOLE_ENABLE_REGISTRATION", false),
		HiddenTools:                src.stringSet("CONSOLE_HIDDEN_TOOLS"),
		MCPTokenQueryParam:         src.trimmedStringValue("CONSOLE_MCP_TOKEN_QUERY_PARAM", defaultMCPTokenQueryParam),
		ComputerUseSessionIDPrefix: src.computerUseSessionIDPrefix(),
		MCPToolOverrides:           src.mcpToolOverrides(),
		ProxyEnabled:               src.boolValue("CONSOLE_PROXY_ENABLED", false),
		ProxyPublicBaseDomain:      strings.TrimSpace(strings.ToLower(src.get("CONSOLE_PROXY_PUBLIC_BASE_DOMAIN"))),
		ProxyPublicScheme:          strings.ToLower(src.trimmedStringValue("CONSOLE_PROXY_PUBLIC_SCHEME", defaultProxyPublicScheme)),
		ProxyInternalAuthToken:     strings.TrimSpace(src.get("CONSOLE_PROXY_INTERNAL_AUTH_TOKEN")),
		ProxyAllowedWorkerCIDRs:    parseCIDRList(src.get("CONSOLE_PROXY_ALLOWED_WORKER_CIDRS")),
		ProxyAllowedWorkerPorts:    parsePortList(src.get("CONSOLE_PROXY_ALLOWED_WORKER_PORTS")),
		ProxyAllowedDirectDomains:  parseDomainList(src.trimmedStringValue("CONSOLE_PROXY_ALLOWED_DIRECT_DOMAINS", defaultProxyDirectDomain)),
		ProxyRouteTTL:              time.Duration(proxyRouteTTLSec) * time.Second,
		ProxyRouteKeyLength:        proxyRouteKeyLength,
		ProxyRouteMaxPerAccount:    proxyRouteMaxPerAccount,
		ProxyRouteMaxPerSession:    proxyRouteMaxPerSession,
		LogLevel:                   src.logLevel("CONSOLE_LOG_LEVEL", defaultLogLevel),
		LogFormat:                  src.logFormat("CONSOLE_LOG_FORMAT", defaultLogFormat),
		LogAddSource:               src.boolValue("CONSOLE_LOG_ADD_SOURCE", defaultLogAddSource),
	}
}

func (c Config) ExportFileEnabled() bool {
	return c.ExportFileEndpoint != "" &&
		c.ExportFileRegion != "" &&
		c.ExportFileBucketName != "" &&
		c.ExportFilePrefix != "" &&
		c.ExportFileAK != "" &&
		c.ExportFileSK != ""
}

func (s source) stringValue(key string, defaultValue string) string {
	value := s.get(key)
	if value == "" {
		return defaultValue
	}
	return value
}

func (s source) trimmedStringValue(key string, defaultValue string) string {
	value := strings.TrimSpace(s.get(key))
	if value == "" {
		return defaultValue
	}
	return value
}

func (s source) computerUseSessionIDPrefix() string {
	const key = "CONSOLE_COMPUTER_USE_SESSION_ID_PREFIX"
	value, configured := s.lookup(key)
	value = strings.TrimSpace(value)
	if value != "" {
		return value
	}
	if configured {
		log.Printf("warning: %s is blank; using default %q", key, defaultComputerUseSessionIDPrefix)
	}
	return defaultComputerUseSessionIDPrefix
}

func (s source) positiveInt(key string, defaultValue int) int {
	value := strings.TrimSpace(s.get(key))
	if value == "" {
		return defaultValue
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return defaultValue
	}
	return parsed
}

func (s source) boundedInt(key string, defaultValue int, minValue int, maxValue int) int {
	value := strings.TrimSpace(s.get(key))
	if value == "" {
		return defaultValue
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minValue || parsed > maxValue {
		return defaultValue
	}
	return parsed
}

func (s source) boolValue(key string, defaultValue bool) bool {
	switch strings.TrimSpace(strings.ToLower(s.get(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return defaultValue
	}
}

// stringSet accepts either the comma separated form used by environment
// variables or the JSON array produced by a TOML array.
func (s source) stringSet(key string) map[string]bool {
	raw := strings.TrimSpace(s.get(key))
	if raw == "" {
		return nil
	}

	items := []string{}
	if strings.HasPrefix(raw, "[") {
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return nil
		}
	} else {
		items = strings.Split(raw, ",")
	}

	result := make(map[string]bool)
	for _, item := range items {
		item = normalizeToolKey(item)
		if item != "" {
			result[item] = true
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func parseCIDRList(raw string) []netip.Prefix {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}

	items := []string{}
	if strings.HasPrefix(value, "[") {
		if err := json.Unmarshal([]byte(value), &items); err != nil {
			return nil
		}
	} else {
		items = strings.Split(value, ",")
	}

	prefixes := make([]netip.Prefix, 0, len(items))
	seen := make(map[netip.Prefix]struct{}, len(items))
	for _, item := range items {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil {
			continue
		}
		prefix = prefix.Masked()
		if _, exists := seen[prefix]; exists {
			continue
		}
		seen[prefix] = struct{}{}
		prefixes = append(prefixes, prefix)
	}
	return prefixes
}

func parsePortList(raw string) []uint16 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return []uint16{defaultProxyWorkerPort}
	}

	items := []int{}
	if strings.HasPrefix(value, "[") {
		if err := json.Unmarshal([]byte(value), &items); err != nil {
			return nil
		}
	} else {
		parts := strings.Split(value, ",")
		items = make([]int, 0, len(parts))
		for _, part := range parts {
			port, err := strconv.Atoi(strings.TrimSpace(part))
			if err == nil {
				items = append(items, port)
			}
		}
	}

	ports := make([]uint16, 0, len(items))
	seen := make(map[uint16]struct{}, len(items))
	for _, item := range items {
		if item < 1 || item > 65535 {
			continue
		}
		port := uint16(item)
		if _, exists := seen[port]; exists {
			continue
		}
		seen[port] = struct{}{}
		ports = append(ports, port)
	}
	if len(ports) == 0 {
		return nil
	}
	return ports
}

func parseDomainList(raw string) []string {
	value := strings.TrimSpace(raw)
	items := strings.Split(value, ",")
	if strings.HasPrefix(value, "[") {
		if err := json.Unmarshal([]byte(value), &items); err != nil {
			return nil
		}
	}
	result := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		domain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(item)), ".")
		if domain == "" || strings.ContainsAny(domain, "/:@?#*") {
			continue
		}
		if _, exists := seen[domain]; exists {
			continue
		}
		seen[domain] = struct{}{}
		result = append(result, domain)
	}
	return result
}

func normalizeToolKey(value string) string {
	return strings.TrimSpace(strings.ToLower(value))
}

func (s source) logLevel(key string, defaultValue string) string {
	value := strings.TrimSpace(strings.ToLower(s.get(key)))
	switch value {
	case "debug", "info", "warn", "error":
		return value
	default:
		return defaultValue
	}
}

func (s source) exportReturnSchema(key string) string {
	value := strings.TrimSpace(strings.ToUpper(s.get(key)))
	switch value {
	case "ALL", "SIGNED_URL", "OBJECTKEY":
		return value
	default:
		return "ALL"
	}
}

func (s source) workerConnectionConflictPolicy(key string) WorkerConnectionConflictPolicy {
	switch strings.TrimSpace(strings.ToUpper(s.get(key))) {
	case string(WorkerConnectionConflictPolicyReject):
		return WorkerConnectionConflictPolicyReject
	default:
		return WorkerConnectionConflictPolicyReplace
	}
}

func (s source) logFormat(key string, defaultValue string) string {
	value := strings.TrimSpace(strings.ToLower(s.get(key)))
	switch value {
	case "json", "text":
		return value
	default:
		return defaultValue
	}
}

// mcpToolParamCatalog enumerates every (toolName, paramName) pair that participates
// in env-driven override. Tool names match those registered in NewMCPHandler;
// param names match the snake_case JSON field keys in each input schema.
//
// Keeping this catalog in config (rather than httpapi) avoids an import cycle
// and localizes the mapping used to derive env var names.
var mcpToolParamCatalog = []struct {
	ToolName string
	Params   []string
}{
	{"echo", []string{"message", "timeout_ms"}},
	{"pythonExec", []string{"code", "timeout_ms"}},
	{"terminalExec", []string{"command", "session_id", "create_if_missing", "lease_ttl_sec", "timeout_ms"}},
	{"computerUse", []string{"command", "worker_id", "timeout_ms", "request_id"}},
	{"readImage", []string{"session_id", "file_path", "timeout_ms"}},
	{"exportFile", []string{"session_id", "file_path", "timeout_ms"}},
}

// loadMCPToolOverrides reads env vars of the form:
//
//	CONSOLE_MCP_TOOL_<TOOL>_NAME
//	CONSOLE_MCP_TOOL_<TOOL>_TITLE
//	CONSOLE_MCP_TOOL_<TOOL>_DESCRIPTION
//	CONSOLE_MCP_TOOL_<TOOL>_PARAM_<PARAM>_DESCRIPTION
//
// where <TOOL> is the camelCase tool name translated to UPPER_SNAKE (e.g.
// pythonExec → PYTHON_EXEC) and <PARAM> is the snake_case param name uppercased
// (e.g. session_id → SESSION_ID).
//
// The equivalent config file keys are the same names without the CONSOLE_
// prefix and lowercased, so nested tables such as
// `[mcp_tool.python_exec] description = "..."` are supported as well.
//
// An explicitly empty string is distinguishable from an unset key.
func (src source) mcpToolOverrides() map[string]MCPToolOverride {
	result := make(map[string]MCPToolOverride)
	for _, entry := range mcpToolParamCatalog {
		toolEnv := toolNameToEnvSegment(entry.ToolName)
		override := MCPToolOverride{}
		if v, ok := src.lookup("CONSOLE_MCP_TOOL_" + toolEnv + "_NAME"); ok {
			s := v
			override.Name = &s
		}
		if v, ok := src.lookup("CONSOLE_MCP_TOOL_" + toolEnv + "_TITLE"); ok {
			s := v
			override.Title = &s
		}
		if v, ok := src.lookup("CONSOLE_MCP_TOOL_" + toolEnv + "_DESCRIPTION"); ok {
			s := v
			override.Description = &s
		}
		params := make(map[string]*string)
		for _, param := range entry.Params {
			paramEnv := paramNameToEnvSegment(param)
			if v, ok := src.lookup("CONSOLE_MCP_TOOL_" + toolEnv + "_PARAM_" + paramEnv + "_DESCRIPTION"); ok {
				s := v
				params[param] = &s
			}
		}
		if len(params) > 0 {
			override.ParamDescriptions = params
		}
		if override.Name != nil || override.Title != nil || override.Description != nil || override.ParamDescriptions != nil {
			result[entry.ToolName] = override
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// toolNameToEnvSegment converts a camelCase tool name (e.g. "pythonExec") to
// the UPPER_SNAKE_CASE segment used in env variable names ("PYTHON_EXEC").
func toolNameToEnvSegment(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r - 32)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// paramNameToEnvSegment converts a snake_case param name (e.g. "session_id")
// to the UPPER_SNAKE_CASE segment used in env variable names ("SESSION_ID").
func paramNameToEnvSegment(name string) string {
	return strings.ToUpper(name)
}
