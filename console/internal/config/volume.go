package config

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

type volumeConfig struct {
	endpoint, bucket, ak, sk, size, region, prefix string
}

var volumePrefixSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

var volumeSizePattern = regexp.MustCompile(`(?i)^[1-9][0-9]*[KMGTPE]$`)

func loadVolumeConfig(src source) volumeConfig {
	get := func(name string) string { return strings.TrimSpace(src.get("CONSOLE_VOLUME_" + name)) }
	return volumeConfig{
		endpoint: get("ENDPOINT"), bucket: get("BUCKET_NAME"), ak: get("AK"),
		sk: get("SK"), size: get("SIZE"), region: get("REGION"), prefix: get("PREFIX"),
	}
}

// PersistentVolumeConfig returns nil when deployment-level volume storage is disabled.
func (c Config) PersistentVolumeConfig() (*registryv1.PersistentVolumeConfig, error) {
	v := c.volume
	if v == (volumeConfig{}) {
		return nil, nil
	}
	if v.endpoint == "" || v.bucket == "" || v.ak == "" || v.sk == "" || v.size == "" {
		return nil, errors.New("volume storage requires CONSOLE_VOLUME_ENDPOINT, CONSOLE_VOLUME_BUCKET_NAME, CONSOLE_VOLUME_AK, CONSOLE_VOLUME_SK and CONSOLE_VOLUME_SIZE")
	}
	for _, field := range []string{v.endpoint, v.bucket, v.ak, v.sk, v.region} {
		if strings.ContainsAny(field, "\r\n") {
			return nil, errors.New("volume configuration values must be single lines")
		}
	}
	endpoint, err := url.Parse(v.endpoint)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || endpoint.ForceQuery {
		return nil, errors.New("CONSOLE_VOLUME_ENDPOINT must be an HTTP or HTTPS base URL")
	}
	if strings.ContainsAny(v.bucket, "/\\") || strings.Contains(v.ak, ":") {
		return nil, errors.New("invalid volume bucket or access key ID")
	}
	if !volumeSizePattern.MatchString(v.size) {
		return nil, errors.New("CONSOLE_VOLUME_SIZE must be a positive number with a K, M, G, T, P or E suffix")
	}
	size := strings.ToUpper(v.size)
	count, err := strconv.ParseUint(size[:len(size)-1], 10, 63)
	shift := 10 * (strings.IndexByte("KMGTPE", size[len(size)-1]) + 1)
	if err != nil || count > uint64((1<<63-1)>>shift) || count<<shift < 64*1024 || (count<<shift)%(64*1024) != 0 {
		return nil, errors.New("CONSOLE_VOLUME_SIZE must be a multiple of 64 KiB within the supported range")
	}

	prefix := "onlyboxes"
	if v.prefix != "" {
		prefix = strings.TrimSuffix(v.prefix, "/")
		for _, segment := range strings.Split(prefix, "/") {
			if !volumePrefixSegmentPattern.MatchString(segment) || segment == "." || segment == ".." {
				return nil, errors.New("CONSOLE_VOLUME_PREFIX must contain non-empty path segments with only letters, digits, '.', '_' or '-'")
			}
		}
	}

	return &registryv1.PersistentVolumeConfig{
		Endpoint: strings.TrimRight(v.endpoint, "/") + "/", Bucket: v.bucket,
		AccessKeyId: v.ak, SecretAccessKey: v.sk, Size: size, Region: v.region, Prefix: prefix,
	}, nil
}
