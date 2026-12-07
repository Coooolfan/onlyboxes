package volumeproto

import (
	"strings"
	"testing"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

func TestNormalizeConfigAndHelpers(t *testing.T) {
	if IsValidKey("short") || IsValidKey(strings.Repeat("A", 64)) || !IsValidKey(strings.Repeat("a0", 32)) {
		t.Fatal("unexpected volume key validation result")
	}

	cfg, err := NormalizeConfig(&registryv1.PersistentVolumeConfig{
		Endpoint:        "http://storage.example",
		Bucket:          "volumes",
		AccessKeyId:     "ak",
		SecretAccessKey: "sk",
		Size:            "64m",
		Region:          "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GetEndpoint() != "http://storage.example/" || cfg.GetSize() != "64M" || cfg.GetPrefix() != "onlyboxes" {
		t.Fatalf("unexpected normalized config: %+v", cfg)
	}
	id1 := BackendID(cfg)
	cfg.Prefix = "sandbox/prod"
	if BackendID(cfg) == id1 {
		t.Fatal("backend identity did not reflect prefix change")
	}
	if got := ObjectPrefix(cfg.GetPrefix(), "abc"); got != "sandbox/prod/abc/" {
		t.Fatalf("ObjectPrefix = %q", got)
	}
	if _, err := NormalizeConfig(&registryv1.PersistentVolumeConfig{
		Endpoint:        "http://storage.example",
		Bucket:          "volumes",
		AccessKeyId:     "ak",
		SecretAccessKey: "sk",
		Size:            "64K",
	}); err == nil {
		t.Fatal("expected 64K volume size to be rejected")
	}
	if _, err := NormalizeConfig(&registryv1.PersistentVolumeConfig{
		Endpoint:        "http://storage.example",
		Bucket:          "volumes",
		AccessKeyId:     "ak",
		SecretAccessKey: "sk",
		Size:            "128K",
	}); err != nil {
		t.Fatalf("expected 128K volume size to be accepted: %v", err)
	}
}
