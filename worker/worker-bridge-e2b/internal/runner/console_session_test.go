package runner

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/proxytoken"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase/workerbasetest"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/config"
)

func TestConsoleSessionContract(t *testing.T) {
	var commandResults atomic.Int32
	addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
		hello, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
			SessionId:            "console-session",
			HeartbeatIntervalSec: 1,
		}, true)
		if err != nil {
			return err
		}
		if hello.GetNodeId() != "worker-e2b-1" || hello.GetWorkerSecret() != "worker-secret" {
			return workerbasetest.ErrUnauthenticated("invalid hello identity")
		}
		if hello.GetExecutorKind() != "e2b" || !strings.HasPrefix(hello.GetNodeName(), "e2b-") {
			return workerbasetest.ErrInvalidArgument("invalid hello metadata")
		}
		capabilities := map[string]int32{}
		for _, declaration := range hello.GetCapabilities() {
			capabilities[declaration.GetName()] = declaration.GetMaxInflight()
		}
		for _, name := range []string{"echo", "pythonExec", "terminalExec", "terminalLeaseRenew", "terminalResource"} {
			if capabilities[name] != 4 {
				return workerbasetest.ErrInvalidArgument("invalid capability %s", name)
			}
		}
		capacity := hello.GetTerminalSessionCapacity()
		if capacity == nil || capacity.GetMaxActiveSessions() != 9 || capacity.GetActiveSessionCount() != 3 {
			return workerbasetest.ErrInvalidArgument("invalid terminal session capacity: %#v", capacity)
		}

		heartbeatFrame, err := stream.Recv()
		if err != nil {
			return err
		}
		heartbeat := heartbeatFrame.GetHeartbeat()
		if heartbeat == nil ||
			heartbeat.GetNodeId() != hello.GetNodeId() ||
			heartbeat.GetSessionId() != "console-session" ||
			heartbeat.GetActiveSessionCount() != 3 {
			return workerbasetest.ErrInvalidArgument("invalid heartbeat")
		}
		if err := workerbasetest.SendDispatch(stream, &registryv1.CommandDispatch{
			CommandId:   "echo-command",
			Capability:  "echo",
			PayloadJson: []byte(`{"message":"from-console"}`),
		}); err != nil {
			return err
		}
		if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
			return err
		}
		for {
			frame, err := stream.Recv()
			if err != nil {
				return err
			}
			if result := frame.GetCommandResult(); result != nil {
				var payload struct {
					Message string `json:"message"`
				}
				if result.GetCommandId() != "echo-command" ||
					json.Unmarshal(result.GetPayloadJson(), &payload) != nil ||
					payload.Message != "from-console" {
					return workerbasetest.ErrInvalidArgument("invalid command result")
				}
				commandResults.Add(1)
				return workerbasetest.ErrFailedPrecondition("session replaced")
			}
		}
	})

	cfg := consoleTestConfig()
	cfg.ConsoleGRPCTarget = addr
	cfg.TerminalMaxActiveSessions = 9
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	connected, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, sessionDeps{
		activeSessions: func() int32 { return 3 },
	}))
	if !connected {
		t.Fatal("expected the session handshake to complete")
	}
	if !workerbasetest.IsFailedPrecondition(err) {
		t.Fatalf("expected FailedPrecondition, got %v", err)
	}
	if commandResults.Load() != 1 {
		t.Fatalf("expected one command result")
	}
}

func TestBuildHelloAdvertisesE2BDirectProxy(t *testing.T) {
	cfg := consoleTestConfig()
	cfg.ProxyEnabled = true
	hello, err := buildHello(cfg, 0)
	if err != nil {
		t.Fatalf("buildHello failed: %v", err)
	}
	if hello.GetLabels()[proxytoken.ProxyDirectLabel] != proxytoken.ProxyDirectE2B {
		t.Fatalf("missing E2B direct proxy label: %#v", hello.GetLabels())
	}
	found := false
	for _, capability := range hello.GetCapabilities() {
		if capability.GetName() == terminalProxyCapabilityDeclared {
			found = true
		}
	}
	if !found {
		t.Fatal("missing terminalProxy capability")
	}
}

func TestBuildHelloClampsMaxInflightToProtocolInt32(t *testing.T) {
	if int64(math.MaxInt) <= workerbase.MaxProtocolInt32 {
		t.Skip("int cannot exceed MaxInt32 on this architecture")
	}
	overflow := int(workerbase.MaxProtocolInt32) + 1
	cfg := consoleTestConfig()
	cfg.ProxyEnabled = true
	cfg.EchoMaxInflight = overflow
	cfg.PythonExecMaxInflight = overflow
	cfg.TerminalExecMaxInflight = overflow
	cfg.TerminalResourceMaxInflight = overflow

	hello, err := buildHello(cfg, 0)
	if err != nil {
		t.Fatalf("buildHello failed: %v", err)
	}
	for _, capDecl := range hello.GetCapabilities() {
		if capDecl.GetMaxInflight() != math.MaxInt32 {
			t.Fatalf("expected %s MaxInflight clamped to MaxInt32, got %d", capDecl.GetName(), capDecl.GetMaxInflight())
		}
	}
}

func TestRunRejectsTerminalCapacityOutsideProtocolRange(t *testing.T) {
	cfg := consoleTestConfig()
	cfg.E2BAPIKey = "api-key"
	cfg.E2BPythonTemplate = "python-template"
	cfg.E2BTerminalTemplate = "terminal-template"
	cfg.TerminalMaxActiveSessions = int(workerbase.MaxProtocolInt32 + 1)

	err := Run(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "WORKER_TERMINAL_MAX_ACTIVE_SESSIONS") {
		t.Fatalf("expected terminal capacity validation error, got %v", err)
	}
}

func TestConsoleSessionDispatchesAllCapabilities(t *testing.T) {
	var resultCount atomic.Int32
	addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
		if _, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
			SessionId:            "all-capabilities",
			HeartbeatIntervalSec: 1,
		}, true); err != nil {
			return err
		}
		firstHeartbeat, err := stream.Recv()
		if err != nil || firstHeartbeat.GetHeartbeat() == nil {
			return workerbasetest.ErrInvalidArgument("heartbeat required")
		}
		dispatches := []*registryv1.CommandDispatch{
			{CommandId: "echo", Capability: "echo", PayloadJson: []byte(`{"message":"echo-ok"}`)},
			{CommandId: "python", Capability: "pythonExec", PayloadJson: []byte(`{"code":"print(1)"}`)},
			{CommandId: "terminal", Capability: "terminalExec", PayloadJson: []byte(`{"command":"pwd"}`)},
			{CommandId: "resource", Capability: "terminalResource", PayloadJson: []byte(`{"session_id":"terminal-session","file_path":"/tmp/file.txt","action":"read"}`)},
		}
		for _, dispatch := range dispatches {
			if err := workerbasetest.SendDispatch(stream, dispatch); err != nil {
				return err
			}
		}
		if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
			return err
		}
		seen := map[string]bool{}
		for len(seen) < len(dispatches) {
			frame, err := stream.Recv()
			if err != nil {
				return err
			}
			result := frame.GetCommandResult()
			if result == nil {
				continue
			}
			if result.GetError() != nil || len(result.GetPayloadJson()) == 0 {
				return workerbasetest.ErrInvalidArgument("capability %s failed", result.GetCommandId())
			}
			seen[result.GetCommandId()] = true
		}
		resultCount.Store(int32(len(seen)))
		return workerbasetest.ErrFailedPrecondition("contract complete")
	})

	deps := sessionDeps{
		handlers: workerbase.TerminalHandlers{
			PythonExec: func(context.Context, string) (workerbase.PythonExecResult, error) {
				return workerbase.PythonExecResult{Output: "python-ok", ExitCode: 0}, nil
			},
			TerminalExec: func(context.Context, workerbase.TerminalExecPayload) (workerbase.TerminalExecResult, error) {
				return workerbase.TerminalExecResult{SessionID: "terminal-session", Stdout: "terminal-ok"}, nil
			},
			TerminalResource: func(context.Context, workerbase.TerminalResourcePayload) (workerbase.TerminalResourceResult, error) {
				return workerbase.TerminalResourceResult{
					SessionID: "terminal-session",
					FilePath:  "/tmp/file.txt",
					MIMEType:  "text/plain",
					SizeBytes: 2,
					Blob:      []byte("ok"),
				}, nil
			},
		},
	}

	cfg := consoleTestConfig()
	cfg.ConsoleGRPCTarget = addr
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, deps)); !workerbasetest.IsFailedPrecondition(err) {
		t.Fatalf("expected FailedPrecondition after all results, got %v", err)
	}
	if got := resultCount.Load(); got != 4 {
		t.Fatalf("expected all four capability results, got %d", got)
	}
}

func consoleTestConfig() config.Config {
	return config.Config{
		BaseConfig: workerbase.BaseConfig{
			ConsoleGRPCTarget: "127.0.0.1:1",
			ConsoleTLS:        false,
			WorkerID:          "worker-e2b-1",
			WorkerSecret:      "worker-secret",
			HeartbeatInterval: 10 * time.Millisecond,
			HeartbeatJitter:   0,
			CallTimeout:       time.Second,
			NodeName:          "e2b-test",
			ExecutorKind:      "e2b",
		},
		TerminalConfig: workerbase.TerminalConfig{
			EchoMaxInflight:             4,
			PythonExecMaxInflight:       4,
			TerminalExecMaxInflight:     4,
			TerminalResourceMaxInflight: 4,
		},
	}
}
