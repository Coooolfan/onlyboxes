package migrations

import "embed"

// SQLite contains goose migration files for SQLite.
//
//go:embed sqlite/*.sql
var SQLite embed.FS

// Postgres contains goose migration files for PostgreSQL.
//
//go:embed postgres/*.sql
var Postgres embed.FS
