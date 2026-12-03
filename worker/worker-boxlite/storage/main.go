// The BoxLite worker embeds this Linux command to use the same volume format,
// device reservation and supervisor protocol as the Docker worker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/onlyboxes/onlyboxes/worker/worker-boxlite/storage/volume"
)

func run(a []string) error {
	if len(a) == 3 && a[0] == volume.SupervisorMode {
		return volume.Serve(a[1], a[2])
	}
	deadline := time.Now().Add(5 * time.Minute)
	if len(a) > 0 && (a[0] == "attach" || a[0] == "lifecycle") {
		deadlineMS, err := strconv.ParseInt(a[len(a)-1], 10, 64)
		if err != nil {
			return errors.New("invalid volume deadline")
		}
		if deadlineMS > 0 {
			deadline = time.UnixMilli(deadlineMS)
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	switch {
	case len(a) == 1 && a[0] == "configure":
		var cfg volume.Config
		if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
			return errors.New("invalid persistent volume configuration")
		}
		dir, err := volume.InstallConfig(cfg)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(dir)
	case len(a) == 4 && a[0] == "lifecycle":
		var req volume.LifecycleRequest
		if err := json.Unmarshal([]byte(a[2]), &req); err != nil {
			return err
		}
		result, err := volume.Manage(ctx, a[1], req)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(result)
	case len(a) == 3 && a[0] == "verify-backend":
		return volume.VerifyBackend(a[1], a[2])
	case len(a) == 6 && a[0] == "attach":
		lease, err := volume.Attach(ctx, a[1], a[2], a[3], a[4])
		if err != nil {
			if lease.ID != "" {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				return errors.Join(err, volume.Release(cleanup, lease.ID))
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
