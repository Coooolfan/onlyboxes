//go:build !linux

package volume

import (
	"context"
	"errors"
)

func ValidateHost() error {
	return errors.New("persistent volumes require a Linux amd64 or arm64 Worker")
}

func Serve(key, id string) error { return errors.New("persistent storage requires Linux") }

func Manage(_ context.Context, _ string, _ LifecycleRequest) (LifecycleResult, error) {
	return LifecycleResult{}, errors.New("persistent storage requires Linux")
}

func VerifyBackend(_, _ string) error { return errors.New("persistent storage requires Linux") }
