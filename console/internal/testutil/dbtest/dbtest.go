package dbtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/onlyboxes/onlyboxes/console/internal/persistence"
)

const (
	EnvDriver = "CONSOLE_TEST_DB_DRIVER"
	EnvPGDSN  = "CONSOLE_TEST_PG_DSN"
)

// Driver returns the active database driver configured for the test run.
// Defaults to SQLite when CONSOLE_TEST_DB_DRIVER is unset.
func Driver(t testing.TB) persistence.Driver {
	t.Helper()
	driver, err := persistence.NormalizeDriver(os.Getenv(EnvDriver))
	if err != nil {
		t.Fatalf("invalid %s: %v", EnvDriver, err)
	}
	return driver
}

// Options returns persistence.Options backed by an isolated database for t.
// For SQLite it uses an ephemeral file inside t.TempDir() (when reopenable is
// true) or a unique shared in-memory database. For PostgreSQL it creates a
// dedicated temporary schema and registers t.Cleanup to drop it.
func Options(t testing.TB, reopenable bool) persistence.Options {
	t.Helper()

	driver := Driver(t)
	switch driver {
	case persistence.DriverSQLite:
		path := fmt.Sprintf("file:onlyboxes-test-%s?mode=memory&cache=shared", randomHex(t, 8))
		if reopenable {
			path = filepath.Join(t.TempDir(), "console.db")
		}
		return persistence.Options{
			Driver:           string(persistence.DriverSQLite),
			Path:             path,
			BusyTimeoutMS:    5000,
			HashKey:          "test-hash-key",
			TaskRetentionDay: 30,
		}
	case persistence.DriverPostgres:
		baseDSN := strings.TrimSpace(os.Getenv(EnvPGDSN))
		if baseDSN == "" {
			t.Fatalf("%s must be set when %s=postgres", EnvPGDSN, EnvDriver)
		}
		schema := "obx_test_" + randomHex(t, 8)
		createPostgresSchema(t, baseDSN, schema)
		t.Cleanup(func() {
			dropPostgresSchema(baseDSN, schema)
		})
		return persistence.Options{
			Driver:             string(persistence.DriverPostgres),
			DSN:                withSearchPath(t, baseDSN, schema),
			MaxOpenConns:       4,
			MaxIdleConns:       1,
			ConnMaxLifetimeSec: 60,
			ConnMaxIdleTimeSec: 30,
			HashKey:            "test-hash-key",
			TaskRetentionDay:   30,
		}
	default:
		t.Fatalf("unsupported test driver %q", driver)
		return persistence.Options{}
	}
}

// Open initializes an isolated persistence.DB for t and closes it on cleanup.
func Open(t testing.TB) *persistence.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	db, err := persistence.Open(ctx, Options(t, false))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

// InstallFailTrigger creates a dialect-appropriate BEFORE trigger that aborts
// matching DML statements with message. whenCond is optional (e.g. "NEW.status = 'dispatched'").
func InstallFailTrigger(t testing.TB, db *persistence.DB, name, event, table, whenCond, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	escapedMsg := strings.ReplaceAll(message, "'", "''")
	switch db.Driver {
	case persistence.DriverSQLite:
		whenClause := ""
		if strings.TrimSpace(whenCond) != "" {
			whenClause = "WHEN " + whenCond + "\n"
		}
		stmt := fmt.Sprintf(
			"CREATE TRIGGER %s\nBEFORE %s ON %s\n%sBEGIN\n  SELECT RAISE(FAIL, '%s');\nEND",
			name, event, table, whenClause, escapedMsg,
		)
		if _, err := db.SQL.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("create sqlite trigger %s: %v", name, err)
		}
	case persistence.DriverPostgres:
		fnName := name + "_fn"
		createFn := fmt.Sprintf(
			"CREATE OR REPLACE FUNCTION %s() RETURNS trigger AS $$\nBEGIN\n  RAISE EXCEPTION '%s';\nEND;\n$$ LANGUAGE plpgsql;",
			fnName, escapedMsg,
		)
		if _, err := db.SQL.ExecContext(ctx, createFn); err != nil {
			t.Fatalf("create postgres trigger function %s: %v", fnName, err)
		}
		whenClause := ""
		if strings.TrimSpace(whenCond) != "" {
			whenClause = "WHEN (" + whenCond + ") "
		}
		createTrig := fmt.Sprintf(
			"CREATE TRIGGER %s BEFORE %s ON %s FOR EACH ROW %sEXECUTE FUNCTION %s();",
			name, event, table, whenClause, fnName,
		)
		if _, err := db.SQL.ExecContext(ctx, createTrig); err != nil {
			t.Fatalf("create postgres trigger %s: %v", name, err)
		}
	default:
		t.Fatalf("unsupported driver for trigger: %q", db.Driver)
	}
}

var (
	adminDBMu  sync.Mutex
	adminDBMap = map[string]*sql.DB{}
)

func getPostgresAdminDB(baseDSN string) (*sql.DB, error) {
	adminDBMu.Lock()
	defer adminDBMu.Unlock()
	if existing, ok := adminDBMap[baseDSN]; ok {
		return existing, nil
	}
	db, err := sql.Open("pgx", baseDSN)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	adminDBMap[baseDSN] = db
	return db, nil
}

func createPostgresSchema(t testing.TB, baseDSN, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	adminDB, err := getPostgresAdminDB(baseDSN)
	if err != nil {
		t.Fatalf("open postgres admin connection: %v", err)
	}

	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)); err != nil {
		t.Fatalf("create test schema %q: %v", schema, err)
	}
}

func dropPostgresSchema(baseDSN, schema string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	adminDB, err := getPostgresAdminDB(baseDSN)
	if err != nil {
		return
	}

	_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS "%s" CASCADE`, schema))
}

func withSearchPath(t testing.TB, dsn, schema string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse postgres DSN: %v", err)
		}
		query := parsed.Query()
		query.Set("search_path", schema)
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return dsn + " search_path=" + schema
}

func randomHex(t testing.TB, byteLen int) string {
	t.Helper()
	buf := make([]byte, byteLen)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("generate random bytes: %v", err)
	}
	return hex.EncodeToString(buf)
}
