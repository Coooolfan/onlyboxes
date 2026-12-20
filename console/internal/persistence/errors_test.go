package persistence_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/onlyboxes/onlyboxes/console/internal/testutil/dbtest"
)

func TestUniqueViolationDetectionAcrossDrivers(t *testing.T) {
	ctx := context.Background()
	db := dbtest.Open(t)
	nowMS := time.Now().UnixMilli()

	// 1. Account primary key / unique username conflict.
	first := sqlc.InsertAccountParams{
		AccountID:       "acc-dup-1",
		Username:        "alice",
		UsernameKey:     "alice",
		PasswordHash:    "hash",
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		IsAdmin:         0,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	}
	if err := db.Queries.InsertAccount(ctx, first); err != nil {
		t.Fatalf("insert first account: %v", err)
	}
	dupErr := db.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "acc-dup-2",
		Username:        "Alice",
		UsernameKey:     "alice",
		PasswordHash:    "hash",
		HashAlgo:        persistence.HashAlgorithmHMACSHA256,
		IsAdmin:         0,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	})
	if !persistence.IsUniqueViolation(dupErr) {
		t.Fatalf("expected IsUniqueViolation=true for duplicate username_key, got err=%v", dupErr)
	}

	// 2. Partial unique index idx_tasks_owner_request_unique on tasks(owner_id, request_id).
	taskParams := sqlc.InsertTaskParams{
		TaskID:           "task-dup-1",
		OwnerID:          "acc-dup-1",
		RequestID:        "req-unique-1",
		Capability:       "echo",
		InputJson:        `{"message":"hi"}`,
		Status:           "queued",
		CreatedAtUnixMs:  nowMS,
		UpdatedAtUnixMs:  nowMS,
		DeadlineAtUnixMs: nowMS + 60_000,
	}
	if err := db.Queries.InsertTask(ctx, taskParams); err != nil {
		t.Fatalf("insert first task: %v", err)
	}
	taskParams.TaskID = "task-dup-2"
	taskDupErr := db.Queries.InsertTask(ctx, taskParams)
	if !persistence.IsUniqueViolation(taskDupErr) {
		t.Fatalf("expected IsUniqueViolation=true for duplicate owner+request_id, got err=%v", taskDupErr)
	}
	if !persistence.IsUniqueConstraintViolation(taskDupErr, "idx_tasks_owner_request_unique", "tasks.owner_id") {
		t.Fatalf("expected IsUniqueConstraintViolation=true for idx_tasks_owner_request_unique, got err=%v", taskDupErr)
	}
	if persistence.IsUniqueConstraintViolation(errors.New("unrelated error"), "idx_tasks_owner_request_unique", "tasks.owner_id") {
		t.Fatal("expected unrelated error not to match unique constraint")
	}

	// 3. UpsertTerminalSessionRoute monotonic MAX / GREATEST behavior.
	route := sqlc.UpsertTerminalSessionRouteParams{
		ScopedSessionID:    "obx:acc-dup-1:sess-1",
		NodeID:             "node-1",
		LeaseExpiresUnixMs: nowMS + 60_000,
		LastUsedUnixMs:     nowMS,
		CreatedAtUnixMs:    nowMS,
		UpdatedAtUnixMs:    nowMS,
	}
	if rows, err := db.Queries.UpsertTerminalSessionRoute(ctx, route); err != nil || rows != 1 {
		t.Fatalf("insert terminal route: rows=%d err=%v", rows, err)
	}
	// Smaller lease must NOT shrink existing lease; larger last_used MUST advance.
	route.LeaseExpiresUnixMs = nowMS + 10_000
	route.LastUsedUnixMs = nowMS + 5_000
	route.UpdatedAtUnixMs = nowMS + 5_000
	if rows, err := db.Queries.UpsertTerminalSessionRoute(ctx, route); err != nil || rows != 1 {
		t.Fatalf("upsert terminal route: rows=%d err=%v", rows, err)
	}
	got, err := db.Queries.GetTerminalSessionRouteBySession(ctx, route.ScopedSessionID)
	if err != nil {
		t.Fatalf("get terminal route: %v", err)
	}
	if got.LeaseExpiresUnixMs != nowMS+60_000 {
		t.Fatalf("expected monotonic lease %d, got %d", nowMS+60_000, got.LeaseExpiresUnixMs)
	}
	if got.LastUsedUnixMs != nowMS+5_000 {
		t.Fatalf("expected updated last_used %d, got %d", nowMS+5_000, got.LastUsedUnixMs)
	}
}

func TestOpenPostgresPingErrorDoesNotLeakPassword(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	const secret = "super-secret-pg-password-98765"
	_, err := persistence.Open(ctx, persistence.Options{
		Driver:  string(persistence.DriverPostgres),
		DSN:     "postgres://onlyboxes:" + secret + "@127.0.0.1:1/onlyboxes?sslmode=disable&connect_timeout=1",
		HashKey: "test-hash-key",
	})
	if err == nil {
		t.Fatal("expected connection error for unreachable postgres port")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("postgres error leaked DSN password: %v", err)
	}
}
