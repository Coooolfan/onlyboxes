package configsource

import (
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const DefaultFileName = "config.toml"

// Source resolves configuration values from environment variables first and
// falls back to values declared in config.toml.
type Source struct {
	envPrefix string
	path      string
	values    map[string]string
}

// Load discovers config.toml using configFileEnvKey, the executable directory,
// or the current working directory.
func Load(envPrefix, configFileEnvKey string) Source {
	path, explicit := configFilePath(configFileEnvKey)
	if path == "" {
		return Source{envPrefix: envPrefix, values: map[string]string{}}
	}

	raw := map[string]any{}
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		if os.IsNotExist(err) && !explicit {
			return Source{envPrefix: envPrefix, values: map[string]string{}}
		}
		log.Fatalf("failed to load config file %s: %v", path, err)
	}
	return Source{envPrefix: envPrefix, path: path, values: flatten(raw)}
}

func configFilePath(configFileEnvKey string) (string, bool) {
	if explicit := strings.TrimSpace(os.Getenv(configFileEnvKey)); explicit != "" {
		return explicit, true
	}
	if executable, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(executable); err == nil {
			executable = resolved
		}
		candidate := filepath.Join(filepath.Dir(executable), DefaultFileName)
		if fileExists(candidate) {
			return candidate, false
		}
	}
	if fileExists(DefaultFileName) {
		return DefaultFileName, false
	}
	return "", false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// Path returns the loaded config file path, empty when no file was used.
func (s Source) Path() string { return s.path }

// Lookup reports whether a key is declared in the environment or in the config
// file, mirroring os.LookupEnv semantics (an explicit empty value counts as set).
func (s Source) Lookup(envKey string) (string, bool) {
	if value, ok := os.LookupEnv(envKey); ok {
		return value, true
	}
	value, ok := s.values[s.fileKey(envKey)]
	return value, ok
}

// Get returns the value for envKey, falling back to the matching config file key.
func (s Source) Get(envKey string) string {
	value, _ := s.Lookup(envKey)
	return value
}

// GetWithEnvAliases checks envKey, then aliases in order, before falling back
// to the config file key for envKey.
func (s Source) GetWithEnvAliases(envKey string, aliases ...string) string {
	if value, ok := os.LookupEnv(envKey); ok {
		return value
	}
	for _, alias := range aliases {
		if value, ok := os.LookupEnv(alias); ok {
			return value
		}
	}
	return s.values[s.fileKey(envKey)]
}

func (s Source) fileKey(envKey string) string {
	return strings.ToLower(strings.TrimPrefix(envKey, s.envPrefix))
}

func (s Source) StringValue(key, defaultValue string) string {
	if value := s.Get(key); value != "" {
		return value
	}
	return defaultValue
}

func (s Source) TrimmedStringValue(key, defaultValue string) string {
	if value := strings.TrimSpace(s.Get(key)); value != "" {
		return value
	}
	return defaultValue
}

func (s Source) PositiveInt(key string, defaultValue int) int {
	return s.BoundedInt(key, defaultValue, 1, math.MaxInt)
}

func (s Source) NonNegativeInt(key string, defaultValue int) int {
	return s.BoundedInt(key, defaultValue, 0, math.MaxInt)
}

func (s Source) Percent(key string, defaultValue int) int {
	return s.BoundedInt(key, defaultValue, 0, 100)
}

func (s Source) BoundedInt(key string, defaultValue, minValue, maxValue int) int {
	value := strings.TrimSpace(s.Get(key))
	if value == "" {
		return defaultValue
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minValue || parsed > maxValue {
		return defaultValue
	}
	return parsed
}

func (s Source) BoolValue(key string, defaultValue bool) bool {
	switch strings.ToLower(strings.TrimSpace(s.Get(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return defaultValue
	}
}

func (s Source) OneOf(key, defaultValue string, allowed ...string) string {
	value := strings.ToLower(strings.TrimSpace(s.Get(key)))
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return defaultValue
}

func (s Source) LogLevel(key, defaultValue string) string {
	return s.OneOf(key, defaultValue, "debug", "info", "warn", "error")
}

func (s Source) LogFormat(key, defaultValue string) string {
	return s.OneOf(key, defaultValue, "json", "text")
}

func PositiveIntValue(raw string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func ClampInt(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}

// DefaultCallTimeoutSec returns ceil(2.5 * heartbeatSec) without floating point.
func DefaultCallTimeoutSec(heartbeatSec, defaultHeartbeatSec int) int {
	if heartbeatSec <= 0 {
		heartbeatSec = defaultHeartbeatSec
	}
	return (heartbeatSec*5 + 1) / 2
}

// SplitStringList accepts either a JSON string array (as emitted by TOML
// arrays) or a comma-separated list.
func SplitStringList(raw string) ([]string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, false
	}
	if strings.HasPrefix(value, "[") {
		var items []string
		if err := json.Unmarshal([]byte(value), &items); err != nil {
			return nil, false
		}
		return items, true
	}
	return strings.Split(value, ","), true
}

// ParseUniqueJSONStringList decodes a JSON array of strings, trimming entries
// and removing blanks and duplicates while preserving order.
func ParseUniqueJSONStringList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var decoded []string
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return []string{}
	}
	result := make([]string, 0, len(decoded))
	seen := make(map[string]struct{}, len(decoded))
	for _, entry := range decoded {
		value := strings.TrimSpace(entry)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

// ParseLabels decodes either a JSON object (as emitted by TOML tables) or a
// comma-separated key=value list.
func ParseLabels(raw string) map[string]string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]string{}
	}
	if strings.HasPrefix(trimmed, "{") {
		decoded := map[string]string{}
		if json.Unmarshal([]byte(trimmed), &decoded) == nil {
			labels := make(map[string]string, len(decoded))
			for key, value := range decoded {
				if key = strings.TrimSpace(key); key != "" {
					labels[key] = strings.TrimSpace(value)
				}
			}
			return labels
		}
	}
	parts := strings.Split(raw, ",")
	labels := make(map[string]string, len(parts))
	for _, part := range parts {
		tokens := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(tokens) != 2 {
			continue
		}
		if key := strings.TrimSpace(tokens[0]); key != "" {
			labels[key] = strings.TrimSpace(tokens[1])
		}
	}
	return labels
}

func flatten(raw map[string]any) map[string]string {
	values := make(map[string]string, len(raw))
	flattenInto(values, "", raw)
	return values
}

func flattenInto(values map[string]string, prefix string, table map[string]any) {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	fullKeyFor := func(key string) string {
		fullKey := strings.ToLower(key)
		if prefix != "" {
			fullKey = prefix + "_" + fullKey
		}
		return fullKey
	}

	for _, key := range keys {
		if nested, ok := table[key].(map[string]any); ok {
			flattenInto(values, fullKeyFor(key), nested)
		}
	}
	for _, key := range keys {
		if encoded, ok := encodeValue(table[key]); ok {
			values[fullKeyFor(key)] = encoded
		}
	}
}

func encodeValue(value any) (string, bool) {
	switch typed := value.(type) {
	case string:
		return typed, true
	case bool:
		return strconv.FormatBool(typed), true
	case int64:
		return strconv.FormatInt(typed, 10), true
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64), true
	case time.Time:
		return typed.Format(time.RFC3339Nano), true
	case []any:
		return encodeArray(typed)
	case []map[string]any:
		return encodeTableArray(typed)
	case map[string]any:
		return encodeTable(typed), true
	default:
		return "", false
	}
}

func encodeArray(items []any) (string, bool) {
	encoded := make([]any, 0, len(items))
	for _, item := range items {
		value, ok := normalizeJSONArrayItem(item)
		if !ok {
			return "", false
		}
		encoded = append(encoded, value)
	}
	payload, err := json.Marshal(encoded)
	if err != nil {
		return "", false
	}
	return string(payload), true
}

func encodeTableArray(items []map[string]any) (string, bool) {
	encoded := make([]any, 0, len(items))
	for _, item := range items {
		value, ok := normalizeJSONArrayItem(item)
		if !ok {
			return "", false
		}
		encoded = append(encoded, value)
	}
	payload, err := json.Marshal(encoded)
	if err != nil {
		return "", false
	}
	return string(payload), true
}

func normalizeJSONArrayItem(value any) (any, bool) {
	switch typed := value.(type) {
	case string, bool, int64, float64:
		return typed, true
	case time.Time:
		return typed.Format(time.RFC3339Nano), true
	case []any:
		encoded := make([]any, 0, len(typed))
		for _, item := range typed {
			normalized, ok := normalizeJSONArrayItem(item)
			if !ok {
				return nil, false
			}
			encoded = append(encoded, normalized)
		}
		return encoded, true
	case []map[string]any:
		encoded := make([]any, 0, len(typed))
		for _, item := range typed {
			normalized, ok := normalizeJSONArrayItem(item)
			if !ok {
				return nil, false
			}
			encoded = append(encoded, normalized)
		}
		return encoded, true
	case map[string]any:
		encoded := make(map[string]any, len(typed))
		for key, rawValue := range typed {
			if normalized, ok := normalizeJSONArrayItem(rawValue); ok {
				encoded[key] = normalized
			}
		}
		return encoded, true
	default:
		return nil, false
	}
}

func encodeTable(table map[string]any) string {
	encoded := make(map[string]string, len(table))
	for key, rawValue := range table {
		if value, ok := encodeValue(rawValue); ok {
			encoded[key] = value
		}
	}
	payload, err := json.Marshal(encoded)
	if err != nil {
		return "{}"
	}
	return string(payload)
}
