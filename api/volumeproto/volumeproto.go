package volumeproto

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
)

const (
	Capability           = "volumeLifecycle"
	CapabilityNormalized = "volumelifecycle"

	OpCreate = "create"
	OpCheck  = "check"
	OpDelete = "delete"

	CodeInUse           = "volume_in_use"
	CodeNoNBDDevice     = "volume_no_nbd_device"
	CodeUnavailable     = "volume_unavailable"
	CodeOperationFailed = "volume_operation_failed"
)

type Mount struct {
	VolumeKey     string `json:"volume_key,omitempty"`
	VolumeBackend string `json:"volume_backend,omitempty"`
}

type LifecycleRequest struct {
	Operation       string `json:"operation"`
	Key             string `json:"key"`
	Backend         string `json:"backend,omitempty"`
	NotBeforeUnixMS int64  `json:"not_before_unix_ms,omitempty"`
}

type LifecycleResult struct {
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Backend   string `json:"backend,omitempty"`
}

var (
	prefixSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	sizePattern          = regexp.MustCompile(`(?i)^[1-9][0-9]*[KMGTPE]$`)
)

func IsValidKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func NormalizeConfig(cfg *registryv1.PersistentVolumeConfig) (*registryv1.PersistentVolumeConfig, error) {
	if cfg == nil {
		return nil, errors.New("persistent volume configuration is required")
	}
	endpoint := strings.TrimSpace(cfg.GetEndpoint())
	bucket := strings.TrimSpace(cfg.GetBucket())
	ak := strings.TrimSpace(cfg.GetAccessKeyId())
	sk := strings.TrimSpace(cfg.GetSecretAccessKey())
	sizeRaw := strings.TrimSpace(cfg.GetSize())
	region := strings.TrimSpace(cfg.GetRegion())
	prefixRaw := strings.TrimSpace(cfg.GetPrefix())

	if endpoint == "" || bucket == "" || ak == "" || sk == "" || sizeRaw == "" {
		return nil, errors.New("volume storage requires endpoint, bucket, access_key_id, secret_access_key and size")
	}
	for _, field := range []string{endpoint, bucket, ak, sk, region} {
		if strings.ContainsAny(field, "\r\n\x00") {
			return nil, errors.New("volume configuration values must be single lines")
		}
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("volume endpoint must be an HTTP or HTTPS base URL")
	}
	if strings.ContainsAny(bucket, "/\\") || strings.Contains(ak, ":") {
		return nil, errors.New("invalid volume bucket or access key ID")
	}
	if !sizePattern.MatchString(sizeRaw) {
		return nil, errors.New("volume size must be a positive number with a K, M, G, T, P or E suffix")
	}
	size := strings.ToUpper(sizeRaw)
	count, err := strconv.ParseUint(size[:len(size)-1], 10, 63)
	shift := 10 * (strings.IndexByte("KMGTPE", size[len(size)-1]) + 1)
	if err != nil || count > uint64((1<<63-1)>>shift) || count<<shift < 128*1024 || (count<<shift)%(128*1024) != 0 {
		return nil, errors.New("volume size must be a multiple of 128 KiB within the supported range")
	}

	prefix := "onlyboxes"
	if prefixRaw != "" {
		prefix = strings.TrimSuffix(prefixRaw, "/")
		for _, segment := range strings.Split(prefix, "/") {
			if !prefixSegmentPattern.MatchString(segment) || segment == "." || segment == ".." {
				return nil, errors.New("volume prefix must contain non-empty path segments with only letters, digits, '.', '_' or '-'")
			}
		}
	}

	return &registryv1.PersistentVolumeConfig{
		Endpoint:        strings.TrimRight(endpoint, "/") + "/",
		Bucket:          bucket,
		AccessKeyId:     ak,
		SecretAccessKey: sk,
		Size:            size,
		Region:          region,
		Prefix:          prefix,
	}, nil
}

func BackendID(cfg *registryv1.PersistentVolumeConfig) string {
	identity := strings.Join([]string{
		cfg.GetEndpoint(),
		cfg.GetBucket(),
		strconv.FormatBool(cfg.GetRegion() != ""),
		cfg.GetPrefix(),
	}, "\x00")
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

func ObjectPrefix(prefix, key string) string {
	return prefix + "/" + key + "/"
}
