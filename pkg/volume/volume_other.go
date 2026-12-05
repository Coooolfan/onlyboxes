//go:build !linux || (!amd64 && !arm64)

package volume

import (
	"context"
	"errors"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
)

var errUnsupportedPlatform = errors.New("persistent volumes require a Linux amd64 or arm64 Worker")

func Supported() bool { return false }

func ValidateHost() error { return errUnsupportedPlatform }

func InstallConfig(*registryv1.PersistentVolumeConfig) (string, error) {
	return "", errUnsupportedPlatform
}

func VerifyBackend(string, string) error { return errUnsupportedPlatform }

func Manage(context.Context, string, volumeproto.LifecycleRequest) (volumeproto.LifecycleResult, error) {
	return volumeproto.LifecycleResult{}, errUnsupportedPlatform
}

func Attach(context.Context, string, string, string, string) (Lease, error) {
	return Lease{}, errUnsupportedPlatform
}

func Owned(string) ([]Lease, error) { return nil, nil }

func Verify(context.Context, string) error { return errUnsupportedPlatform }

func Release(context.Context, string) error { return errUnsupportedPlatform }

func Serve(string, string) error { return errUnsupportedPlatform }
