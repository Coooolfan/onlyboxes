// Command onlyboxes-volume exposes pkg/volume as a standalone Linux CLI for
// non-Go Workers (such as worker-boxlite) and acts as its own detached volume
// supervisor daemon.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
)

func contextWithDeadlineMS(raw string) (context.Context, context.CancelFunc, error) {
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, nil, err
	}
	if ms <= 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		return ctx, cancel, nil
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.UnixMilli(ms))
	return ctx, cancel, nil
}

func run(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "validate-host":
		return volume.ValidateHost()

	case len(args) == 1 && args[0] == "install-config":
		var payload struct {
			Endpoint        string `json:"endpoint"`
			Bucket          string `json:"bucket"`
			AccessKeyID     string `json:"access_key_id"`
			SecretAccessKey string `json:"secret_access_key"`
			Size            string `json:"size"`
			Region          string `json:"region"`
			Prefix          string `json:"prefix"`
		}
		if err := json.NewDecoder(os.Stdin).Decode(&payload); err != nil {
			return err
		}
		dir, err := volume.InstallConfig(&registryv1.PersistentVolumeConfig{
			Endpoint:        payload.Endpoint,
			Bucket:          payload.Bucket,
			AccessKeyId:     payload.AccessKeyID,
			SecretAccessKey: payload.SecretAccessKey,
			Size:            payload.Size,
			Region:          payload.Region,
			Prefix:          payload.Prefix,
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(os.Stdout, dir)
		return err

	case len(args) == 3 && args[0] == "verify-backend":
		return volume.VerifyBackend(args[1], args[2])

	case len(args) == 3 && args[0] == "manage":
		ctx, cancel, err := contextWithDeadlineMS(args[2])
		if err != nil {
			return err
		}
		defer cancel()
		var req volumeproto.LifecycleRequest
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		res, err := volume.Manage(ctx, args[1], req)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(res)

	case len(args) == 6 && args[0] == "attach":
		ctx, cancel, err := contextWithDeadlineMS(args[5])
		if err != nil {
			return err
		}
		defer cancel()
		lease, err := volume.Attach(ctx, args[1], args[2], args[3], args[4])
		if err != nil {
			if lease.ID != "" {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cleanupCancel()
				err = errors.Join(err, volume.Release(cleanupCtx, lease.ID))
			}
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(lease)

	case len(args) == 2 && args[0] == "owned":
		leases, err := volume.Owned(args[1])
		if err != nil {
			return err
		}
		if leases == nil {
			leases = []volume.Lease{}
		}
		return json.NewEncoder(os.Stdout).Encode(leases)

	case len(args) == 3 && args[0] == "verify":
		ctx, cancel, err := contextWithDeadlineMS(args[2])
		if err != nil {
			return err
		}
		defer cancel()
		return volume.Verify(ctx, args[1])

	case len(args) == 3 && args[0] == "release":
		ctx, cancel, err := contextWithDeadlineMS(args[2])
		if err != nil {
			return err
		}
		defer cancel()
		return volume.Release(ctx, args[1])

	default:
		return errors.New("invalid volume command")
	}
}

func main() {
	if volume.MaybeRunSupervisor() {
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		switch {
		case errors.Is(err, volume.ErrInUse):
			os.Exit(volume.ExitCodeInUse)
		case errors.Is(err, volume.ErrNoNBDDevice):
			os.Exit(volume.ExitCodeNoNBDDevice)
		default:
			os.Exit(1)
		}
	}
}
