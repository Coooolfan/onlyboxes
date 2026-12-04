package volume

import "errors"

const LifecycleCapability = "volumeLifecycle"
const CheckCapability = "volumeCheck"

var ErrInUse = errors.New("persistent volume is in use")
var ErrNoNBDDevice = errors.New("no free Linux NBD device")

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
