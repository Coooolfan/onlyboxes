package configsource

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeTOML(t *testing.T, envKey, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), DefaultFileName)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	t.Setenv(envKey, path)
	return path
}

func TestLoadPrecedenceAndEncoding(t *testing.T) {
	path := writeTOML(t, "TEST_CONFIG_FILE", `
addr = ":9000"
enabled = true
count = 7
items = ["a", "b"]
ports = [8091, 8092]
secret = "from-file"

[labels]
region = "cn"
desc = "gpu,shared"

[nested.child]
key = "val"
`)
	t.Setenv("TEST_ADDR", ":9100")
	t.Setenv("TEST_SECRET", "")
	t.Setenv("ALIAS_TOKEN", "from-alias")

	src := Load("TEST_", "TEST_CONFIG_FILE")
	if src.Path() != path {
		t.Fatalf("expected path %q, got %q", path, src.Path())
	}
	if got := src.StringValue("TEST_ADDR", ":8080"); got != ":9100" {
		t.Fatalf("expected env override, got %q", got)
	}
	if v, ok := src.Lookup("TEST_SECRET"); !ok || v != "" {
		t.Fatalf("expected empty env to override file, got (%q, %t)", v, ok)
	}
	if !src.BoolValue("TEST_ENABLED", false) {
		t.Fatal("expected enabled=true")
	}
	if got := src.PositiveInt("TEST_COUNT", 1); got != 7 {
		t.Fatalf("expected count 7, got %d", got)
	}
	if got := src.Get("TEST_NESTED_CHILD_KEY"); got != "val" {
		t.Fatalf("expected flattened nested key, got %q", got)
	}
	if got := src.GetWithEnvAliases("TEST_TOKEN", "ALIAS_TOKEN"); got != "from-alias" {
		t.Fatalf("expected alias value, got %q", got)
	}
	if got := ParseUniqueJSONStringList(src.Get("TEST_ITEMS")); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("unexpected items %v", got)
	}
	if got := src.Get("TEST_PORTS"); got != "[8091,8092]" {
		t.Fatalf("expected native JSON integer array [8091,8092], got %q", got)
	}
	wantLabels := map[string]string{"region": "cn", "desc": "gpu,shared"}
	if got := ParseLabels(src.Get("TEST_LABELS")); !reflect.DeepEqual(got, wantLabels) {
		t.Fatalf("unexpected labels: want=%v got=%v", wantLabels, got)
	}
}

func TestParsers(t *testing.T) {
	if got := ParseLabels("   "); len(got) != 0 {
		t.Fatalf("expected empty labels, got %v", got)
	}
	raw := "region=cn, invalid,owner = team-a,=bad, name = value with spaces ,empty=,k=v=extra, ,repeated=old,repeated=new"
	want := map[string]string{
		"region": "cn", "owner": "team-a", "name": "value with spaces",
		"empty": "", "k": "v=extra", "repeated": "new",
	}
	if got := ParseLabels(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected labels: want=%v got=%v", want, got)
	}
	if got := ParseUniqueJSONStringList(`[" echo ","time","","echo"]`); !reflect.DeepEqual(got, []string{"echo", "time"}) {
		t.Fatalf("unexpected unique json list: %v", got)
	}
	if got := ParseUniqueJSONStringList(`{"not":"array"}`); len(got) != 0 {
		t.Fatalf("expected empty list for non-array, got %v", got)
	}
	if got := DefaultCallTimeoutSec(5, 5); got != 13 {
		t.Fatalf("expected 13, got %d", got)
	}
	if got := DefaultCallTimeoutSec(7, 5); got != 18 {
		t.Fatalf("expected 18, got %d", got)
	}
}
