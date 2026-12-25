package registrytest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/registry"
)

func NewStore(t testing.TB) *registry.Store {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	path := fmt.Sprintf("file:onlyboxes-registry-test-%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := persistence.Open(ctx, persistence.Options{
		Path:             path,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open test registry db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	store, err := registry.NewStoreWithPersistence(db)
	if err != nil {
		t.Fatalf("new registry store: %v", err)
	}
	return store
}

func SeedAccount(t testing.TB, store *registry.Store, accountID string) {
	t.Helper()
	if store == nil || store.Persistence() == nil {
		t.Fatalf("seed account requires store persistence")
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	nowMS := time.Now().UnixMilli()
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		INSERT OR IGNORE INTO accounts (
			account_id, username, username_key, password_hash, hash_algo,
			is_admin, created_at_unix_ms, updated_at_unix_ms
		) VALUES (?, ?, ?, ?, ?, 0, ?, ?)
	`, accountID, accountID, strings.ToLower(accountID), "test-hash", "test", nowMS, nowMS); err != nil {
		t.Fatalf("seed account %q: %v", accountID, err)
	}
}

func SeedWorker(t testing.TB, store *registry.Store, nodeID string) {
	t.Helper()
	if store == nil || store.Persistence() == nil {
		t.Fatalf("seed worker requires store persistence")
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return
	}
	nowMS := time.Now().UnixMilli()
	if _, err := store.Persistence().SQL.ExecContext(context.Background(), `
		INSERT OR IGNORE INTO worker_nodes (
			node_id, session_id, provisioned, owner_id, worker_type,
			node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms
		) VALUES (?, '', 1, NULL, '', ?, '', '', ?, ?)
	`, nodeID, nodeID, nowMS, nowMS); err != nil {
		t.Fatalf("seed worker %q: %v", nodeID, err)
	}
}
