package config

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/onlyboxes/onlyboxes/pkg/configsource"
	"github.com/onlyboxes/onlyboxes/pkg/workerbase"
)

func TestLoadComputerUseAndReadImageConfig(t *testing.T) {
	t.Setenv("WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES", "2048")
	t.Setenv("WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE", "  PREFIX ")
	t.Setenv("WORKER_COMPUTER_USE_COMMAND_WHITELIST", `[" echo ","time","","echo"]`)
	t.Setenv("WORKER_READ_IMAGE_ALLOWED_PATHS", `[" /data/images ","/tmp/a.png","","/tmp/a.png"]`)

	cfg := Load()
	if cfg.ComputerUseOutputLimitByte != 2048 {
		t.Fatalf("expected output limit 2048, got %d", cfg.ComputerUseOutputLimitByte)
	}
	if cfg.ComputerUseWhitelistMode != "prefix" {
		t.Fatalf("expected whitelist mode prefix, got %q", cfg.ComputerUseWhitelistMode)
	}
	if want := []string{"echo", "time"}; !reflect.DeepEqual(cfg.ComputerUseWhitelist, want) {
		t.Fatalf("unexpected whitelist: want=%v got=%v", want, cfg.ComputerUseWhitelist)
	}
	if want := []string{"/data/images", "/tmp/a.png"}; !reflect.DeepEqual(cfg.ReadImageAllowedPaths, want) {
		t.Fatalf("unexpected readImage allowed paths: want=%v got=%v", want, cfg.ReadImageAllowedPaths)
	}
}

func TestLoadFallsBackOnInvalidSysConfig(t *testing.T) {
	t.Setenv("WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE", "bad_mode")
	t.Setenv("WORKER_COMPUTER_USE_COMMAND_WHITELIST", `{"not":"array"}`)
	t.Setenv("WORKER_READ_IMAGE_ALLOWED_PATHS", `{"not":"array"}`)

	cfg := Load()
	if cfg.ComputerUseWhitelistMode != "exact" {
		t.Fatalf("expected fallback whitelist mode exact, got %q", cfg.ComputerUseWhitelistMode)
	}
	if len(cfg.ComputerUseWhitelist) != 0 || len(cfg.ReadImageAllowedPaths) != 0 {
		t.Fatalf("expected empty slices on invalid JSON, got %v / %v", cfg.ComputerUseWhitelist, cfg.ReadImageAllowedPaths)
	}
}

func TestLoadReadsSysConfigFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), configsource.DefaultFileName)
	content := `
computer_use_output_limit_bytes = 4096
computer_use_command_whitelist_mode = "prefix"
computer_use_command_whitelist = ["ls", "cat"]
read_image_allowed_paths = ["/tmp"]
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	t.Setenv(workerbase.WorkerConfigFileEnvKey, path)

	cfg := Load()
	if cfg.ConfigFile != path || cfg.ComputerUseOutputLimitByte != 4096 || cfg.ComputerUseWhitelistMode != computerUseWhitelistModePrefix {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.ComputerUseWhitelist, []string{"ls", "cat"}) || !reflect.DeepEqual(cfg.ReadImageAllowedPaths, []string{"/tmp"}) {
		t.Fatalf("unexpected lists: %v / %v", cfg.ComputerUseWhitelist, cfg.ReadImageAllowedPaths)
	}
}

func TestLoadBoundsMaxInflightToProtocolInt32(t *testing.T) {
	maxStr := strconv.FormatInt(workerbase.MaxProtocolInt32, 10)
	t.Setenv("WORKER_COMPUTER_USE_MAX_INFLIGHT", maxStr)
	t.Setenv("WORKER_READ_IMAGE_MAX_INFLIGHT", maxStr)
	cfg := Load()
	if cfg.ComputerUseMaxInflight != math.MaxInt32 || cfg.ReadImageMaxInflight != math.MaxInt32 {
		t.Fatalf("expected MaxInt32 to be accepted, got %d / %d", cfg.ComputerUseMaxInflight, cfg.ReadImageMaxInflight)
	}

	overflowStr := strconv.FormatInt(workerbase.MaxProtocolInt32+1, 10)
	t.Setenv("WORKER_COMPUTER_USE_MAX_INFLIGHT", overflowStr)
	t.Setenv("WORKER_READ_IMAGE_MAX_INFLIGHT", overflowStr)
	cfg = Load()
	if cfg.ComputerUseMaxInflight != defaultMaxInflight || cfg.ReadImageMaxInflight != defaultMaxInflight {
		t.Fatalf("expected values > MaxInt32 to fall back to default %d, got %d / %d", defaultMaxInflight, cfg.ComputerUseMaxInflight, cfg.ReadImageMaxInflight)
	}
}
