package config

import "testing"

func TestPersistentVolumeConfigUsesDedicatedSettings(t *testing.T) {
	t.Setenv("CONSOLE_CONFIG_FILE", "")
	for _, suffix := range []string{"ENDPOINT", "BUCKET_NAME", "AK", "SK", "SIZE", "REGION", "PREFIX"} {
		t.Setenv("CONSOLE_VOLUME_"+suffix, "")
	}
	t.Setenv("CONSOLE_EXPORT_FILE_ENDPOINT", "https://exports.example/")
	if cfg, err := Load().PersistentVolumeConfig(); err != nil || cfg != nil {
		t.Fatal("file export settings enabled persistent volume storage")
	}

	t.Setenv("CONSOLE_VOLUME_ENDPOINT", "http://storage.example")
	if _, err := Load().PersistentVolumeConfig(); err == nil {
		t.Fatal("partial persistent storage settings were accepted")
	}

	t.Setenv("CONSOLE_VOLUME_BUCKET_NAME", "volumes")
	t.Setenv("CONSOLE_VOLUME_AK", "volume-key")
	t.Setenv("CONSOLE_VOLUME_SK", "volume-secret")
	t.Setenv("CONSOLE_VOLUME_SIZE", "64m")
	t.Setenv("CONSOLE_VOLUME_REGION", "us-east-1")
	cfg, err := Load().PersistentVolumeConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GetEndpoint() != "http://storage.example/" || cfg.GetBucket() != "volumes" ||
		cfg.GetSize() != "64M" || cfg.GetRegion() != "us-east-1" || cfg.GetPrefix() != "onlyboxes" {
		t.Fatal("persistent volume configuration was not normalized")
	}

	t.Setenv("CONSOLE_VOLUME_PREFIX", "sandbox/prod/")
	cfg, err = Load().PersistentVolumeConfig()
	if err != nil || cfg.GetPrefix() != "sandbox/prod" {
		t.Fatalf("custom volume prefix = %q, error = %v", cfg.GetPrefix(), err)
	}

	for _, prefix := range []string{"/absolute", "sandbox//prod", "sandbox/../prod", "sandbox prod"} {
		t.Setenv("CONSOLE_VOLUME_PREFIX", prefix)
		if _, err := Load().PersistentVolumeConfig(); err == nil {
			t.Errorf("accepted invalid volume prefix %q", prefix)
		}
	}
}
