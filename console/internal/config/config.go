package config

import (
	"encoding/json"
	"log"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/pkg/configsource"
)

const (
	configFileEnvKey = "CONSOLE_CONFIG_FILE"
	envPrefix        = "CONSOLE_"

	defaultHTTPAddr                   = ":8089"
	defaultGRPCAddr                   = ":50051"
	defaultOfflineTTLSec              = 15
	defaultHeartbeatIntervalSec       = 5
	defaultDBDriver                   = "sqlite"
	defaultDBPath                     = "./db/onlyboxes-console.db"
	defaultDBBusyTimeoutMS            = 5000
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
	HeartbeatIntervalSec       int32
	WorkerConnectionPolicy     registry.WorkerConnectionConflictPolicy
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
	src := configsource.Load(envPrefix, configFileEnvKey)

	return Config{
		volume:                     loadVolumeConfig(src),
		ConfigFile:                 src.Path(),
		HTTPAddr:                   src.StringValue("CONSOLE_HTTP_ADDR", defaultHTTPAddr),
		GRPCAddr:                   src.StringValue("CONSOLE_GRPC_ADDR", defaultGRPCAddr),
		OfflineTTL:                 time.Duration(src.PositiveInt("CONSOLE_OFFLINE_TTL_SEC", defaultOfflineTTLSec)) * time.Second,
		HeartbeatIntervalSec:       int32(src.PositiveInt("CONSOLE_HEARTBEAT_INTERVAL_SEC", defaultHeartbeatIntervalSec)),
		WorkerConnectionPolicy:     registry.WorkerConnectionConflictPolicy(strings.ToUpper(src.OneOf("CONSOLE_WORKER_CONNECTION_CONFLICT_POLICY", "replace", "replace", "reject"))),
		DashboardUsername:          src.Get("CONSOLE_DASHBOARD_USERNAME"),
		DashboardPassword:          src.Get("CONSOLE_DASHBOARD_PASSWORD"),
		InitialAdminAPIKey:         src.Get("CONSOLE_INITIAL_ADMIN_API_KEY"),
		JITSigningKey:              src.Get("CONSOLE_JIT_SIGNING_KEY"),
		DashboardJITSigningKey:     src.Get("CONSOLE_DASHBOARD_JIT_SIGNING_KEY"),
		DBDriver:                   strings.ToLower(src.TrimmedStringValue("CONSOLE_DB_DRIVER", defaultDBDriver)),
		DBDSN:                      strings.TrimSpace(src.Get("CONSOLE_DB_DSN")),
		DBMaxOpenConns:             src.PositiveInt("CONSOLE_DB_MAX_OPEN_CONNS", persistence.DefaultPGMaxOpenConns),
		DBMaxIdleConns:             src.PositiveInt("CONSOLE_DB_MAX_IDLE_CONNS", persistence.DefaultPGMaxIdleConns),
		DBConnMaxLifetimeSec:       src.PositiveInt("CONSOLE_DB_CONN_MAX_LIFETIME_SEC", persistence.DefaultPGConnMaxLifetimeS),
		DBConnMaxIdleTimeSec:       src.PositiveInt("CONSOLE_DB_CONN_MAX_IDLE_TIME_SEC", persistence.DefaultPGConnMaxIdleTimeS),
		DBPath:                     src.StringValue("CONSOLE_DB_PATH", defaultDBPath),
		DBBusyTimeoutMS:            src.PositiveInt("CONSOLE_DB_BUSY_TIMEOUT_MS", defaultDBBusyTimeoutMS),
		HashKey:                    src.Get("CONSOLE_HASH_KEY"),
		TaskRetentionDays:          src.PositiveInt("CONSOLE_TASK_RETENTION_DAYS", defaultTaskRetentionDays),
		ExportFileEndpoint:         strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_ENDPOINT")),
		ExportFileRegion:           strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_REGION")),
		ExportFileBucketName:       strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_BUCKET_NAME")),
		ExportFilePrefix:           strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_EXPORT_PREFIX")),
		ExportFileAK:               strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_AK")),
		ExportFileSK:               strings.TrimSpace(src.Get("CONSOLE_EXPORT_FILE_SK")),
		ExportFileUploadTTL:        time.Duration(src.PositiveInt("CONSOLE_EXPORT_FILE_UPLOAD_PRESIGN_TTL_SEC", defaultExportUploadTTLSec)) * time.Second,
		ExportFileDownloadTTL:      time.Duration(src.PositiveInt("CONSOLE_EXPORT_FILE_DOWNLOAD_PRESIGN_TTL_SEC", defaultExportDownloadTTLSec)) * time.Second,
		ExportReturnSchema:         strings.ToUpper(src.OneOf("CONSOLE_EXPORT_RETURN_SCHEMA", "all", "all", "signed_url", "objectkey")),
		EnableRegistration:         src.BoolValue("CONSOLE_ENABLE_REGISTRATION", false),
		HiddenTools:                stringSet(src.Get("CONSOLE_HIDDEN_TOOLS")),
		MCPTokenQueryParam:         src.TrimmedStringValue("CONSOLE_MCP_TOKEN_QUERY_PARAM", defaultMCPTokenQueryParam),
		ComputerUseSessionIDPrefix: computerUseSessionIDPrefix(src),
		MCPToolOverrides:           mcpToolOverrides(src),
		ProxyEnabled:               src.BoolValue("CONSOLE_PROXY_ENABLED", false),
		ProxyPublicBaseDomain:      strings.TrimSpace(strings.ToLower(src.Get("CONSOLE_PROXY_PUBLIC_BASE_DOMAIN"))),
		ProxyPublicScheme:          strings.ToLower(src.TrimmedStringValue("CONSOLE_PROXY_PUBLIC_SCHEME", defaultProxyPublicScheme)),
		ProxyInternalAuthToken:     strings.TrimSpace(src.Get("CONSOLE_PROXY_INTERNAL_AUTH_TOKEN")),
		ProxyAllowedWorkerCIDRs:    parseCIDRList(src.Get("CONSOLE_PROXY_ALLOWED_WORKER_CIDRS")),
		ProxyAllowedWorkerPorts:    parsePortList(src.Get("CONSOLE_PROXY_ALLOWED_WORKER_PORTS")),
		ProxyAllowedDirectDomains:  parseDomainList(src.TrimmedStringValue("CONSOLE_PROXY_ALLOWED_DIRECT_DOMAINS", defaultProxyDirectDomain)),
		ProxyRouteTTL:              time.Duration(src.PositiveInt("CONSOLE_PROXY_ROUTE_TTL_SEC", defaultProxyRouteTTLSec)) * time.Second,
		ProxyRouteKeyLength:        src.BoundedInt("CONSOLE_PROXY_ROUTE_KEY_LENGTH", defaultProxyRouteKeyLength, minProxyRouteKeyLength, maxProxyRouteKeyLength),
		ProxyRouteMaxPerAccount:    src.PositiveInt("CONSOLE_PROXY_ROUTE_MAX_PER_ACCOUNT", defaultProxyRouteMaxPerAccount),
		ProxyRouteMaxPerSession:    src.PositiveInt("CONSOLE_PROXY_ROUTE_MAX_PER_SESSION", defaultProxyRouteMaxPerSession),
		LogLevel:                   src.LogLevel("CONSOLE_LOG_LEVEL", defaultLogLevel),
		LogFormat:                  src.LogFormat("CONSOLE_LOG_FORMAT", defaultLogFormat),
		LogAddSource:               src.BoolValue("CONSOLE_LOG_ADD_SOURCE", defaultLogAddSource),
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

func computerUseSessionIDPrefix(src configsource.Source) string {
	const key = "CONSOLE_COMPUTER_USE_SESSION_ID_PREFIX"
	value, configured := src.Lookup(key)
	value = strings.TrimSpace(value)
	if value != "" {
		return value
	}
	if configured {
		log.Printf("warning: %s is blank; using default %q", key, defaultComputerUseSessionIDPrefix)
	}
	return defaultComputerUseSessionIDPrefix
}

// stringSet accepts either the comma separated form used by environment
// variables or the JSON array produced by a TOML array.
func stringSet(raw string) map[string]bool {
	items, ok := configsource.SplitStringList(raw)
	if !ok {
		return nil
	}

	result := make(map[string]bool)
	for _, item := range items {
		item = strings.TrimSpace(strings.ToLower(item))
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
	items, ok := configsource.SplitStringList(raw)
	if !ok {
		return nil
	}

	prefixes := make([]netip.Prefix, 0, len(items))
	for _, item := range items {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil {
			continue
		}
		prefix = prefix.Masked()
		if !slices.Contains(prefixes, prefix) {
			prefixes = append(prefixes, prefix)
		}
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
	for _, item := range items {
		if item < 1 || item > 65535 {
			continue
		}
		port := uint16(item)
		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	if len(ports) == 0 {
		return nil
	}
	return ports
}

func parseDomainList(raw string) []string {
	items, ok := configsource.SplitStringList(raw)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		domain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(item)), ".")
		if domain == "" || strings.ContainsAny(domain, "/:@?#*") {
			continue
		}
		if !slices.Contains(result, domain) {
			result = append(result, domain)
		}
	}
	return result
}

// mcpToolParamCatalog enumerates every (toolName, envSegment, paramName) entry
// that participates in env-driven override. Tool names match those registered
// in NewMCPHandler; param names match the snake_case JSON field keys in each
// input schema.
//
// Keeping this catalog in config (rather than httpapi) avoids an import cycle
// and localizes the mapping used to derive env var names.
var mcpToolParamCatalog = []struct {
	ToolName   string
	EnvSegment string
	Params     []string
}{
	{"echo", "ECHO", []string{"message", "timeout_ms"}},
	{"pythonExec", "PYTHON_EXEC", []string{"code", "timeout_ms"}},
	{"terminalExec", "TERMINAL_EXEC", []string{"command", "session_id", "create_if_missing", "lease_ttl_sec", "timeout_ms"}},
	{"computerUse", "COMPUTER_USE", []string{"command", "worker_id", "timeout_ms", "request_id"}},
	{"readImage", "READ_IMAGE", []string{"session_id", "file_path", "timeout_ms"}},
	{"exportFile", "EXPORT_FILE", []string{"session_id", "file_path", "timeout_ms"}},
}

// mcpToolOverrides reads env vars of the form:
//
//	CONSOLE_MCP_TOOL_<TOOL>_NAME
//	CONSOLE_MCP_TOOL_<TOOL>_TITLE
//	CONSOLE_MCP_TOOL_<TOOL>_DESCRIPTION
//	CONSOLE_MCP_TOOL_<TOOL>_PARAM_<PARAM>_DESCRIPTION
//
// The equivalent config file keys are the same names without the CONSOLE_
// prefix and lowercased, so nested tables such as
// `[mcp_tool.python_exec] description = "..."` are supported as well.
//
// An explicitly empty string is distinguishable from an unset key.
func mcpToolOverrides(src configsource.Source) map[string]MCPToolOverride {
	lookupPtr := func(key string) *string {
		v, ok := src.Lookup(key)
		if !ok {
			return nil
		}
		return &v
	}

	result := make(map[string]MCPToolOverride)
	for _, entry := range mcpToolParamCatalog {
		prefix := "CONSOLE_MCP_TOOL_" + entry.EnvSegment + "_"
		override := MCPToolOverride{
			Name:        lookupPtr(prefix + "NAME"),
			Title:       lookupPtr(prefix + "TITLE"),
			Description: lookupPtr(prefix + "DESCRIPTION"),
		}
		params := make(map[string]*string)
		for _, param := range entry.Params {
			if p := lookupPtr(prefix + "PARAM_" + strings.ToUpper(param) + "_DESCRIPTION"); p != nil {
				params[param] = p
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
