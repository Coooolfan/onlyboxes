// The BoxLite worker embeds this Linux command to use the same volume format,
// device reservation and supervisor protocol as the Docker worker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/onlyboxes/onlyboxes/worker/worker-boxlite/storage/volume"
)

func run(a []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	switch {
	case len(a) == 4 && a[0] == "volume" && a[1] == "supervise":
		return volume.Serve(a[2], a[3])
	case len(a) == 4 && a[0] == "provision":
		return volume.Provision(ctx, a[1], a[2], a[3])
	case len(a) == 5 && a[0] == "attach":
		lease, err := volume.Start(ctx, a[1], a[2], a[3], a[4], false)
		if err != nil {
			if lease.ID != "" {
				return errors.Join(err, volume.Release(ctx, lease.ID))
			}
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(lease)
	case len(a) == 2 && a[0] == "owned":
		leases, err := volume.Owned(a[1])
		if err != nil {
			return err
		}
		if leases == nil {
			leases = []volume.Lease{}
		}
		return json.NewEncoder(os.Stdout).Encode(leases)
	case len(a) == 2 && a[0] == "verify":
		return volume.Request(ctx, a[1], "verify")
	case len(a) == 2 && a[0] == "release":
		return volume.Release(ctx, a[1])
	default:
		return errors.New("invalid volume command")
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
