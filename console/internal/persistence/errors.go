package persistence

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const pgUniqueViolationCode = "23505"

// IsUniqueViolation reports whether err is a primary-key or unique-constraint
// violation from either SQLite or PostgreSQL.
func IsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == pgUniqueViolationCode
	}

	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() {
		case sqlite3.SQLITE_CONSTRAINT, sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return true
		}
	}

	return false
}

// IsUniqueConstraintViolation reports whether err is a unique violation for a
// specific named constraint/index, with optional column hints for SQLite error
// messages that report column names instead of index names.
func IsUniqueConstraintViolation(err error, constraintName string, sqliteHints ...string) bool {
	if err == nil {
		return false
	}

	target := strings.ToLower(strings.TrimSpace(constraintName))

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Code != pgUniqueViolationCode {
			return false
		}
		if target == "" {
			return true
		}
		return strings.EqualFold(pgErr.ConstraintName, target)
	}

	lower := strings.ToLower(err.Error())
	if target != "" && strings.Contains(lower, target) {
		return true
	}
	for _, hint := range sqliteHints {
		h := strings.ToLower(strings.TrimSpace(hint))
		if h != "" && strings.Contains(lower, h) {
			return true
		}
	}
	return false
}
