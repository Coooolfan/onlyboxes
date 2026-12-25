package configsource

import (
	"encoding/json"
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

func TestLoadArrayOfTablesAndDatetimes(t *testing.T) {
	writeTOML(t, "TEST_CONFIG_FILE", `
created_at = 2025-01-02T03:04:05Z
precise_at = 2025-01-02T03:04:05.125+08:00
timestamps = [2025-01-02T03:04:05Z, 2025-01-03T04:05:06.5Z]

[meta]
updated_at = 2025-02-03T04:05:06Z

[[servers]]
name = "alpha"
started_at = 2025-03-04T05:06:07Z

  [[servers.endpoints]]
  host = "10.0.0.1"
  port = 8080

[[servers]]
name = "beta"
started_at = 2025-03-04T05:06:08.25Z
`)

	src := Load("TEST_", "TEST_CONFIG_FILE")

	if got := src.Get("TEST_CREATED_AT"); got != "2025-01-02T03:04:05Z" {
		t.Fatalf("unexpected top-level datetime: %q", got)
	}
	if got := src.Get("TEST_PRECISE_AT"); got != "2025-01-02T03:04:05.125+08:00" {
		t.Fatalf("unexpected top-level fractional datetime: %q", got)
	}
	if got := src.Get("TEST_META_UPDATED_AT"); got != "2025-02-03T04:05:06Z" {
		t.Fatalf("unexpected nested datetime: %q", got)
	}
	var meta map[string]string
	if err := json.Unmarshal([]byte(src.Get("TEST_META")), &meta); err != nil {
		t.Fatalf("unmarshal meta table: %v", err)
	}
	if meta["updated_at"] != "2025-02-03T04:05:06Z" {
		t.Fatalf("unexpected meta table datetime: %v", meta)
	}
	if got := src.Get("TEST_TIMESTAMPS"); got != `["2025-01-02T03:04:05Z","2025-01-03T04:05:06.5Z"]` {
		t.Fatalf("unexpected datetime array: %q", got)
	}

	rawServers := src.Get("TEST_SERVERS")
	if rawServers == "" {
		t.Fatal("expected [[servers]] array of tables to be encoded")
	}
	var servers []map[string]any
	if err := json.Unmarshal([]byte(rawServers), &servers); err != nil {
		t.Fatalf("unmarshal servers (%q): %v", rawServers, err)
	}
	wantServers := []map[string]any{
		{
			"name":       "alpha",
			"started_at": "2025-03-04T05:06:07Z",
			"endpoints": []any{
				map[string]any{"host": "10.0.0.1", "port": float64(8080)},
			},
		},
		{
			"name":       "beta",
			"started_at": "2025-03-04T05:06:08.25Z",
		},
	}
	if !reflect.DeepEqual(servers, wantServers) {
		t.Fatalf("unexpected servers:\nwant=%#v\ngot =%#v", wantServers, servers)
	}
}

func TestFlattenDeterministicKeyCollision(t *testing.T) {
	raw := map[string]any{
		"a_b": "flat-lower",
		"C_D": "flat-upper",
		"a": map[string]any{
			"b": "nested-a-b",
		},
		"c": map[string]any{
			"d": "nested-c-d",
		},
		"x_y": map[string]any{
			"z": "from-x_y",
		},
		"x": map[string]any{
			"y": map[string]any{
				"z": "from-x-y",
			},
		},
	}

	first := flatten(raw)
	if first["a_b"] != "flat-lower" {
		t.Fatalf("expected direct flat key a_b to win over nested [a].b, got %q", first["a_b"])
	}
	if first["c_d"] != "flat-upper" {
		t.Fatalf("expected direct flat key C_D to win over nested [c].d, got %q", first["c_d"])
	}
	if first["x_y_z"] != "from-x_y" {
		t.Fatalf("expected sorted nested table x_y to deterministically follow x, got %q", first["x_y_z"])
	}

	for i := 0; i < 100; i++ {
		got := flatten(raw)
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("flatten output is non-deterministic on iteration %d:\nwant=%v\ngot =%v", i, first, got)
		}
	}
}
