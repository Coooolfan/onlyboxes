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

const defaultVolumePrefix = "onlyboxes"

type Config struct {
	Endpoint        string `json:"endpoint"`
	Bucket          string `json:"bucket"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	Size            string `json:"size"`
	Region          string `json:"region"`
	Prefix          string `json:"prefix"`
}

// InstallConfig writes an immutable snapshot for the existing storage tools.
// A storage supervisor may still be starting with the previous snapshot.
func InstallConfig(cfg Config) (string, error) {
	if !Supported() {
		return "", errors.New("persistent volumes require a Linux amd64 or arm64 Worker")
	}
	if cfg.Endpoint == "" || cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" || cfg.Size == "" || strings.Contains(cfg.AccessKeyID, ":") {
		return "", errors.New("incomplete persistent volume configuration")
	}
	if cfg.Prefix == "" {
		cfg.Prefix = defaultVolumePrefix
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
	files := map[string]string{
		"endpoint": cfg.Endpoint, "bucket": cfg.Bucket, "size": cfg.Size, "prefix": cfg.Prefix,
		"access": cfg.AccessKeyID + ":" + cfg.SecretAccessKey,
	}
	if cfg.Region != "" {
		files["region"] = cfg.Region
	}
	for name, value := range files {
		if strings.ContainsAny(value, "\r\n") {
			return "", errors.New("persistent volume configuration values must be single lines")
		}
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(value+"\n"), 0600); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		if _, statErr := os.Stat(dest); statErr != nil {
			return "", err
		}
	}
	return dest, nil
}

// The prefix file may be absent in older runtime snapshots and test fixtures.
func readVolumePrefix(config string) (string, error) {
	b, err := os.ReadFile(filepath.Join(config, "prefix"))
	if os.IsNotExist(err) {
		return defaultVolumePrefix, nil
	}
	if err != nil {
		return "", err
	}
	prefix := strings.TrimSpace(string(b))
	if prefix == "" {
		return "", errors.New("empty volume prefix")
	}
	return prefix, nil
}

func volumeObjectPrefix(prefix, key string) string {
	return prefix + "/" + key + "/"
}
