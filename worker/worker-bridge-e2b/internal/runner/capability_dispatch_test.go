package runner

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestDispatchCommandSupportsTerminalProxy(t *testing.T) {
	request := dispatchCommand(context.Background(), &registryv1.CommandDispatch{
		CommandId:   "command-proxy",
		Capability:  terminalProxyCapabilityDeclared,
		PayloadJson: []byte(`{"session_id":"session-1","port":8080}`),
	}, workerbase.TerminalHandlers{}, func(_ context.Context, sessionID string, port int, _ time.Time) (terminalProxyRunResult, error) {
		if sessionID != "session-1" || port != 8080 {
			t.Fatalf("unexpected proxy request: session=%q port=%d", sessionID, port)
		}
		return terminalProxyRunResult{URL: "https://8080-sandbox.e2b.app", TrafficToken: "traffic-secret"}, nil
	})
	result := request.GetCommandResult()
	if result == nil || result.GetError() != nil || result.GetCompletedUnixMs() == 0 {
		t.Fatalf("unexpected command result: %#v", result)
	}
	var decoded terminalProxyRunResult
	if json.Unmarshal(result.GetPayloadJson(), &decoded) != nil ||
		decoded.URL != "https://8080-sandbox.e2b.app" ||
		decoded.TrafficToken != "traffic-secret" {
		t.Fatalf("unexpected proxy result %s", result.GetPayloadJson())
	}

	invalid := dispatchCommand(context.Background(), &registryv1.CommandDispatch{
		CommandId:   "command-proxy-invalid",
		Capability:  terminalProxyCapabilityDeclared,
		PayloadJson: []byte(`{"session_id":"session-1","port":0}`),
	}, workerbase.TerminalHandlers{}, nil)
	if code := invalid.GetCommandResult().GetError().GetCode(); code != workerbase.CodeInvalidPayload {
		t.Fatalf("expected invalid_payload, got %q", code)
	}
}

func TestTerminalProxyDispatchSummary(t *testing.T) {
	got := workerbase.TerminalCommandDispatchSummary(terminalProxyCapabilityDeclared, []byte(`{"session_id":"sess-1","port":8080}`), terminalProxyDispatchSummary)
	want := "session_id_present=true port=8080"
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
	if invalid := workerbase.TerminalCommandDispatchSummary(terminalProxyCapabilityDeclared, []byte(`not-json`), terminalProxyDispatchSummary); invalid != "payload_len=8 summary=parse_failed" {
		t.Fatalf("expected parse_failed summary for invalid payload, got %q", invalid)
	}
}
