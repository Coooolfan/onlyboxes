package registrytest

import (
	"testing"

	"github.com/onlyboxes/onlyboxes/console/internal/registry"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/dbtest"
)

func NewStore(t testing.TB) *registry.Store {
	t.Helper()

	db := dbtest.Open(t)
	store, err := registry.NewStoreWithPersistence(db)
	if err != nil {
		t.Fatalf("new registry store: %v", err)
	}
	return store
}
