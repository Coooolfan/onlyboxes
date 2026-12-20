package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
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
	defaultPGMaxOpenConns     = 25
	defaultPGMaxIdleConns     = 5
	defaultPGConnMaxLifetimeS = 300
	defaultPGConnMaxIdleTimeS = 60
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
	Driver        Driver
	SQL           *sql.DB
	Queries       *sqlc.Queries
	Hasher        *Hasher
	TaskRetention time.Duration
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

	var (
		db      *sql.DB
		queries *sqlc.Queries
	)
	switch driver {
	case DriverSQLite:
		db, err = openSQLite(ctx, opts)
		if err != nil {
			return nil, err
		}
		queries = sqlc.NewSQLite(db)
	case DriverPostgres:
		db, err = openPostgres(ctx, opts)
		if err != nil {
			return nil, err
		}
		queries = sqlc.NewPostgres(db)
	default:
		return nil, fmt.Errorf("unsupported database driver %q", driver)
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

	nowMS := time.Now().UnixMilli()
	if _, err := queries.DeleteExpiredTerminalSessionRoutes(ctx, nowMS); err != nil {
		return nil, fmt.Errorf("startup recovery terminal session routes: %w", err)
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
	if _, err := queries.ClearAllWorkerSessions(ctx); err != nil {
		return nil, fmt.Errorf("startup recovery sessions: %w", err)
	}

	cleanupOnErr = false
	return &DB{
		Driver:        driver,
		SQL:           db,
		Queries:       queries,
		Hasher:        hasher,
		TaskRetention: time.Duration(taskRetentionDays) * 24 * time.Hour,
	}, nil
}

func openSQLite(ctx context.Context, opts Options) (*sql.DB, error) {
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

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := applyPragmas(ctx, db, busyTimeout); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openPostgres(ctx context.Context, opts Options) (*sql.DB, error) {
	dsn := strings.TrimSpace(opts.DSN)
	if dsn == "" {
		return nil, fmt.Errorf("postgres DSN is required when database driver is postgres")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}

	maxOpen := opts.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = defaultPGMaxOpenConns
	}
	maxIdle := opts.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = defaultPGMaxIdleConns
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	connMaxLifetime := opts.ConnMaxLifetimeSec
	if connMaxLifetime <= 0 {
		connMaxLifetime = defaultPGConnMaxLifetimeS
	}
	connMaxIdleTime := opts.ConnMaxIdleTimeSec
	if connMaxIdleTime <= 0 {
		connMaxIdleTime = defaultPGConnMaxIdleTimeS
	}

	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(time.Duration(connMaxLifetime) * time.Second)
	db.SetConnMaxIdleTime(time.Duration(connMaxIdleTime) * time.Second)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return db, nil
}

func applyPragmas(ctx context.Context, db *sql.DB, busyTimeoutMS int) error {
	statements := []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA foreign_keys=ON",
		fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeoutMS),
	}
	for _, stmt := range statements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %q: %w", stmt, err)
		}
	}
	return nil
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
	qtx := d.Queries.WithTx(tx)
	if err := fn(qtx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
