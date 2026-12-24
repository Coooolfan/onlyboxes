package runner

import (
	"testing"

	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

func TestCommandDispatchSummaryForLogVolumeCapability(t *testing.T) {
	t.Parallel()
	if got := commandDispatchSummaryForLog(volumeproto.CapabilityNormalized, []byte(`{"operation":"delete"}`)); got != `operation="delete"` {
		t.Fatalf("unexpected volume summary: %q", got)
	}
	if got := commandDispatchSummaryForLog(volumeproto.CapabilityNormalized, []byte("bad-json")); got != "payload_len=8 summary=parse_failed" {
		t.Fatalf("unexpected parse_failed summary: %q", got)
	}
}
