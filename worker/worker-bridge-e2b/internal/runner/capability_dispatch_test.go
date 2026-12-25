package runner

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

func TestAllCapabilityDispatchersEncodeResults(t *testing.T) {
	originalPython := runPythonExec
	originalTerminal := runTerminalExec
	originalRenew := runTerminalLeaseRenew
	originalResource := runTerminalResource
	originalProxy := runTerminalProxy
	t.Cleanup(func() {
		runPythonExec = originalPython
		runTerminalExec = originalTerminal
		runTerminalLeaseRenew = originalRenew
		runTerminalResource = originalResource
		runTerminalProxy = originalProxy
	})
	runPythonExec = func(_ context.Context, code string) (pythonExecRunResult, error) {
		if code != "print(1)" {
			t.Fatalf("unexpected Python code %q", code)
		}
		return pythonExecRunResult{Output: "1\n", ExitCode: 0}, nil
	}
	runTerminalExec = func(_ context.Context, req terminalExecRequest) (terminalExecRunResult, error) {
		if req.Command != "pwd" || req.SessionID != "session-1" {
			t.Fatalf("unexpected terminal request: %#v", req)
		}
		return terminalExecRunResult{
			SessionID:          req.SessionID,
			Stdout:             "/workspace\n",
			LeaseExpiresUnixMS: 1234,
		}, nil
	}
	runTerminalLeaseRenew = func(_ context.Context, req terminalLeaseRenewPayload) (terminalLeaseRenewResult, error) {
		if req.SessionID != "session-1" || req.LeaseTTLSec != 300 {
			t.Fatalf("unexpected renewal request: %#v", req)
		}
		return terminalLeaseRenewResult{SessionID: req.SessionID, LeaseExpiresUnixMS: 5678}, nil
	}
	runTerminalResource = func(_ context.Context, req terminalResourceRequest) (terminalResourceRunResult, error) {
		if req.SessionID != "session-1" || req.FilePath != "/tmp/a.txt" || req.Action != "read" {
			t.Fatalf("unexpected resource request: %#v", req)
		}
		return terminalResourceRunResult{
			SessionID: req.SessionID,
			FilePath:  req.FilePath,
			MIMEType:  "text/plain",
			SizeBytes: 1,
			Blob:      []byte("a"),
		}, nil
	}
	runTerminalProxy = func(_ context.Context, sessionID string, port int, _ time.Time) (terminalProxyRunResult, error) {
		if sessionID != "session-1" || port != 8080 {
			t.Fatalf("unexpected proxy request: session=%q port=%d", sessionID, port)
		}
		return terminalProxyRunResult{URL: "https://8080-sandbox.e2b.app", TrafficToken: "traffic-secret"}, nil
	}

	tests := []struct {
		name       string
		capability string
		payload    string
		assert     func(*testing.T, []byte)
	}{
		{
			name:       "echo",
			capability: "echo",
			payload:    `{"message":"hello"}`,
			assert: func(t *testing.T, payload []byte) {
				if string(payload) != `{"message":"hello"}` {
					t.Fatalf("unexpected echo payload %s", payload)
				}
			},
		},
		{
			name:       "pythonExec",
			capability: "pythonExec",
			payload:    `{"code":"print(1)"}`,
			assert: func(t *testing.T, payload []byte) {
				var result pythonExecRunResult
				if json.Unmarshal(payload, &result) != nil || result.Output != "1\n" || result.ExitCode != 0 {
					t.Fatalf("unexpected Python result %s", payload)
				}
			},
		},
		{
			name:       "terminalExec",
			capability: "terminalExec",
			payload:    `{"command":"pwd","session_id":"session-1"}`,
			assert: func(t *testing.T, payload []byte) {
				var result terminalExecRunResult
				if json.Unmarshal(payload, &result) != nil || result.SessionID != "session-1" || result.Stdout != "/workspace\n" {
					t.Fatalf("unexpected terminal result %s", payload)
				}
			},
		},
		{
			name:       "terminalLeaseRenew",
			capability: "terminalLeaseRenew",
			payload:    `{"session_id":"session-1","lease_ttl_sec":300}`,
			assert: func(t *testing.T, payload []byte) {
				var result terminalLeaseRenewResult
				if json.Unmarshal(payload, &result) != nil || result.SessionID != "session-1" || result.LeaseExpiresUnixMS != 5678 {
					t.Fatalf("unexpected renewal result %s", payload)
				}
			},
		},
		{
			name:       "terminalResource",
			capability: "terminalResource",
			payload:    `{"session_id":"session-1","file_path":"/tmp/a.txt","action":"read"}`,
			assert: func(t *testing.T, payload []byte) {
				var result terminalResourceRunResult
				if json.Unmarshal(payload, &result) != nil || string(result.Blob) != "a" || result.MIMEType != "text/plain" {
					t.Fatalf("unexpected resource result %s", payload)
				}
			},
		},
		{
			name:       "terminalProxy",
			capability: "terminalProxy",
			payload:    `{"session_id":"session-1","port":8080}`,
			assert: func(t *testing.T, payload []byte) {
				var result terminalProxyRunResult
				if json.Unmarshal(payload, &result) != nil || result.URL != "https://8080-sandbox.e2b.app" || result.TrafficToken != "traffic-secret" {
					t.Fatalf("unexpected proxy result %s", payload)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			request := buildCommandResultWithContext(context.Background(), &registryv1.CommandDispatch{
				CommandId:   "command-" + tc.name,
				Capability:  tc.capability,
				PayloadJson: []byte(tc.payload),
			})
			result := request.GetCommandResult()
			if result == nil || result.GetError() != nil || result.GetCompletedUnixMs() == 0 {
				t.Fatalf("unexpected command result: %#v", result)
			}
			tc.assert(t, result.GetPayloadJson())
		})
	}
}

func TestTerminalCapacityErrorPreservedInCommandResult(t *testing.T) {
	originalTerminal := runTerminalExec
	t.Cleanup(func() { runTerminalExec = originalTerminal })
	runTerminalExec = func(context.Context, terminalExecRequest) (terminalExecRunResult, error) {
		return terminalExecRunResult{}, newTerminalExecError(
			terminalExecCodeSessionCapacityExceeded,
			terminalExecCapacityMessage,
		)
	}

	request := buildCommandResultWithContext(context.Background(), &registryv1.CommandDispatch{
		CommandId:   "capacity",
		Capability:  "terminalExec",
		PayloadJson: []byte(`{"command":"pwd","session_id":"new","create_if_missing":true}`),
	})
	errorResult := request.GetCommandResult().GetError()
	if errorResult.GetCode() != terminalExecCodeSessionCapacityExceeded || errorResult.GetMessage() != terminalExecCapacityMessage {
		t.Fatalf("unexpected command error: %#v", errorResult)
	}
}

func TestExpiredDispatchDoesNotInvokeTool(t *testing.T) {
	originalTerminal := runTerminalExec
	t.Cleanup(func() { runTerminalExec = originalTerminal })
	called := false
	runTerminalExec = func(context.Context, terminalExecRequest) (terminalExecRunResult, error) {
		called = true
		return terminalExecRunResult{}, nil
	}
	request := buildCommandResultWithContext(context.Background(), &registryv1.CommandDispatch{
		CommandId:      "expired",
		Capability:     "terminalExec",
		PayloadJson:    []byte(`{"command":"pwd"}`),
		DeadlineUnixMs: time.Now().Add(-time.Second).UnixMilli(),
	})
	if called {
		t.Fatal("expired dispatch invoked the tool")
	}
	if code := request.GetCommandResult().GetError().GetCode(); code != "deadline_exceeded" {
		t.Fatalf("unexpected error code %q", code)
	}
}

func TestCommandDispatchSummaryForLogSupportsTerminalProxy(t *testing.T) {
	got := commandDispatchSummaryForLog("terminalProxy", []byte(`{"session_id":"sess-1","port":8080}`))
	want := "session_id_present=true port=8080"
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	if invalid := commandDispatchSummaryForLog("terminalProxy", []byte(`not-json`)); invalid != "payload_len=8 summary=parse_failed" {
		t.Fatalf("expected parse_failed summary for invalid payload, got %q", invalid)
	}
}
