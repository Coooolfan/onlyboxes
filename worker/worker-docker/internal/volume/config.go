package volume

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Endpoint        string `json:"endpoint"`
	Bucket          string `json:"bucket"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	Size            string `json:"size"`
	Region          string `json:"region"`
	Prefix          string `json:"prefix"`
}

func (cfg Config) validate() error {
	if cfg.Endpoint == "" || cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" || cfg.Size == "" || cfg.Prefix == "" || strings.Contains(cfg.AccessKeyID, ":") {
		return errors.New("incomplete persistent volume configuration")
	}
	for _, value := range []string{cfg.Endpoint, cfg.Bucket, cfg.Size, cfg.Prefix, cfg.Region, cfg.AccessKeyID, cfg.SecretAccessKey} {
		if strings.ContainsAny(value, "\r\n") {
			return errors.New("persistent volume configuration values must be single lines")
		}
	}

	return nil
}

// InstallConfig writes an immutable snapshot for the existing storage tools.
// A storage supervisor may still be starting with the previous snapshot.
func InstallConfig(cfg Config) (string, error) {
	if !Supported() {
		return "", errors.New("persistent volumes require a Linux amd64 or arm64 Worker")
	}
	if err := cfg.validate(); err != nil {
		return "", err
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	parent := "/run/onlyboxes/volume-config"
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("volume configuration directory must be private")
	}
	dest := filepath.Join(parent, fmt.Sprintf("%x", sha256.Sum256(data)))
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}

	tmp, err := os.MkdirTemp(parent, ".config-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := os.WriteFile(filepath.Join(tmp, "settings.json"), data, 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tmp, "access"), []byte(cfg.AccessKeyID+":"+cfg.SecretAccessKey+"\n"), 0600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		if _, statErr := os.Stat(dest); statErr != nil {
			return "", err
		}
	}
	return dest, nil
}

func readConfig(dir string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	return cfg, cfg.validate()
}

func volumeObjectPrefix(prefix, key string) string {
	return prefix + "/" + key + "/"
}
