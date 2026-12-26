package workerbase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/configsource"
)

func TestLoadBaseAndLogDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), configsource.DefaultFileName)
	content := `
console_grpc_target = "10.0.0.1:50051"
console_insecure = true
id = "worker-1"
secret = "s3cret"
heartbeat_interval_sec = 7
log_level = "debug"
log_format = "text"
log_add_source = true

[labels]
region = "cn"
description = "gpu,shared"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	t.Setenv(WorkerConfigFileEnvKey, path)

	cfg := LoadBase(LoadWorkerSource(), "docker")
	if cfg.ConfigFile != path || cfg.ConsoleGRPCTarget != "10.0.0.1:50051" || cfg.ConsoleTLS {
		t.Fatalf("unexpected base config: %+v", cfg)
	}
	if cfg.WorkerID != "worker-1" || cfg.WorkerSecret != "s3cret" {
		t.Fatalf("unexpected identity: %q/%q", cfg.WorkerID, cfg.WorkerSecret)
	}
	if cfg.HeartbeatInterval != 7*time.Second || cfg.CallTimeout != 18*time.Second {
		t.Fatalf("unexpected timings: %s/%s", cfg.HeartbeatInterval, cfg.CallTimeout)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "text" || !cfg.LogAddSource {
		t.Fatalf("unexpected log config: %q/%q/%t", cfg.LogLevel, cfg.LogFormat, cfg.LogAddSource)
	}
	if cfg.Labels["region"] != "cn" || cfg.Labels["description"] != "gpu,shared" {
		t.Fatalf("unexpected labels: %v", cfg.Labels)
	}

	// Invalid log values fall back to defaults.
	t.Setenv("WORKER_LOG_LEVEL", "verbose")
	t.Setenv("WORKER_LOG_FORMAT", "yaml")
	t.Setenv("WORKER_LOG_ADD_SOURCE", "invalid")
	t.Setenv("WORKER_HEARTBEAT_INTERVAL_SEC", "5")
	t.Setenv("WORKER_CALL_TIMEOUT_SEC", "")
	fallback := LoadBase(LoadWorkerSource(), "docker")
	if fallback.LogLevel != DefaultLogLevel || fallback.LogFormat != DefaultLogFormat || fallback.LogAddSource {
		t.Fatalf("expected fallback log config, got %+v", fallback)
	}
	if fallback.CallTimeout != 13*time.Second {
		t.Fatalf("expected 13s dynamic call timeout, got %s", fallback.CallTimeout)
	}
}

func TestTerminalCommandDispatchSummary(t *testing.T) {
	t.Parallel()
	invalidJSON := []byte("not-json")
	missingFields := []byte(`{"session_id":"s1","file_path":"   "}`)
	unsupported := []byte(`{"x":1}`)
	tests := []struct {
		name, capability string
		payload          []byte
		want             string
	}{
		{"echo", CapEcho, []byte(`{"message":"hello"}`), "message_len=5"},
		{"python", CapPythonExec, []byte(`{"code":"abc"}`), "code_len=3"},
		{"terminal_default", CapTerminalExec, []byte(`{"command":"pwd","session_id":"s1"}`), "command_len=3 session_id_present=true create_if_missing=false lease_ttl_sec=default"},
		{"terminal_explicit", CapTerminalExec, []byte(`{"command":"ls","create_if_missing":true,"lease_ttl_sec":90}`), "command_len=2 session_id_present=false create_if_missing=true lease_ttl_sec=90"},
		{"lease_renew", CapTerminalLeaseRenew, []byte(`{"session_id":"s1","lease_ttl_sec":120}`), "session_id_present=true lease_ttl_sec=120"},
		{"resource_read", CapTerminalResource, []byte(`{"session_id":"s1","file_path":"/tmp/a","action":"read"}`), "action=read session_id_present=true file_path_len=6 signed_url_present=false"},
		{"resource_validate", CapTerminalResource, []byte(`{"session_id":"s1","file_path":"/tmp/a","action":"validate"}`), "action=validate session_id_present=true file_path_len=6 signed_url_present=false"},
		{"resource_default", CapTerminalResource, []byte(`{"session_id":"s1","file_path":"/tmp/a"}`), "action=default session_id_present=true file_path_len=6 signed_url_present=false"},
		{"resource_export", CapTerminalResource, []byte(`{"session_id":"s1","file_path":"/tmp/a","action":"export","signed_url":"https://uploads.example.com/put"}`), "action=export session_id_present=true file_path_len=6 signed_url_present=true"},
		{"resource_invalid_action", CapTerminalResource, []byte(`{"session_id":"s1","file_path":"/tmp/a","action":"download"}`), "action=invalid session_id_present=true file_path_len=6 signed_url_present=false"},
		{"invalid_json", CapPythonExec, invalidJSON, fmt.Sprintf("payload_len=%d summary=parse_failed", len(invalidJSON))},
		{"missing_fields", CapTerminalResource, missingFields, fmt.Sprintf("payload_len=%d summary=parse_failed", len(missingFields))},
		{"unsupported", "unknown", unsupported, fmt.Sprintf("payload_len=%d summary=unsupported_capability", len(unsupported))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := TerminalCommandDispatchSummary(tc.capability, tc.payload, nil); got != tc.want {
				t.Fatalf("want %q, got %q", tc.want, got)
			}
		})
	}
}

func TestHeartbeatLoopAckTimeoutHandling(t *testing.T) {
	noJitter := func(base time.Duration, _ int) time.Duration { return base }
	outbound := make(chan *registryv1.ConnectRequest, 8)
	ackCh := make(chan *registryv1.HeartbeatAck, 1)
	errCh := make(chan error, 1)

	err := HeartbeatLoop(context.Background(), outbound, ackCh, errCh, "w1", "s1", 20*time.Millisecond, 0, 10*time.Millisecond, func() int32 { return 1 }, noJitter)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if len(outbound) < 2 {
		t.Fatalf("expected at least 2 heartbeats, got %d", len(outbound))
	}
}

func TestLoadTerminalBoundsMaxInflightToProtocolInt32(t *testing.T) {
	defaults := TerminalDefaults{
		LeaseDefaultSec:             60,
		SessionMaxInflight:          1,
		EchoMaxInflight:             4,
		PythonExecMaxInflight:       5,
		TerminalExecMaxInflight:     6,
		TerminalResourceMaxInflight: 7,
	}

	maxStr := strconv.FormatInt(MaxProtocolInt32, 10)
	t.Setenv("WORKER_ECHO_MAX_INFLIGHT", maxStr)
	t.Setenv("WORKER_PYTHON_EXEC_MAX_INFLIGHT", maxStr)
	t.Setenv("WORKER_TERMINAL_EXEC_MAX_INFLIGHT", maxStr)
	t.Setenv("WORKER_TERMINAL_RESOURCE_MAX_INFLIGHT", maxStr)
	atMax := LoadTerminal(LoadWorkerSource(), defaults)
	if atMax.EchoMaxInflight != math.MaxInt32 ||
		atMax.PythonExecMaxInflight != math.MaxInt32 ||
		atMax.TerminalExecMaxInflight != math.MaxInt32 ||
		atMax.TerminalResourceMaxInflight != math.MaxInt32 {
		t.Fatalf("expected MaxInt32 to be accepted, got %+v", atMax)
	}

	overflowStr := strconv.FormatInt(MaxProtocolInt32+1, 10)
	t.Setenv("WORKER_ECHO_MAX_INFLIGHT", overflowStr)
	t.Setenv("WORKER_PYTHON_EXEC_MAX_INFLIGHT", overflowStr)
	t.Setenv("WORKER_TERMINAL_EXEC_MAX_INFLIGHT", overflowStr)
	t.Setenv("WORKER_TERMINAL_RESOURCE_MAX_INFLIGHT", overflowStr)
	overflowed := LoadTerminal(LoadWorkerSource(), defaults)
	if overflowed.EchoMaxInflight != defaults.EchoMaxInflight ||
		overflowed.PythonExecMaxInflight != defaults.PythonExecMaxInflight ||
		overflowed.TerminalExecMaxInflight != defaults.TerminalExecMaxInflight ||
		overflowed.TerminalResourceMaxInflight != defaults.TerminalResourceMaxInflight {
		t.Fatalf("expected values > MaxInt32 to fall back to defaults, got %+v", overflowed)
	}

	if int64(math.MaxInt) > MaxProtocolInt32 {
		overflowInt := int(MaxProtocolInt32) + 1
		caps := StandardTerminalCapabilities(TerminalConfig{
			EchoMaxInflight:             overflowInt,
			PythonExecMaxInflight:       overflowInt,
			TerminalExecMaxInflight:     overflowInt,
			TerminalResourceMaxInflight: overflowInt,
		})
		for _, capDecl := range caps {
			if capDecl.GetMaxInflight() != math.MaxInt32 {
				t.Fatalf("expected %s MaxInflight clamped to MaxInt32, got %d", capDecl.GetName(), capDecl.GetMaxInflight())
			}
		}
	}
}

func TestLoggingAddSourceReportsCallerFileNotLoggingGo(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	var buf bytes.Buffer
	slog.SetDefault(slog.New(newLogHandler(&buf, "info", "json", true)))

	_, _, wantLine, _ := runtime.Caller(0)
	Infof("hello\n%s", "world")
	wantLine++ // Infof is on the immediately following line.

	var record struct {
		Level  string `json:"level"`
		Msg    string `json:"msg"`
		Source struct {
			File string `json:"file"`
			Line int    `json:"line"`
		} `json:"source"`
	}
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal log json (%q): %v", buf.String(), err)
	}
	if record.Level != "INFO" || record.Msg != `hello\nworld` {
		t.Fatalf("unexpected log record: %+v", record)
	}
	if !strings.HasSuffix(record.Source.File, "workerbase_test.go") || strings.HasSuffix(record.Source.File, "logging.go") {
		t.Fatalf("expected caller file workerbase_test.go, got %q", record.Source.File)
	}
	if record.Source.Line != wantLine {
		t.Fatalf("expected caller line %d, got %d", wantLine, record.Source.Line)
	}

	buf.Reset()
	_, _, warnLine, _ := runtime.Caller(0)
	Warnf("warn %d", 42)
	warnLine++
	record = struct {
		Level  string `json:"level"`
		Msg    string `json:"msg"`
		Source struct {
			File string `json:"file"`
			Line int    `json:"line"`
		} `json:"source"`
	}{}
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("unmarshal warn json (%q): %v", buf.String(), err)
	}
	if record.Level != "WARN" || record.Msg != "warn 42" {
		t.Fatalf("unexpected warn record: %+v", record)
	}
	if !strings.HasSuffix(record.Source.File, "workerbase_test.go") || record.Source.Line != warnLine {
		t.Fatalf("expected warn caller workerbase_test.go:%d, got %s:%d", warnLine, record.Source.File, record.Source.Line)
	}
}

func TestValidateTerminalMaxActiveSessionsAndBuildHello(t *testing.T) {
	if err := ValidateTerminalMaxActiveSessions(int(MaxProtocolInt32)); err != nil {
		t.Fatalf("expected max protocol value to be valid: %v", err)
	}
	if err := ValidateTerminalMaxActiveSessions(int(MaxProtocolInt32 + 1)); err == nil {
		t.Fatal("expected protocol overflow to be rejected")
	}

	unlimited := 0
	hello, err := BuildHello(BaseConfig{WorkerID: "w1", WorkerSecret: "sec", ExecutorKind: "docker"}, HelloOptions{
		DefaultNodeNamePrefix: "worker-docker",
		MaxActiveSessions:     &unlimited,
	})
	if err != nil {
		t.Fatalf("BuildHello unlimited failed: %v", err)
	}
	if cap := hello.GetTerminalSessionCapacity(); cap == nil || cap.GetMaxActiveSessions() != 0 {
		t.Fatalf("expected explicit unlimited capacity, got %#v", cap)
	}
	if hello.GetVersion() != Version {
		t.Fatalf("expected default version %q, got %q", Version, hello.GetVersion())
	}

	if _, err := BuildHello(BaseConfig{WorkerID: "w1"}, HelloOptions{
		MaxActiveSessions:  &unlimited,
		ActiveSessionCount: -1,
	}); err == nil {
		t.Fatal("expected negative active session count to be rejected")
	}
}
