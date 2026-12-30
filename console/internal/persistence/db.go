package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onlyboxes/onlyboxes/console/db/migrations"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

const (
	defaultDBPath         = "./db/onlyboxes-console.db"
	defaultBusyTimeoutMS  = 5000
	defaultTaskRetentionD = 30
)

type Options struct {
	Path             string
	BusyTimeoutMS    int
	HashKey          string
	TaskRetentionDay int
}

type DB struct {
	SQL     *sql.DB
	Queries *sqlc.Queries
	Hasher  *Hasher
}

var gooseSetupOnce sync.Once

func Open(ctx context.Context, opts Options) (*DB, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = defaultDBPath
	}
	busyTimeout := opts.BusyTimeoutMS
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeoutMS
	}
	taskRetentionDays := opts.TaskRetentionDay
	if taskRetentionDays <= 0 {
		taskRetentionDays = defaultTaskRetentionD
	}
	if err := ensureParentDir(path); err != nil {
		return nil, err
	}

	hasher, err := NewHasher(opts.HashKey)
	if err != nil {
		return nil, err
	}

	dsn, err := buildSQLiteDSN(path, busyTimeout)
	if err != nil {
		return nil, fmt.Errorf("build sqlite dsn: %w", err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = db.Close()
		}
	}()

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := runMigrations(ctx, db); err != nil {
		return nil, err
	}
	if err := verifyForeignKeys(ctx, db); err != nil {
		return nil, err
	}

	queries := sqlc.New(db)
	nowMS := time.Now().UnixMilli()
	if _, err := queries.DeleteExpiredTerminalSessionRoutes(ctx, nowMS); err != nil {
		return nil, fmt.Errorf("startup recovery terminal session routes: %w", err)
	}
	if _, err := queries.DeleteExpiredProxyRoutes(ctx, nowMS); err != nil {
		return nil, fmt.Errorf("startup recovery proxy routes: %w", err)
	}
	retentionMS := int64((time.Duration(taskRetentionDays) * 24 * time.Hour).Milliseconds())
	expiresMS := nowMS + retentionMS
	if _, err := queries.MarkNonTerminalTasksFailedOnStartup(ctx, sqlc.MarkNonTerminalTasksFailedOnStartupParams{
		UpdatedAtUnixMs:   nowMS,
		CompletedAtUnixMs: nowMS,
		ExpiresAtUnixMs:   expiresMS,
	}); err != nil {
		return nil, fmt.Errorf("startup recovery tasks: %w", err)
	}

	cleanupOnErr = false
	return &DB{
		SQL:     db,
		Queries: queries,
		Hasher:  hasher,
	}, nil
}

func buildSQLiteDSN(path string, busyTimeoutMS int) (string, error) {
	params := url.Values{}
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMS))
	params.Add("_pragma", "journal_mode(WAL)")
	params.Add("_pragma", "synchronous(NORMAL)")
	encodedParams := params.Encode()

	if path == ":memory:" {
		return path + "?" + encodedParams, nil
	}
	if strings.HasPrefix(path, "file:") {
		base, frag, hasFrag := strings.Cut(path, "#")
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		dsn := base + sep + encodedParams
		if hasFrag {
			dsn += "#" + frag
		}
		return dsn, nil
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	u := &url.URL{
		Scheme:   "file",
		Path:     slashed,
		RawQuery: encodedParams,
	}
	return u.String(), nil
}

func verifyForeignKeys(ctx context.Context, db *sql.DB) error {
	var enabled int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled); err != nil {
		return fmt.Errorf("check pragma foreign_keys: %w", err)
	}
	if enabled != 1 {
		return fmt.Errorf("sqlite foreign_keys pragma is disabled")
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("run pragma foreign_key_check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		var table string
		var rowID sql.NullInt64
		var parent string
		var fkID int
		if scanErr := rows.Scan(&table, &rowID, &parent, &fkID); scanErr != nil {
			return fmt.Errorf("sqlite foreign_key_check reported violations")
		}
		return fmt.Errorf("sqlite foreign_key_check violation: table=%s rowid=%v parent=%s fkid=%d", table, rowID.Int64, parent, fkID)
	}
	return rows.Err()
}

func runMigrations(ctx context.Context, db *sql.DB) error {
	gooseSetupOnce.Do(func() {
		goose.SetBaseFS(migrations.Files)
		goose.SetVerbose(false)
	})
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}
	if err := goose.UpContext(ctx, db, "."); err != nil {
		return fmt.Errorf("goose up: %w", err)
	}
	return nil
}

func ensureParentDir(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || trimmed == ":memory:" || strings.HasPrefix(trimmed, "file:") {
		return nil
	}
	parentDir := filepath.Dir(trimmed)
	if parentDir == "." || parentDir == "" {
		return nil
	}
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("create sqlite parent directory %q: %w", parentDir, err)
	}
	return nil
}

func (d *DB) Close() error {
	if d == nil || d.SQL == nil {
		return nil
	}
	return d.SQL.Close()
}

func (d *DB) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	if d == nil || d.SQL == nil {
		return fmt.Errorf("database is not initialized")
	}
	tx, err := d.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	qtx := d.Queries.WithTx(tx)
	if err := fn(qtx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
