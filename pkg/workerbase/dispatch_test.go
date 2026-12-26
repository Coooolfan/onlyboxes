package workerbase

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

func TestDispatchTerminalCommandEncodesAllStandardCapabilities(t *testing.T) {
	handlers := TerminalHandlers{
		PythonExec: func(_ context.Context, code string) (PythonExecResult, error) {
			if code != "print(1)" {
				t.Fatalf("unexpected Python code %q", code)
			}
			return PythonExecResult{Output: "1\n", ExitCode: 0}, nil
		},
		TerminalExec: func(_ context.Context, req TerminalExecPayload) (TerminalExecResult, error) {
			if req.Command != "pwd" || req.SessionID != "session-1" {
				t.Fatalf("unexpected terminal request: %#v", req)
			}
			return TerminalExecResult{
				SessionID:          req.SessionID,
				Stdout:             "/workspace\n",
				LeaseExpiresUnixMS: 1234,
			}, nil
		},
		TerminalLeaseRenew: func(_ context.Context, req TerminalLeaseRenewPayload) (TerminalLeaseRenewResult, error) {
			if req.SessionID != "session-1" || req.LeaseTTLSec != 300 {
				t.Fatalf("unexpected renewal request: %#v", req)
			}
			return TerminalLeaseRenewResult{SessionID: req.SessionID, LeaseExpiresUnixMS: 5678}, nil
		},
		TerminalResource: func(_ context.Context, req TerminalResourcePayload) (TerminalResourceResult, error) {
			if req.SessionID != "session-1" || req.FilePath != "/tmp/a.txt" || req.Action != "read" || req.Headers["x-amz-acl"] != "public-read" {
				t.Fatalf("unexpected resource request: %#v", req)
			}
			return TerminalResourceResult{
				SessionID: req.SessionID,
				FilePath:  req.FilePath,
				MIMEType:  "text/plain",
				SizeBytes: 1,
				Blob:      []byte("a"),
			}, nil
		},
	}

	tests := []struct {
		name       string
		capability string
		payload    string
		assert     func(*testing.T, []byte)
	}{
		{
			name:       "echo",
			capability: CapEcho,
			payload:    `{"message":"hello"}`,
			assert: func(t *testing.T, payload []byte) {
				if string(payload) != `{"message":"hello"}` {
					t.Fatalf("unexpected echo payload %s", payload)
				}
			},
		},
		{
			name:       "pythonExec",
			capability: CapPythonExecDeclared,
			payload:    `{"code":"print(1)"}`,
			assert: func(t *testing.T, payload []byte) {
				var result PythonExecResult
				if json.Unmarshal(payload, &result) != nil || result.Output != "1\n" || result.ExitCode != 0 {
					t.Fatalf("unexpected Python result %s", payload)
				}
			},
		},
		{
			name:       "terminalExec",
			capability: CapTerminalExecDeclared,
			payload:    `{"command":"pwd","session_id":"session-1"}`,
			assert: func(t *testing.T, payload []byte) {
				var result TerminalExecResult
				if json.Unmarshal(payload, &result) != nil || result.SessionID != "session-1" || result.Stdout != "/workspace\n" {
					t.Fatalf("unexpected terminal result %s", payload)
				}
			},
		},
		{
			name:       "terminalLeaseRenew",
			capability: CapTerminalLeaseRenewDeclared,
			payload:    `{"session_id":"session-1","lease_ttl_sec":300}`,
			assert: func(t *testing.T, payload []byte) {
				var result TerminalLeaseRenewResult
				if json.Unmarshal(payload, &result) != nil || result.SessionID != "session-1" || result.LeaseExpiresUnixMS != 5678 {
					t.Fatalf("unexpected renewal result %s", payload)
				}
			},
		},
		{
			name:       "terminalResource",
			capability: CapTerminalResourceDeclared,
			payload:    `{"session_id":"session-1","file_path":"/tmp/a.txt","action":"read","headers":{"x-amz-acl":"public-read"}}`,
			assert: func(t *testing.T, payload []byte) {
				var result TerminalResourceResult
				if json.Unmarshal(payload, &result) != nil || string(result.Blob) != "a" || result.MIMEType != "text/plain" {
					t.Fatalf("unexpected resource result %s", payload)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
				CommandId:   "command-" + tc.name,
				Capability:  tc.capability,
				PayloadJson: []byte(tc.payload),
			}, handlers, nil)
			result := req.GetCommandResult()
			if result == nil || result.GetError() != nil || result.GetCompletedUnixMs() == 0 {
				t.Fatalf("unexpected command result: %#v", result)
			}
			tc.assert(t, result.GetPayloadJson())
		})
	}
}

func TestDispatchTerminalCommandErrorsAndValidation(t *testing.T) {
	t.Run("unsupported_capability", func(t *testing.T) {
		req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:  "cmd-unsupported",
			Capability: "build",
		}, TerminalHandlers{}, nil)
		if code := req.GetCommandResult().GetError().GetCode(); code != "unsupported_capability" {
			t.Fatalf("expected unsupported_capability, got %q", code)
		}
	})

	t.Run("invalid_payloads", func(t *testing.T) {
		cases := []struct {
			capability string
			payload    string
		}{
			{CapPythonExecDeclared, `{"code":`},
			{CapPythonExecDeclared, `{}`},
			{CapPythonExecDeclared, `{"code":"   "}`},
			{CapTerminalExecDeclared, `{"command":"   "}`},
			{CapTerminalLeaseRenewDeclared, `{"session_id":"s1","lease_ttl_sec":0}`},
			{CapTerminalResourceDeclared, `{"session_id":"s1"}`},
			{CapTerminalResourceDeclared, `{"session_id":"s1","file_path":"/tmp/a","action":"export"}`},
		}
		for _, tc := range cases {
			req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
				CommandId:   "cmd-invalid",
				Capability:  tc.capability,
				PayloadJson: []byte(tc.payload),
			}, TerminalHandlers{}, nil)
			if code := req.GetCommandResult().GetError().GetCode(); code != CodeInvalidPayload {
				t.Fatalf("%s (%s): expected %s, got %q", tc.capability, tc.payload, CodeInvalidPayload, code)
			}
		}
	})

	t.Run("preserves_coded_errors", func(t *testing.T) {
		for _, tc := range []struct {
			code, msg string
		}{
			{CodeSessionNotFound, "session not found"},
			{CodeSessionCapacityExceeded, "terminal session capacity exceeded"},
		} {
			req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
				CommandId:   "cmd-coded",
				Capability:  CapTerminalExecDeclared,
				PayloadJson: []byte(`{"command":"pwd","session_id":"s1"}`),
			}, TerminalHandlers{
				TerminalExec: func(context.Context, TerminalExecPayload) (TerminalExecResult, error) {
					return TerminalExecResult{}, NewCodedError(tc.code, tc.msg)
				},
			}, nil)
			errObj := req.GetCommandResult().GetError()
			if errObj.GetCode() != tc.code || errObj.GetMessage() != tc.msg {
				t.Fatalf("unexpected error: %#v", errObj)
			}
		}
	})

	t.Run("python_non_zero_exit_and_execution_failed", func(t *testing.T) {
		req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-py-nonzero",
			Capability:  "pythonexec",
			PayloadJson: []byte(`{"code":"raise Exception()"}`),
		}, TerminalHandlers{
			PythonExec: func(context.Context, string) (PythonExecResult, error) {
				return PythonExecResult{Stderr: "Traceback...", ExitCode: 1}, nil
			},
		}, nil)
		if req.GetCommandResult().GetError() != nil {
			t.Fatalf("expected success payload for non-zero exit, got %#v", req.GetCommandResult().GetError())
		}
		var res PythonExecResult
		if err := json.Unmarshal(req.GetCommandResult().GetPayloadJson(), &res); err != nil || res.ExitCode != 1 || res.Stderr != "Traceback..." {
			t.Fatalf("unexpected non-zero result: %#v err=%v", res, err)
		}

		failReq := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-py-err",
			Capability:  CapPythonExecDeclared,
			PayloadJson: []byte(`{"code":"print(1)"}`),
		}, TerminalHandlers{
			PythonExec: func(context.Context, string) (PythonExecResult, error) {
				return PythonExecResult{}, errors.New("backend unavailable")
			},
		}, nil)
		if code := failReq.GetCommandResult().GetError().GetCode(); code != "execution_failed" {
			t.Fatalf("expected execution_failed, got %q", code)
		}
	})

	t.Run("expired_dispatch_and_deadline_exceeded", func(t *testing.T) {
		called := false
		expiredReq := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:      "expired",
			Capability:     CapTerminalExecDeclared,
			PayloadJson:    []byte(`{"command":"pwd"}`),
			DeadlineUnixMs: time.Now().Add(-time.Second).UnixMilli(),
		}, TerminalHandlers{
			TerminalExec: func(context.Context, TerminalExecPayload) (TerminalExecResult, error) {
				called = true
				return TerminalExecResult{}, nil
			},
		}, nil)
		if called {
			t.Fatal("expired dispatch invoked handler")
		}
		if code := expiredReq.GetCommandResult().GetError().GetCode(); code != "deadline_exceeded" {
			t.Fatalf("expected deadline_exceeded, got %q", code)
		}

		timeoutReq := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:      "timeout",
			Capability:     CapPythonExecDeclared,
			PayloadJson:    []byte(`{"code":"import time; time.sleep(10)"}`),
			DeadlineUnixMs: time.Now().Add(30 * time.Millisecond).UnixMilli(),
		}, TerminalHandlers{
			PythonExec: func(ctx context.Context, _ string) (PythonExecResult, error) {
				<-ctx.Done()
				return PythonExecResult{}, ctx.Err()
			},
		}, nil)
		if code := timeoutReq.GetCommandResult().GetError().GetCode(); code != "deadline_exceeded" {
			t.Fatalf("expected deadline_exceeded, got %q", code)
		}
	})

	t.Run("resource_domain_error", func(t *testing.T) {
		req := DispatchTerminalCommand(context.Background(), &registryv1.CommandDispatch{
			CommandId:   "cmd-res-err",
			Capability:  CapTerminalResourceDeclared,
			PayloadJson: []byte(`{"session_id":"s1","file_path":"missing.txt"}`),
		}, TerminalHandlers{
			TerminalResource: func(context.Context, TerminalResourcePayload) (TerminalResourceResult, error) {
				return TerminalResourceResult{}, NewCodedError(CodeFileNotFound, "file not found")
			},
		}, nil)
		if code := req.GetCommandResult().GetError().GetCode(); code != CodeFileNotFound {
			t.Fatalf("expected %s, got %q", CodeFileNotFound, code)
		}
	})
}
