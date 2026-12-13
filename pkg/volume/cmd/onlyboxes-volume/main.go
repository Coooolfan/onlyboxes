// Command onlyboxes-volume exposes pkg/volume as a standalone Linux CLI for
// non-Go Workers (such as worker-boxlite) and acts as its own detached volume
// supervisor daemon.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	registryv1 "github.com/onlyboxes/onlyboxes/api/gen/go/registry/v1"
	"github.com/onlyboxes/onlyboxes/api/volumeproto"
	"github.com/onlyboxes/onlyboxes/pkg/volume"
	"google.golang.org/protobuf/proto"
)

const (
	exitCodeInUse       = 10
	exitCodeNoNBDDevice = 11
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
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		var cfg registryv1.PersistentVolumeConfig
		if err := proto.Unmarshal(raw, &cfg); err != nil {
			return err
		}
		installed, err := volume.InstallConfig(&cfg)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(installed)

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
			os.Exit(exitCodeInUse)
		case errors.Is(err, volume.ErrNoNBDDevice):
			os.Exit(exitCodeNoNBDDevice)
		default:
			os.Exit(1)
		}
	}
}
