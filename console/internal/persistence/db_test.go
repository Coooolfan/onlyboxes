package persistence

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onlyboxes/onlyboxes/console/db/migrations"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/pressly/goose/v3"
)

func TestOpenRunsMigrationAndStartupRecovery(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "console.db")
	now := time.Now()
	nowMS := now.UnixMilli()

	first, err := Open(ctx, Options{
		Path:             path,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open first db: %v", err)
	}

	if err := first.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "owner-1",
		Username:        "owner-1",
		UsernameKey:     "owner-1",
		PasswordHash:    "test-hash",
		HashAlgo:        HashAlgorithmHMACSHA256,
		IsAdmin:         0,
		CreatedAtUnixMs: nowMS,
		UpdatedAtUnixMs: nowMS,
	}); err != nil {
		t.Fatalf("seed owner account: %v", err)
	}

	if err := first.Queries.UpsertWorkerNode(ctx, sqlc.UpsertWorkerNodeParams{
		NodeID:             "node-1",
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

	second, err := Open(ctx, Options{
		Path:             path,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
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
	path := filepath.Join(t.TempDir(), "console-accounts.db")
	nowMS := time.Now().UnixMilli()

	db, err := Open(ctx, Options{
		Path:             path,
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

	err = db.Queries.InsertAccount(ctx, sqlc.InsertAccountParams{
		AccountID:       "acc-test-admin",
		Username:        "admin-test",
		UsernameKey:     "admin-test",
		PasswordHash:    db.Hasher.Hash("secret"),
		HashAlgo:        HashAlgorithmHMACSHA256,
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

func TestOpenCreatesParentDirectoryWhenMissing(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested", "db", "console.db")
	parentDir := filepath.Dir(dbPath)

	if _, err := os.Stat(parentDir); !os.IsNotExist(err) {
		t.Fatalf("expected parent directory to not exist before open")
	}

	db, err := Open(ctx, Options{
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
	dbPath := filepath.Join(t.TempDir(), "console-rollback.db")
	dsn, err := buildSQLiteDSN(dbPath, 5000)
	if err != nil {
		t.Fatalf("build sqlite dsn: %v", err)
	}
	rawDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() {
		_ = rawDB.Close()
	}()
	rawDB.SetMaxOpenConns(1)
	gooseSetupOnce.Do(func() {
		goose.SetBaseFS(migrations.Files)
		goose.SetVerbose(false)
	})
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("set goose dialect: %v", err)
	}
	if err := goose.UpToContext(ctx, rawDB, ".", 9); err != nil {
		t.Fatalf("migrate up to 9: %v", err)
	}

	for _, nodeID := range []string{"worker-sys-1", "worker-sys-2"} {
		if _, err := rawDB.ExecContext(ctx, `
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
			if _, err := rawDB.ExecContext(ctx, `
				INSERT INTO worker_labels (node_id, label_key, label_value)
				VALUES (?, ?, ?)
			`, nodeID, key, value); err != nil {
				t.Fatalf("insert worker label %q for %q: %v", key, nodeID, err)
			}
		}
	}

	rollbackErr := goose.DownToContext(ctx, rawDB, ".", 8)
	if rollbackErr == nil {
		t.Fatal("expected migration rollback to reject duplicate worker-sys owner")
	}
	if !strings.Contains(rollbackErr.Error(), "rollback_requires_at_most_one_worker_sys_per_owner") {
		t.Fatalf("expected actionable rollback error, got %v", rollbackErr)
	}

	version, err := goose.GetDBVersionContext(ctx, rawDB)
	if err != nil {
		t.Fatalf("get migration version: %v", err)
	}
	if version != 9 {
		t.Fatalf("expected failed rollback to retain version 9, got %d", version)
	}

	var claimTableCount int
	if err := rawDB.QueryRowContext(ctx, `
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

func TestUpgradeFrom0150ToSchemaCleanup(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "console-upgrade-0150.db")

	dsn, err := buildSQLiteDSN(dbPath, 5000)
	if err != nil {
		t.Fatalf("build sqlite dsn: %v", err)
	}
	rawDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	rawDB.SetMaxOpenConns(1)
	gooseSetupOnce.Do(func() {
		goose.SetBaseFS(migrations.Files)
		goose.SetVerbose(false)
	})
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("set goose dialect: %v", err)
	}
	if err := goose.UpToContext(ctx, rawDB, ".", 10); err != nil {
		t.Fatalf("migrate to 0.15.0 (version 10): %v", err)
	}

	nowMS := time.Now().UnixMilli()
	futureMS := time.Now().Add(time.Hour).UnixMilli()

	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := rawDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}

	// Accounts
	mustExec(`INSERT INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_admin', 'admin', 'admin', 'h', 'bcrypt', 1, ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_member', 'member', 'member', 'h', 'bcrypt', 0, ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_vol', 'volowner', 'volowner', 'h', 'bcrypt', 0, ?, ?)`, nowMS, nowMS)

	// Legacy dashboard_credentials
	mustExec(`INSERT INTO dashboard_credentials (singleton_id, username, password_hash, hash_algo, created_at_unix_ms, updated_at_unix_ms) VALUES (1, 'legacy', 'h', 'bcrypt', ?, ?)`, nowMS, nowMS)

	// trusted_tokens + api_keys (including intentional same secret_hash across kinds)
	mustExec(`INSERT INTO trusted_tokens (token_id, account_id, name, name_key, token_hash, token_masked, generated, created_at_unix_ms, updated_at_unix_ms) VALUES ('tok_admin', 'acc_admin', 'shared-name', 'shared-name', 'hash-shared', 'obx_****', 1, ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO trusted_tokens (token_id, account_id, name, name_key, token_hash, token_masked, generated, created_at_unix_ms, updated_at_unix_ms) VALUES ('tok_member', 'acc_member', 'ci', 'ci', 'hash-member', 'obx_****', 0, ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO api_keys (api_key_id, account_id, name, name_key, key_hash, key_masked, created_at_unix_ms, updated_at_unix_ms) VALUES ('apik_admin', 'acc_admin', 'shared-name', 'shared-name', 'hash-shared', 'obxk****', ?, ?)`, nowMS, nowMS)

	// Workers: owned sys, owned normal, unowned runtime, and orphan owned by deleted account
	mustExec(`INSERT INTO worker_nodes (node_id, session_id, provisioned, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms) VALUES ('node_sys', 'sess-1', 1, 'sys-1', 'sys', 'v1', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO worker_labels (node_id, label_key, label_value) VALUES ('node_sys', 'obx.owner_id', 'acc_member'), ('node_sys', 'obx.worker_type', 'worker-sys'), ('node_sys', 'region', 'us-east')`)
	mustExec(`INSERT INTO worker_capabilities (node_id, capability_name, max_inflight) VALUES ('node_sys', 'computerUse', 2)`)
	mustExec(`INSERT INTO worker_credentials (node_id, secret_hash, hash_algo, created_at_unix_ms, updated_at_unix_ms) VALUES ('node_sys', 'sh1', 'hmac', ?, ?)`, nowMS, nowMS)

	mustExec(`INSERT INTO worker_nodes (node_id, session_id, provisioned, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms) VALUES ('node_normal', 'sess-2', 1, 'norm-1', 'docker', 'v1', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO worker_labels (node_id, label_key, label_value) VALUES ('node_normal', 'obx.owner_id', 'acc_admin'), ('node_normal', 'obx.worker_type', 'normal')`)
	mustExec(`INSERT INTO worker_capabilities (node_id, capability_name, max_inflight) VALUES ('node_normal', 'terminalExec', 4)`)

	mustExec(`INSERT INTO worker_nodes (node_id, session_id, provisioned, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms) VALUES ('node_unowned', 'sess-3', 0, 'rt-1', 'docker', 'v1', ?, ?)`, nowMS, nowMS)

	mustExec(`INSERT INTO worker_nodes (node_id, session_id, provisioned, node_name, executor_kind, version, registered_at_unix_ms, last_seen_at_unix_ms) VALUES ('node_orphan', '', 1, 'orp-1', 'sys', 'v1', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO worker_labels (node_id, label_key, label_value) VALUES ('node_orphan', 'obx.owner_id', 'acc_deleted'), ('node_orphan', 'obx.worker_type', 'worker-sys')`)
	mustExec(`INSERT INTO worker_capabilities (node_id, capability_name, max_inflight) VALUES ('node_orphan', 'computerUse', 1)`)
	mustExec(`INSERT INTO worker_credentials (node_id, secret_hash, hash_algo, created_at_unix_ms, updated_at_unix_ms) VALUES ('node_orphan', 'sh-orp', 'hmac', ?, ?)`, nowMS, nowMS)

	// Terminal session routes (including colon inside session_id, uppercase OBX prefix rejected by GLOB, + orphan rows)
	mustExec(`INSERT INTO terminal_session_routes (scoped_session_id, node_id, lease_expires_unix_ms, last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms) VALUES ('obx:acc_member:sess:with:colons', 'node_normal', ?, ?, ?, ?)`, futureMS, nowMS, nowMS, nowMS)
	mustExec(`INSERT INTO terminal_session_routes (scoped_session_id, node_id, lease_expires_unix_ms, last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms) VALUES ('OBX:acc_member:upper-prefix', 'node_normal', ?, ?, ?, ?)`, futureMS, nowMS, nowMS, nowMS)
	mustExec(`INSERT INTO terminal_session_routes (scoped_session_id, node_id, lease_expires_unix_ms, last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms) VALUES ('obx:acc_deleted:sess-orphan', 'node_normal', ?, ?, ?, ?)`, futureMS, nowMS, nowMS, nowMS)
	mustExec(`INSERT INTO terminal_session_routes (scoped_session_id, node_id, lease_expires_unix_ms, last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms) VALUES ('obx:acc_member:sess-orphan-node', 'node_orphan', ?, ?, ?, ?)`, futureMS, nowMS, nowMS, nowMS)

	// Proxy routes (valid + orphan pointing to orphan worker node)
	mustExec(`INSERT INTO proxy_routes (route_key, owner_id, session_id, scoped_session_id, worker_id, port, created_at_unix_ms, expires_at_unix_ms) VALUES ('routevalid01', 'acc_member', 'sess:with:colons', 'obx:acc_member:sess:with:colons', 'node_normal', 8080, ?, ?)`, nowMS, futureMS)
	mustExec(`INSERT INTO proxy_routes (route_key, owner_id, session_id, scoped_session_id, worker_id, port, created_at_unix_ms, expires_at_unix_ms) VALUES ('routeorphan1', 'acc_member', 'sess-orphan-node', 'obx:acc_member:sess-orphan-node', 'node_orphan', 8080, ?, ?)`, nowMS, futureMS)

	// Tasks (valid + orphan)
	mustExec(`INSERT INTO tasks (task_id, owner_id, request_id, capability, input_json, status, created_at_unix_ms, updated_at_unix_ms, deadline_at_unix_ms) VALUES ('task_valid', 'acc_member', 'req-1', 'echo', '{}', 'succeeded', ?, ?, ?)`, nowMS, nowMS, futureMS)
	mustExec(`INSERT INTO tasks (task_id, owner_id, request_id, capability, input_json, status, created_at_unix_ms, updated_at_unix_ms, deadline_at_unix_ms) VALUES ('task_orphan', 'acc_deleted', 'req-2', 'echo', '{}', 'succeeded', ?, ?, ?)`, nowMS, nowMS, futureMS)

	// Persistent volumes (ready, manual recovery backfill, orphan)
	mustExec(`INSERT INTO persistent_volumes (owner_id, volume_id, status, size_bytes, backend, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_vol', 'vol_ready', 'ready', 1024, 's3', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO persistent_volumes (owner_id, volume_id, status, last_error, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_vol', 'vol_recover', 'creating', 'volume_manual_recovery_required', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO persistent_volumes (owner_id, volume_id, status, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc_deleted', 'vol_orphan', 'creating', ?, ?)`, nowMS, nowMS)
	mustExec(`INSERT INTO persistent_volume_mount_attempts (owner_id, volume_id, command_id, expires_at_unix_ms) VALUES ('acc_deleted', 'vol_orphan', 'cmd-orphan', ?)`, futureMS)

	if err := rawDB.Close(); err != nil {
		t.Fatalf("close 0.15.0 db: %v", err)
	}

	// Reopen via persistence.Open — runs migration 00011 and startup recovery.
	upgraded, err := Open(ctx, Options{
		Path:             dbPath,
		BusyTimeoutMS:    5000,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("upgrade 0.15.0 db via Open: %v", err)
	}
	defer func() {
		_ = upgraded.Close()
	}()

	// Foreign keys must be enabled and pass foreign_key_check with 0 violations.
	var fkEnabled int
	if err := upgraded.SQL.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("expected foreign_keys=1 after upgrade, got %d err=%v", fkEnabled, err)
	}
	fkRows, err := upgraded.SQL.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("pragma foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Fatal("PRAGMA foreign_key_check reported foreign key violations after 00011 upgrade")
	}

	// Legacy tables removed.
	for _, table := range []string{"dashboard_credentials", "trusted_tokens", "api_keys"} {
		var count int
		if err := upgraded.SQL.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&count); err != nil {
			t.Fatalf("check removed table %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("expected legacy table %s to be dropped", table)
		}
	}

	// access_credentials preserved all non-orphan credentials across kinds.
	adminTokens, err := upgraded.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{AccountID: "acc_admin", Kind: "mcp_token"})
	if err != nil || len(adminTokens) != 1 || adminTokens[0].CredentialID != "tok_admin" {
		t.Fatalf("unexpected admin mcp_tokens: %#v err=%v", adminTokens, err)
	}
	adminKeys, err := upgraded.Queries.ListAccessCredentialsByAccountAndKind(ctx, sqlc.ListAccessCredentialsByAccountAndKindParams{AccountID: "acc_admin", Kind: "api_key"})
	if err != nil || len(adminKeys) != 1 || adminKeys[0].CredentialID != "apik_admin" {
		t.Fatalf("unexpected admin api_keys: %#v err=%v", adminKeys, err)
	}

	// worker_nodes promoted owner_id & worker_type, removed orphan, kept non-reserved labels.
	sysNode, err := upgraded.Queries.GetWorkerNodeByID(ctx, "node_sys")
	if err != nil || !sysNode.OwnerID.Valid || sysNode.OwnerID.String != "acc_member" || sysNode.WorkerType != "worker-sys" {
		t.Fatalf("unexpected migrated node_sys: %#v err=%v", sysNode, err)
	}
	unownedNode, err := upgraded.Queries.GetWorkerNodeByID(ctx, "node_unowned")
	if err != nil || unownedNode.OwnerID.Valid || unownedNode.WorkerType != "" {
		t.Fatalf("unexpected migrated node_unowned: %#v err=%v", unownedNode, err)
	}
	if _, err := upgraded.Queries.GetWorkerNodeByID(ctx, "node_orphan"); err == nil {
		t.Fatal("expected orphan worker_nodes row to be deleted")
	}
	sysLabels, err := upgraded.Queries.ListWorkerLabelsByNode(ctx, "node_sys")
	if err != nil || len(sysLabels) != 1 || sysLabels[0].LabelKey != "region" || sysLabels[0].LabelValue != "us-east" {
		t.Fatalf("expected only non-reserved worker labels to remain, got %#v err=%v", sysLabels, err)
	}

	// terminal_session_routes preserved session_id containing colons and rejected uppercase OBX: prefix.
	termRoute, err := upgraded.Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   "acc_member",
		SessionID: "sess:with:colons",
	})
	if err != nil || termRoute.NodeID != "node_normal" {
		t.Fatalf("unexpected migrated terminal session route: %#v err=%v", termRoute, err)
	}
	if _, err := upgraded.Queries.GetTerminalSessionRouteByOwnerAndSession(ctx, sqlc.GetTerminalSessionRouteByOwnerAndSessionParams{
		OwnerID:   "acc_member",
		SessionID: "upper-prefix",
	}); err == nil {
		t.Fatal("expected uppercase OBX: scoped_session_id to be rejected by case-sensitive GLOB")
	}

	// proxy_routes preserved valid row and dropped orphan.
	proxyRoutes, err := upgraded.Queries.ListActiveProxyRoutes(ctx, sqlc.ListActiveProxyRoutesParams{ExpiresAtUnixMs: 0})
	if err != nil || len(proxyRoutes) != 1 || proxyRoutes[0].RouteKey != "routevalid01" || proxyRoutes[0].SessionID != "sess:with:colons" || proxyRoutes[0].NodeID != "node_normal" {
		t.Fatalf("unexpected migrated proxy routes: %#v err=%v", proxyRoutes, err)
	}

	// tasks preserved valid row and dropped orphan.
	if _, err := upgraded.Queries.GetTaskByID(ctx, "task_valid"); err != nil {
		t.Fatalf("expected task_valid to survive: %v", err)
	}
	if _, err := upgraded.Queries.GetTaskByID(ctx, "task_orphan"); err == nil {
		t.Fatal("expected task_orphan to be deleted")
	}

	// persistent_volumes migrated manual recovery rows to explicit recovery_required status.
	volRecover, err := upgraded.Queries.GetPersistentVolume(ctx, sqlc.GetPersistentVolumeParams{OwnerID: "acc_vol", VolumeID: "vol_recover"})
	if err != nil || volRecover.Status != "recovery_required" {
		t.Fatalf("expected vol_recover status recovery_required, got %#v err=%v", volRecover, err)
	}
	pendingOps, err := upgraded.Queries.ListPendingVolumeOperations(ctx, futureMS)
	if err != nil || len(pendingOps) != 0 {
		t.Fatalf("expected no pending ops for recovery_required/ready volumes, got %#v err=%v", pendingOps, err)
	}

	// Deleting acc_vol must fail due to ON DELETE RESTRICT on persistent_volumes.
	if _, err := upgraded.Queries.DeleteNonAdminAccountByID(ctx, "acc_vol"); err == nil {
		t.Fatal("expected deleting account with persistent volumes to be blocked by FK RESTRICT")
	}

	// Deleting acc_member must cascade across credentials, workers, tasks, terminal_session_routes, and proxy_routes.
	if deleted, err := upgraded.Queries.DeleteNonAdminAccountByID(ctx, "acc_member"); err != nil || deleted != 1 {
		t.Fatalf("delete acc_member: deleted=%d err=%v", deleted, err)
	}
	if _, err := upgraded.Queries.GetWorkerNodeByID(ctx, "node_sys"); err == nil {
		t.Fatal("expected node_sys to cascade-delete with acc_member")
	}
	if _, err := upgraded.Queries.GetTaskByID(ctx, "task_valid"); err == nil {
		t.Fatal("expected task_valid to cascade-delete with acc_member")
	}
	remainingProxyRoutes, err := upgraded.Queries.ListActiveProxyRoutes(ctx, sqlc.ListActiveProxyRoutesParams{ExpiresAtUnixMs: 0})
	if err != nil || len(remainingProxyRoutes) != 0 {
		t.Fatalf("expected proxy routes to cascade-delete with acc_member, got %#v err=%v", remainingProxyRoutes, err)
	}

	// Verify unused idx_worker_caps_lookup index was dropped during upgrade.
	var capIdxCount int
	if err := upgraded.SQL.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_worker_caps_lookup'
	`).Scan(&capIdxCount); err != nil {
		t.Fatalf("check idx_worker_caps_lookup: %v", err)
	}
	if capIdxCount != 0 {
		t.Fatalf("expected unused idx_worker_caps_lookup index to be dropped, found %d", capIdxCount)
	}
}

func TestOpenAppliesConnectionLevelPragmasAndConstraints(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pragmas.db")
	db, err := Open(ctx, Options{
		Path:             dbPath,
		BusyTimeoutMS:    4321,
		HashKey:          "test-hash-key",
		TaskRetentionDay: 30,
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Force database/sql to discard idle connections so the next query opens a
	// brand-new SQLite connection and proves DSN-level pragmas persist.
	db.SQL.SetMaxIdleConns(0)

	var fkEnabled int
	if err := db.SQL.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
		t.Fatalf("expected foreign_keys=1 on new connection, got %d err=%v", fkEnabled, err)
	}
	var busyTimeout int
	if err := db.SQL.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil || busyTimeout != 4321 {
		t.Fatalf("expected busy_timeout=4321 on new connection, got %d err=%v", busyTimeout, err)
	}

	var tasksOwnerIdx int
	if err := db.SQL.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_tasks_owner'").Scan(&tasksOwnerIdx); err != nil || tasksOwnerIdx != 1 {
		t.Fatalf("expected idx_tasks_owner index to exist, got %d err=%v", tasksOwnerIdx, err)
	}

	nowMS := time.Now().UnixMilli()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc1', 'u1', 'u1', 'h', 'a', 0, ?, ?)`, nowMS, nowMS); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO worker_nodes (node_id, registered_at_unix_ms, last_seen_at_unix_ms) VALUES ('n1', ?, ?)`, nowMS, nowMS); err != nil {
		t.Fatalf("insert worker: %v", err)
	}
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO terminal_session_routes (owner_id, session_id, node_id, lease_expires_unix_ms, last_used_unix_ms, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc1', 's1', 'n1', 0, ?, ?, ?)`, nowMS, nowMS, nowMS); err == nil {
		t.Fatal("expected CHECK (lease_expires_unix_ms > 0) to reject 0")
	}
}

func TestDashboardSessionsCascadeAndWorkerNodesNoSessionColumn(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "console-sessions.db")

	db, err := Open(ctx, Options{
		Path:             dbPath,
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

	nowMS := time.Now().UnixMilli()
	futureMS := time.Now().Add(time.Hour).UnixMilli()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO accounts (account_id, username, username_key, password_hash, hash_algo, is_admin, created_at_unix_ms, updated_at_unix_ms) VALUES ('acc1', 'u1', 'u1', 'h', 'bcrypt', 0, ?, ?)`, nowMS, nowMS); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.Queries.InsertDashboardSession(ctx, sqlc.InsertDashboardSessionParams{
		SessionID:       "sess-1",
		AccountID:       "acc1",
		ExpiresAtUnixMs: futureMS,
		CreatedAtUnixMs: nowMS,
	}); err != nil {
		t.Fatalf("insert dashboard session: %v", err)
	}
	row, err := db.Queries.GetDashboardSessionAccount(ctx, "sess-1")
	if err != nil || row.AccountID != "acc1" || row.Username != "u1" {
		t.Fatalf("unexpected dashboard session join row: %#v err=%v", row, err)
	}
	if _, err := db.Queries.DeleteNonAdminAccountByID(ctx, "acc1"); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if _, err := db.Queries.GetDashboardSessionAccount(ctx, "sess-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected dashboard_sessions row to cascade delete, got err=%v", err)
	}

	var colCount int
	if err := db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('worker_nodes') WHERE name = 'session_id'`).Scan(&colCount); err != nil {
		t.Fatalf("check worker_nodes columns: %v", err)
	}
	if colCount != 0 {
		t.Fatalf("expected worker_nodes.session_id column to be removed, found %d", colCount)
	}
}

func TestBuildSQLiteDSNAndOpenSpecialPaths(t *testing.T) {
	ctx := context.Background()

	// Verify URI formatting for :memory: and file: URIs (with query and #fragment).
	memDSN, err := buildSQLiteDSN(":memory:", 5000)
	if err != nil || !strings.HasPrefix(memDSN, ":memory:?") || !strings.Contains(memDSN, "_pragma=foreign_keys") {
		t.Fatalf("unexpected :memory: DSN: %q err=%v", memDSN, err)
	}
	fragDSN, err := buildSQLiteDSN("file:memdb1?mode=memory&cache=shared#frag", 5000)
	if err != nil || !strings.HasPrefix(fragDSN, "file:memdb1?mode=memory&cache=shared&") || !strings.HasSuffix(fragDSN, "#frag") {
		t.Fatalf("unexpected file: URI with fragment DSN: %q err=%v", fragDSN, err)
	}
	noQueryFragDSN, err := buildSQLiteDSN("file:memdb2#frag", 5000)
	if err != nil || !strings.HasPrefix(noQueryFragDSN, "file:memdb2?") || !strings.HasSuffix(noQueryFragDSN, "#frag") {
		t.Fatalf("unexpected file: URI with fragment (no query) DSN: %q err=%v", noQueryFragDSN, err)
	}

	// Open real SQLite databases at relative paths (including the default "./db/onlyboxes-console.db").
	t.Chdir(t.TempDir())
	for _, relPath := range []string{"", "./db/onlyboxes-console.db", "db/relative.db"} {
		db, err := Open(ctx, Options{
			Path:             relPath,
			BusyTimeoutMS:    4321,
			HashKey:          "test-hash-key",
			TaskRetentionDay: 30,
		})
		if err != nil {
			t.Fatalf("open db at relative path %q: %v", relPath, err)
		}
		var fkEnabled int
		if err := db.SQL.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
			_ = db.Close()
			t.Fatalf("expected foreign_keys=1 for %q, got %d err=%v", relPath, fkEnabled, err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("close db at %q: %v", relPath, err)
		}
		expectedPath := relPath
		if expectedPath == "" {
			expectedPath = defaultDBPath
		}
		if _, err := os.Stat(expectedPath); err != nil {
			t.Fatalf("expected db file to exist at %q: %v", expectedPath, err)
		}
	}

	// Open real SQLite databases at paths containing ?, #, %, and spaces.
	specialNames := []string{
		"console?query.db",
		"console#hash.db",
		"console%20percent.db",
		"dir with spaces/a?b#c%d.db",
	}
	for _, rel := range specialNames {
		dbPath := filepath.Join(t.TempDir(), rel)
		db, err := Open(ctx, Options{
			Path:             dbPath,
			BusyTimeoutMS:    4321,
			HashKey:          "test-hash-key",
			TaskRetentionDay: 30,
		})
		if err != nil {
			t.Fatalf("open db at %q: %v", dbPath, err)
		}
		var fkEnabled int
		if err := db.SQL.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
			_ = db.Close()
			t.Fatalf("expected foreign_keys=1 for %q, got %d err=%v", dbPath, fkEnabled, err)
		}
		if err := db.Close(); err != nil {
			t.Fatalf("close db at %q: %v", dbPath, err)
		}
		if _, err := os.Stat(dbPath); err != nil {
			t.Fatalf("expected db file to exist at exact path %q: %v", dbPath, err)
		}
	}

	// Open :memory: and file: URI directly.
	for _, uri := range []string{":memory:", "file:test_build_dsn_uri?mode=memory&cache=shared"} {
		db, err := Open(ctx, Options{
			Path:             uri,
			BusyTimeoutMS:    5000,
			HashKey:          "test-hash-key",
			TaskRetentionDay: 30,
		})
		if err != nil {
			t.Fatalf("open db for %q: %v", uri, err)
		}
		var fkEnabled int
		if err := db.SQL.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkEnabled); err != nil || fkEnabled != 1 {
			_ = db.Close()
			t.Fatalf("expected foreign_keys=1 for %q, got %d err=%v", uri, fkEnabled, err)
		}
		_ = db.Close()
	}
}
