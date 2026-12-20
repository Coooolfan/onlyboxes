package persistence_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/dbtest"
)

func TestOpenRunsMigrationAndStartupRecovery(t *testing.T) {
	ctx := context.Background()
	opts := dbtest.Options(t, true)
	now := time.Now()
	nowMS := now.UnixMilli()

	first, err := persistence.Open(ctx, opts)
	if err != nil {
		t.Fatalf("open first db: %v", err)
	}

	if err := first.Queries.UpsertWorkerNode(ctx, sqlc.UpsertWorkerNodeParams{
		NodeID:             "node-1",
		SessionID:          "session-1",
		Provisioned:        1,
		NodeName:           "node-1",
		ExecutorKind:       "docker",
		Version:            "v1",
		RegisteredAtUnixMs: nowMS,
		LastSeenAtUnixMs:   nowMS,
	}); err != nil {
		t.Fatalf("seed worker node: %v", err)
	}

	if err := first.Queries.InsertTask(ctx, sqlc.InsertTaskParams{
		TaskID:            "task-1",
		OwnerID:           "owner-1",
		RequestID:         "req-1",
		Capability:        "echo",
		InputJson:         `{"message":"hello"}`,
		Status:            "running",
		CommandID:         "cmd-1",
		ResultJson:        "",
		ErrorCode:         "",
		ErrorMessage:      "",
		CreatedAtUnixMs:   nowMS,
		UpdatedAtUnixMs:   nowMS,
		DeadlineAtUnixMs:  now.Add(1 * time.Minute).UnixMilli(),
		CompletedAtUnixMs: 0,
		ExpiresAtUnixMs:   0,
	}); err != nil {
		t.Fatalf("seed task: %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close first db: %v", err)
	}

	second, err := persistence.Open(ctx, opts)
	if err != nil {
		t.Fatalf("open second db: %v", err)
	}
	defer func() {
		_ = second.Close()
	}()

	worker, err := second.Queries.GetWorkerNodeByID(ctx, "node-1")
	if err != nil {
		t.Fatalf("get worker: %v", err)
	}
	if worker.SessionID != "" {
		t.Fatalf("expected session cleared on startup recovery, got %q", worker.SessionID)
	}

	task, err := second.Queries.GetTaskByID(ctx, "task-1")
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if task.Status != "failed" {
		t.Fatalf("expected task status failed after recovery, got %q", task.Status)
	}
	if task.ErrorCode != "console_restarted" {
		t.Fatalf("expected error_code console_restarted, got %q", task.ErrorCode)
	}
	if task.CompletedAtUnixMs == 0 {
		t.Fatalf("expected completed_at_unix_ms to be set")
	}
	if task.ExpiresAtUnixMs <= nowMS {
		t.Fatalf("expected expires_at_unix_ms updated to future value")
	}
}

func TestAccountsTableSupportsInsertAndLookup(t *testing.T) {
	ctx := context.Background()
	nowMS := time.Now().UnixMilli()

	db := dbtest.Open(t)

	err := db.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "acc-test-admin",
		Username:        "admin-test",
		UsernameKey:     "admin-test",
		PasswordHash:    db.Hasher.Hash("secret"),
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		IsAdmin:         1,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	})
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}

	adminCount, err := db.Queries.CountAdminAccounts(ctx)
	if err != nil {
		t.Fatalf("count admin accounts: %v", err)
	}
	if adminCount != 1 {
		t.Fatalf("expected 1 admin account, got %d", adminCount)
	}

	stored, err := db.Queries.GetAccountByUsernameKey(ctx, "admin-test")
	if err != nil {
		t.Fatalf("get account by username key: %v", err)
	}
	if stored.AccountID != "acc-test-admin" {
		t.Fatalf("unexpected account id: %q", stored.AccountID)
	}
	if stored.IsAdmin != 1 {
		t.Fatalf("expected is_admin=1, got %d", stored.IsAdmin)
	}
}

func TestNormalizeDriverAndValidation(t *testing.T) {
	cases := []struct {
		in      string
		want    persistence.Driver
		wantErr bool
	}{
		{"", persistence.DriverSQLite, false},
		{"sqlite", persistence.DriverSQLite, false},
		{"SQLITE3", persistence.DriverSQLite, false},
		{"postgres", persistence.DriverPostgres, false},
		{"PostgreSQL", persistence.DriverPostgres, false},
		{"mysql", "", true},
	}
	for _, tc := range cases {
		got, err := persistence.NormalizeDriver(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeDriver(%q): expected error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("NormalizeDriver(%q): unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeDriver(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if _, err := persistence.Open(context.Background(), persistence.Options{
		Driver:  "postgres",
		DSN:     "",
		HashKey: "test-hash-key",
	}); err == nil {
		t.Fatal("expected error when opening postgres without DSN")
	}

	if _, err := persistence.Open(context.Background(), persistence.Options{
		Driver:  "invalid",
		HashKey: "test-hash-key",
	}); err == nil {
		t.Fatal("expected error when opening invalid driver")
	}
}

func TestOpenCreatesParentDirectoryWhenMissing(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "db", "console.db")
	parentDir := filepath.Dir(dbPath)

	if _, err := os.Stat(parentDir); !os.IsNotExist(err) {
		t.Fatalf("expected parent directory to not exist before open")
	}

	db, err := persistence.Open(ctx, persistence.Options{
		Driver:           string(persistence.DriverSQLite),
		Path:             dbPath,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open db with missing parent directory: %v", err)
	}
	defer func() {
		_ = db.Close()
	}()

	info, err := os.Stat(parentDir)
	if err != nil {
		t.Fatalf("stat parent directory after open: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %q to be a directory", parentDir)
	}
}

func TestMultipleWorkerSysMigrationRejectsRollbackWithDuplicateOwner(t *testing.T) {
	ctx := context.Background()
	db, err := persistence.Open(ctx, persistence.Options{
		Driver:           string(persistence.DriverSQLite),
		Path:             filepath.Join(t.TempDir(), "console-rollback.db"),
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() {
		_ = db.Close()
	}()

	for _, nodeID := range []string{"worker-sys-1", "worker-sys-2"} {
		if _, err := db.SQL.ExecContext(ctx, `
			INSERT INTO worker_nodes (
				node_id, registered_at_unix_ms, last_seen_at_unix_ms
			) VALUES (?, 1, 1)
		`, nodeID); err != nil {
			t.Fatalf("insert worker node %q: %v", nodeID, err)
		}
		for key, value := range map[string]string{
			"obx.owner_id":    "owner-1",
			"obx.worker_type": "worker-sys",
		} {
			if _, err := db.SQL.ExecContext(ctx, `
				INSERT INTO worker_labels (node_id, label_key, label_value)
				VALUES (?, ?, ?)
			`, nodeID, key, value); err != nil {
				t.Fatalf("insert worker label %q for %q: %v", key, nodeID, err)
			}
		}
	}

	provider, err := persistence.NewMigrationProvider(persistence.DriverSQLite, db.SQL)
	if err != nil {
		t.Fatalf("new migration provider: %v", err)
	}

	_, rollbackErr := provider.DownTo(ctx, 8)
	if rollbackErr == nil {
		t.Fatal("expected migration rollback to reject duplicate worker-sys owner")
	}
	if !strings.Contains(rollbackErr.Error(), "rollback_requires_at_most_one_worker_sys_per_owner") {
		t.Fatalf("expected actionable rollback error, got %v", rollbackErr)
	}

	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("get migration version: %v", err)
	}
	if version != 9 {
		t.Fatalf("expected failed rollback to retain version 9, got %d", version)
	}

	var claimTableCount int
	if err := db.SQL.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = 'worker_sys_owner_claims'
	`).Scan(&claimTableCount); err != nil {
		t.Fatalf("inspect worker_sys_owner_claims table: %v", err)
	}
	if claimTableCount != 0 {
		t.Fatal("failed rollback must not recreate worker_sys_owner_claims")
	}
}

func TestPostgresMigrationDownAndUp(t *testing.T) {
	if dbtest.Driver(t) != persistence.DriverPostgres {
		t.Skip("postgres-only migration round-trip test")
	}
	ctx := context.Background()
	db := dbtest.Open(t)

	provider, err := persistence.NewMigrationProvider(persistence.DriverPostgres, db.SQL)
	if err != nil {
		t.Fatalf("new postgres migration provider: %v", err)
	}

	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("get version before down: %v", err)
	}
	if version != 1 {
		t.Fatalf("expected postgres baseline version 1, got %d", version)
	}

	if _, err := provider.DownTo(ctx, 0); err != nil {
		t.Fatalf("postgres down to 0: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("postgres re-apply up: %v", err)
	}
	version, err = provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("get version after re-up: %v", err)
	}
	if version != 1 {
		t.Fatalf("expected postgres version 1 after re-up, got %d", version)
	}
}
