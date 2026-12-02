//go:build !linux

package volume

import "errors"

func Serve(key, id string) error { return errors.New("persistent storage requires Linux") }
