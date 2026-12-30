package persistence_test

import (
	"context"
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

	defer first.Close()
	if first.Driver == persistence.DriverPostgres && first.SQL.Stats().MaxOpenConnections != opts.MaxOpenConns {
		t.Fatalf("wrong pool size: %d", first.SQL.Stats().MaxOpenConnections)
	}
	if _, err := first.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "owner-1",
		Username:        "owner-1",
		UsernameKey:     "owner-1",
		PasswordHash:    "test-hash",
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		IsAdmin:         0,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	}); err != nil {
		t.Fatalf("seed owner account: %v", err)
	}

	if _, err := first.Queries.InsertProvisionedWorkerNodeIfAbsent(ctx, sqlc.InsertProvisionedWorkerNodeIfAbsentParams{
		NodeID:             "node-1",
		NodeName:           "node-1",
		RegisteredAtUnixMs: nowMS,
		LastSeenAtUnixMs:   nowMS,
	}); err != nil {
		t.Fatalf("seed worker node: %v", err)
	}

	if _, err := first.Queries.InsertTask(ctx, sqlc.InsertTaskParams{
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

	if err := first.Queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       first.Hasher.Hash("cookie"),
		AccountID:       "owner-1",
		CreatedAtUnixMs: nowMS,
		ExpiresAtUnixMs: now.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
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

	session, err := second.Queries.GetDashboardSessionAccount(ctx, second.Hasher.Hash("cookie"))
	if err != nil || session.AccountID != "owner-1" {
		t.Fatalf("restore dashboard session: account=%q err=%v", session.AccountID, err)
	}

	worker, err := second.Queries.GetWorkerNodeByID(ctx, "node-1")
	if err != nil {
		t.Fatalf("get worker: %v", err)
	}
	if worker.NodeID != "node-1" {
		t.Fatalf("expected worker node-1, got %q", worker.NodeID)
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
	db := dbtest.Open(t)
	nowMS := time.Now().UnixMilli()

	_, err := db.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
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

func TestOpenPostgresErrorDoesNotLeakPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	const secret = "super-secret-pg-password-98765"
	for _, dsn := range []string{
		"postgres://onlyboxes:" + secret + "@127.0.0.1:1/onlyboxes?sslmode=disable&connect_timeout=1",
		"postgres://onlyboxes:" + secret + "@127.0.0.1:invalid/onlyboxes",
		"postgres://onlyboxes:" + secret + ":suffix%ZZ@127.0.0.1:5432/onlyboxes",
		"user=onlyboxes password = " + secret + " host=127.0.0.1 sslmode=invalid",
		"user=onlyboxes password='a\\'" + secret + "' host=127.0.0.1 connect_timeout=invalid",
	} {
		_, err := persistence.Open(ctx, persistence.Options{Driver: "postgres", DSN: dsn, HashKey: "test-hash-key"})
		if err == nil {
			t.Fatal("expected PostgreSQL connection error")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatal("postgres error leaked DSN password")
		}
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

func TestRouteLeaseAndTaskConflicts(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	q := db.Queries
	if _, err := q.InsertAccount(ctx, sqlc.InsertAccountParams{AccountID: "owner", UsernameKey: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.InsertProvisionedWorkerNodeIfAbsent(ctx, sqlc.InsertProvisionedWorkerNodeIfAbsentParams{NodeID: "node"}); err != nil {
		t.Fatal(err)
	}

	t.Run("stale lease cannot shorten a session", func(t *testing.T) {
		now := time.Now().UnixMilli()
		route := sqlc.UpsertTerminalSessionRouteParams{
			OwnerID: "owner", SessionID: "session", NodeID: "node",
			LeaseExpiresUnixMs: now + 60_000, LastUsedUnixMs: now, UpdatedAtUnixMs: now,
		}
		if _, err := q.UpsertTerminalSessionRoute(ctx, route); err != nil {
			t.Fatal(err)
		}
		route.LeaseExpiresUnixMs = now + 10_000
		route.LastUsedUnixMs = now + 5_000
		route.UpdatedAtUnixMs = now - 1
		if _, err := q.UpsertTerminalSessionRoute(ctx, route); err != nil {
			t.Fatal(err)
		}
		got, err := q.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
			OwnerID: route.OwnerID, SessionID: route.SessionID,
		})
		if err != nil || got.LeaseExpiresUnixMs != now+60_000 || got.LastUsedUnixMs != now+5_000 || got.UpdatedAtUnixMs != now {
			t.Fatalf("unexpected terminal route: %+v err=%v", got, err)
		}
	})

	t.Run("only duplicate request IDs are ignored", func(t *testing.T) {
		task := sqlc.InsertTaskParams{TaskID: "first", RequestID: "request", OwnerID: "owner", Status: "queued"}
		if n, err := q.InsertTask(ctx, task); n != 1 || err != nil {
			t.Fatalf("first insert: rows=%d err=%v", n, err)
		}
		task.TaskID = "second"
		if n, err := q.InsertTask(ctx, task); n != 0 || err != nil {
			t.Fatalf("duplicate request: rows=%d err=%v", n, err)
		}
		task.TaskID, task.RequestID = "first", "different"
		if _, err := q.InsertTask(ctx, task); err == nil {
			t.Fatal("expected a primary key conflict")
		}
	})
}
