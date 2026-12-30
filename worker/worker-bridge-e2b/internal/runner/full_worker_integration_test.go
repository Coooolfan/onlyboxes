package runner

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase/workerbasetest"
	"github.com/onlyboxes/onlyboxes/worker/worker-bridge-e2b/internal/e2b"
)

func TestIntegrationConsoleDispatchesAllCapabilitiesToE2B(t *testing.T) {
	if os.Getenv("E2B_INTEGRATION") != "1" {
		t.Skip("set E2B_INTEGRATION=1 to run against E2B")
	}
	apiKey := strings.TrimSpace(os.Getenv("E2B_API_KEY"))
	pythonTemplate := strings.TrimSpace(os.Getenv("E2B_PYTHON_TEMPLATE"))
	terminalTemplate := strings.TrimSpace(os.Getenv("E2B_TERMINAL_TEMPLATE"))
	if apiKey == "" || pythonTemplate == "" || terminalTemplate == "" {
		t.Fatal("E2B_API_KEY, E2B_PYTHON_TEMPLATE and E2B_TERMINAL_TEMPLATE are required")
	}
	client, err := e2b.NewClient(e2b.Config{
		APIKey:         apiKey,
		APIURL:         strings.TrimSpace(os.Getenv("E2B_API_URL")),
		Domain:         strings.TrimSpace(os.Getenv("E2B_DOMAIN")),
		RequestTimeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	backend := &recordingE2BBackend{e2bBackend: client}
	manager := newLiveTerminalManager(backend, terminalTemplate, 2)
	defer manager.Close()
	python := newPythonExecRunner(backend, pythonTemplate, 120)

	var verifiedResults atomic.Int32
	addr := workerbasetest.StartRegistry(t, func(stream workerbasetest.Stream) error {
		if _, _, err := workerbasetest.Handshake(stream, &registryv1.ConnectAck{
			SessionId:            "live-all-tools",
			HeartbeatIntervalSec: 1,
		}, true); err != nil {
			return err
		}
		for {
			frame, err := stream.Recv()
			if err != nil {
				return err
			}
			if frame.GetHeartbeat() != nil {
				if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
					return err
				}
				break
			}
		}
		deadline := time.Now().Add(90 * time.Second).UnixMilli()
		for _, dispatch := range []*registryv1.CommandDispatch{
			{
				CommandId:      "live-echo",
				Capability:     "echo",
				PayloadJson:    []byte(`{"message":"echo-dispatch-live"}`),
				DeadlineUnixMs: deadline,
			},
			{
				CommandId:      "live-python",
				Capability:     "pythonExec",
				PayloadJson:    []byte(`{"code":"print(\"python-dispatch-live\")"}`),
				DeadlineUnixMs: deadline,
			},
			{
				CommandId:      "live-terminal",
				Capability:     "terminalExec",
				PayloadJson:    []byte(`{"command":"printf 'resource-dispatch-live' > /tmp/onlyboxes-dispatch-live.txt; printf 'terminal-dispatch-live'"}`),
				DeadlineUnixMs: deadline,
			},
		} {
			if err := workerbasetest.SendDispatch(stream, dispatch); err != nil {
				return err
			}
		}

		seen := map[string]bool{}
		terminalSessionID := ""
		for len(seen) < 3 {
			frame, err := stream.Recv()
			if err != nil {
				return err
			}
			if frame.GetHeartbeat() != nil {
				if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
					return err
				}
				continue
			}
			result := frame.GetCommandResult()
			if result == nil || result.GetError() != nil {
				return workerbasetest.ErrInvalidArgument("tool failed: %#v", result)
			}
			switch result.GetCommandId() {
			case "live-echo":
				var decoded struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(result.GetPayloadJson(), &decoded) != nil || decoded.Message != "echo-dispatch-live" {
					return workerbasetest.ErrInvalidArgument("invalid echo result")
				}
			case "live-python":
				var decoded workerbase.PythonExecResult
				if json.Unmarshal(result.GetPayloadJson(), &decoded) != nil ||
					strings.TrimSpace(decoded.Output) != "python-dispatch-live" ||
					decoded.ExitCode != 0 {
					return workerbasetest.ErrInvalidArgument("invalid Python result")
				}
			case "live-terminal":
				var decoded workerbase.TerminalExecResult
				if json.Unmarshal(result.GetPayloadJson(), &decoded) != nil ||
					decoded.Stdout != "terminal-dispatch-live" ||
					decoded.SessionID == "" {
					return workerbasetest.ErrInvalidArgument("invalid terminal result")
				}
				terminalSessionID = decoded.SessionID
			default:
				return workerbasetest.ErrInvalidArgument("unknown command result")
			}
			seen[result.GetCommandId()] = true
		}
		if terminalSessionID == "" {
			return workerbasetest.ErrInvalidArgument("terminal session missing")
		}
		resourcePayload, _ := json.Marshal(workerbase.TerminalResourcePayload{
			SessionID: terminalSessionID,
			FilePath:  "/tmp/onlyboxes-dispatch-live.txt",
			Action:    workerbase.ActionRead,
		})
		if err := workerbasetest.SendDispatch(stream, &registryv1.CommandDispatch{
			CommandId:      "live-resource",
			Capability:     "terminalResource",
			PayloadJson:    resourcePayload,
			DeadlineUnixMs: deadline,
		}); err != nil {
			return err
		}
		for {
			frame, err := stream.Recv()
			if err != nil {
				return err
			}
			if frame.GetHeartbeat() != nil {
				if err := workerbasetest.SendHeartbeatAck(stream, 1); err != nil {
					return err
				}
				continue
			}
			result := frame.GetCommandResult()
			if result == nil {
				continue
			}
			if result.GetCommandId() != "live-resource" || result.GetError() != nil {
				return workerbasetest.ErrInvalidArgument("resource failed: %#v", result)
			}
			var decoded workerbase.TerminalResourceResult
			if json.Unmarshal(result.GetPayloadJson(), &decoded) != nil ||
				string(decoded.Blob) != "resource-dispatch-live" {
				return workerbasetest.ErrInvalidArgument("invalid resource result")
			}
			verifiedResults.Store(4)
			return workerbasetest.ErrFailedPrecondition("live capability contract complete")
		}
	})

	deps := sessionDeps{
		handlers: workerbase.TerminalHandlers{
			PythonExec:       python.Execute,
			TerminalExec:     manager.Execute,
			TerminalResource: manager.ResolveResource,
		},
		activeSessions: manager.ActiveSessionCount,
	}
	cfg := consoleTestConfig()
	cfg.ConsoleGRPCTarget = addr
	cfg.CallTimeout = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := workerbase.RunSession(ctx, cfg.BaseConfig, newSessionHooks(cfg, deps)); !workerbasetest.IsFailedPrecondition(err) {
		t.Fatalf("full worker session failed: %v", err)
	}
	if verifiedResults.Load() != 4 {
		t.Fatalf("expected four verified capability results, got %d", verifiedResults.Load())
	}
	manager.Close()
	if backend.killCount() != 2 {
		t.Fatalf("expected Python and terminal sandboxes to be cleaned up, kill_count=%d", backend.killCount())
	}
}
