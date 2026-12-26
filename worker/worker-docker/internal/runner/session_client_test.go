package runner

import (
	"testing"

	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestVolumeDispatchSummary(t *testing.T) {
	t.Parallel()
	if got := workerbase.TerminalCommandDispatchSummary(volumeproto.CapabilityNormalized, []byte(`{"operation":"delete"}`), volumeDispatchSummary); got != `operation="delete"` {
		t.Fatalf("unexpected volume summary: %q", got)
	}
	if got := workerbase.TerminalCommandDispatchSummary(volumeproto.CapabilityNormalized, []byte("bad-json"), volumeDispatchSummary); got != "payload_len=8 summary=parse_failed" {
		t.Fatalf("unexpected parse_failed summary: %q", got)
	}
}
