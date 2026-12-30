package runner

import (
	"math"
	"runtime"
	"testing"

	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
	"github.com/onlyboxes/onlyboxes/worker/worker-sys/internal/config"
)

func TestBuildHelloAddsHostPlatformLabels(t *testing.T) {
	cfg := config.Config{
		BaseConfig: workerbase.BaseConfig{
			WorkerID:     "worker-12345678",
			WorkerSecret: "secret",
			Labels: map[string]string{
				"region":  "cn",
				goosLabel: "configured-os",
				archLabel: "configured-arch",
			},
		},
	}

	hello, err := buildHello(cfg)
	if err != nil {
		t.Fatalf("build hello: %v", err)
	}

	labels := hello.GetLabels()
	if got := labels[goosLabel]; got != runtime.GOOS {
		t.Fatalf("expected %s label %q, got %q", goosLabel, runtime.GOOS, got)
	}
	if got := labels[archLabel]; got != runtime.GOARCH {
		t.Fatalf("expected %s label %q, got %q", archLabel, runtime.GOARCH, got)
	}
	if got := labels["region"]; got != "cn" {
		t.Fatalf("expected custom label to be preserved, got %q", got)
	}
	if cfg.Labels[goosLabel] != "configured-os" || cfg.Labels[archLabel] != "configured-arch" {
		t.Fatalf("build hello mutated configured labels: %#v", cfg.Labels)
	}
}

func TestBuildHelloClampsMaxInflightToProtocolInt32(t *testing.T) {
	if int64(math.MaxInt) <= workerbase.MaxProtocolInt32 {
		t.Skip("int cannot exceed MaxInt32 on this architecture")
	}
	overflow := int(workerbase.MaxProtocolInt32) + 1
	cfg := config.Config{
		BaseConfig: workerbase.BaseConfig{
			WorkerID:     "worker-12345678",
			WorkerSecret: "secret",
		},
		ComputerUseMaxInflight: overflow,
		ReadImageMaxInflight:   overflow,
	}
	hello, err := buildHello(cfg)
	if err != nil {
		t.Fatalf("build hello: %v", err)
	}
	for _, capDecl := range hello.GetCapabilities() {
		if capDecl.GetMaxInflight() != math.MaxInt32 {
			t.Fatalf("expected %s MaxInflight clamped to MaxInt32, got %d", capDecl.GetName(), capDecl.GetMaxInflight())
		}
	}
}
