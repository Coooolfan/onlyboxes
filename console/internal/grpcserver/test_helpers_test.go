package grpcserver

import (
	"testing"

	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/registrytest"
)

func newTestRegistryServiceWithCredentials(
	t testing.TB,
	store *registry.Store,
	creds map[string]string,
	heartbeatIntervalSec int32,
	offlineTTLSec int32,
) *RegistryService {
	t.Helper()
	if store == nil {
		store = registrytest.NewStore(t)
	}
	for nodeID, secret := range creds {
		registrytest.SeedWorkerWithSecret(t, store, nodeID, secret)
	}
	return NewRegistryService(store, heartbeatIntervalSec, offlineTTLSec)
}
