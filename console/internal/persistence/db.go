package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/onlyboxes/onlyboxes/console/db/migrations"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence/sqlc"
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

type Driver string

const (
	DriverSQLite   Driver = "sqlite"
	DriverPostgres Driver = "postgres"

	defaultDBPath             = "./db/onlyboxes-console.db"
	defaultBusyTimeoutMS      = 5000
	defaultTaskRetentionD     = 30
	DefaultPGMaxOpenConns     = 25
	DefaultPGMaxIdleConns     = 5
	DefaultPGConnMaxLifetimeS = 300
	DefaultPGConnMaxIdleTimeS = 60
)

func NormalizeDriver(raw string) (Driver, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "sqlite", "sqlite3":
		return DriverSQLite, nil
	case "postgres", "postgresql":
		return DriverPostgres, nil
	default:
		return "", fmt.Errorf("unsupported database driver %q (expected sqlite or postgres)", raw)
	}
}

type Options struct {
	Driver             string
	Path               string
	DSN                string
	BusyTimeoutMS      int
	MaxOpenConns       int
	MaxIdleConns       int
	ConnMaxLifetimeSec int
	ConnMaxIdleTimeSec int
	HashKey            string
	TaskRetentionDay   int
}

type DB struct {
	Driver  Driver
	SQL     *sql.DB
	Queries *sqlc.Queries
	Hasher  *Hasher
}

func Open(ctx context.Context, opts Options) (*DB, error) {
	driver, err := NormalizeDriver(opts.Driver)
	if err != nil {
		return nil, err
	}

	taskRetentionDays := opts.TaskRetentionDay
	if taskRetentionDays <= 0 {
		taskRetentionDays = defaultTaskRetentionD
	}

	hasher, err := NewHasher(opts.HashKey)
	if err != nil {
		return nil, err
	}

	var db *sql.DB
	if driver == DriverPostgres {
		db, err = openPostgres(ctx, opts)
	} else {
		db, err = openSQLite(opts)
	}
	if err != nil {
		return nil, err
	}

	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = db.Close()
		}
	}()

	if err := runMigrations(ctx, driver, db); err != nil {
		return nil, err
	}

	if driver == DriverSQLite {
		if err := verifyForeignKeys(ctx, db); err != nil {
			return nil, err
		}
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
		Driver:  driver,
		SQL:     db,
		Queries: queries,
		Hasher:  hasher,
	}, nil
}

func openSQLite(opts Options) (*sql.DB, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		path = defaultDBPath
	}
	busyTimeout := opts.BusyTimeoutMS
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeoutMS
	}
	if err := ensureParentDir(path); err != nil {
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
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func openPostgres(ctx context.Context, opts Options) (*sql.DB, error) {
	dsn := strings.TrimSpace(opts.DSN)
	if dsn == "" {
		return nil, fmt.Errorf("CONSOLE_DB_DSN is required when CONSOLE_DB_DRIVER=postgres")
	}

	pgCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx parse errors may include credentials from malformed connection strings.
		return nil, fmt.Errorf("invalid PostgreSQL connection string in CONSOLE_DB_DSN")
	}
	db := stdlib.OpenDB(*pgCfg)

	maxOpen := opts.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = DefaultPGMaxOpenConns
	}
	maxIdle := opts.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = DefaultPGMaxIdleConns
	}
	connMaxLifetime := opts.ConnMaxLifetimeSec
	if connMaxLifetime <= 0 {
		connMaxLifetime = DefaultPGConnMaxLifetimeS
	}
	connMaxIdleTime := opts.ConnMaxIdleTimeSec
	if connMaxIdleTime <= 0 {
		connMaxIdleTime = DefaultPGConnMaxIdleTimeS
	}

	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(min(maxOpen, maxIdle))
	db.SetConnMaxLifetime(time.Duration(connMaxLifetime) * time.Second)
	db.SetConnMaxIdleTime(time.Duration(connMaxIdleTime) * time.Second)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return db, nil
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

// NewMigrationProvider constructs a goose migration provider scoped to the
// given database driver without mutating package-level goose state.
func NewMigrationProvider(driver Driver, db *sql.DB) (*goose.Provider, error) {
	var (
		dialect goose.Dialect
		subFS   fs.FS
		err     error
	)
	switch driver {
	case DriverSQLite:
		dialect = goose.DialectSQLite3
		subFS, err = fs.Sub(migrations.SQLite, "sqlite")
	case DriverPostgres:
		dialect = goose.DialectPostgres
		subFS, err = fs.Sub(migrations.Postgres, "postgres")
	default:
		return nil, fmt.Errorf("unsupported database driver %q", driver)
	}
	if err != nil {
		return nil, fmt.Errorf("load %s migrations: %w", driver, err)
	}
	provider, err := goose.NewProvider(dialect, db, subFS, goose.WithLogger(goose.NopLogger()))
	if err != nil {
		return nil, fmt.Errorf("create goose provider (%s): %w", driver, err)
	}
	return provider, nil
}

func runMigrations(ctx context.Context, driver Driver, db *sql.DB) error {
	provider, err := NewMigrationProvider(driver, db)
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("goose up (%s): %w", driver, err)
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
	defer tx.Rollback()
	qtx := d.Queries.WithTx(tx)
	if err := fn(qtx); err != nil {
		return err
	}
	return tx.Commit()
}
