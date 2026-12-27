// Package storage persists host statistics in SQLite and reads them back.
//
// SQLite suits this workload: write volume is one small row per host per
// sampling interval, the data is naturally a single-writer time series, and
// the whole store is one file an operator can copy, back up, or inspect with
// the sqlite3 CLI. The driver is pure Go (modernc.org/sqlite), so the
// collector still cross-compiles to a static binary with no C toolchain and
// nothing to install on the host.
//
// Timestamps are stored as milliseconds since the Unix epoch — compact,
// integer-sortable, and free of timezone ambiguity. All times handed back
// are UTC.
package storage

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"j-mon/internal/storage/db"

	_ "modernc.org/sqlite"
)

//go:generate go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.32.0 generate

// SchemaVersion is written to PRAGMA user_version. Bump it whenever the
// shape below changes incompatibly; Open refuses to touch a file written by
// a different version rather than failing later on a missing column.
const SchemaVersion = 4

// schemaFiles are all applied on every Open, which is how a database from
// before a table existed gains it. Every statement is idempotent.
//
//go:embed sql/schema/*.sql
var schemaFiles embed.FS

// Store is a handle on the statistics database. It is safe for concurrent
// use: the serving process writes while a CLI reader on the same box reads,
// which is why WAL mode below is not optional.
type Store struct {
	db *sql.DB
	q  *db.Queries
}

// Open opens (creating if needed) the database at path and applies the
// schema. Pass ":memory:" for an ephemeral store, which is what the tests
// use.
func Open(path string) (*Store, error) {
	dsn, err := dsn(path)
	if err != nil {
		return nil, err
	}

	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	// SQLite permits many readers but only one writer. Capping the pool
	// keeps us from parking a pile of connections against a file that can
	// only take one write at a time; busy_timeout in the DSN absorbs the
	// contention that remains.
	conn.SetMaxOpenConns(4)
	conn.SetMaxIdleConns(4)
	conn.SetConnMaxIdleTime(5 * time.Minute)

	if path == ":memory:" {
		// Each pooled connection to ":memory:" would otherwise get its own
		// private, empty database.
		conn.SetMaxOpenConns(1)
		conn.SetMaxIdleConns(1)
		conn.SetConnMaxIdleTime(0)
	}

	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("connect %s: %w", path, err)
	}
	if err := migrate(conn, path); err != nil {
		conn.Close()
		return nil, err
	}
	q, err := db.Prepare(context.Background(), conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("prepare %s: %w", path, err)
	}
	return &Store{db: conn, q: q}, nil
}

// migrate applies the schema to a new database, or verifies that an
// existing one was written by this version.
//
// There is no upgrade path yet, on purpose: while the wire protocol is
// still settling, silently reinterpreting old columns is a worse outcome
// than telling the operator to start a fresh file. That changes the first
// time this holds data anyone minds losing.
func migrate(db *sql.DB, path string) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}

	if version == 0 {
		// Either brand new, or written before versioning existed.
		var tables int
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'samples'`,
		).Scan(&tables); err != nil {
			return fmt.Errorf("inspect database: %w", err)
		}
		if tables > 0 {
			return fmt.Errorf("%s predates schema versioning and cannot be read; "+
				"delete it and let the collector create a new one", path)
		}
	} else if version != SchemaVersion {
		return fmt.Errorf("%s has schema version %d, this collector speaks %d; "+
			"delete it and let the collector create a new one", path, version, SchemaVersion)
	}

	files, err := fs.Glob(schemaFiles, "sql/schema/*.sql")
	if err != nil {
		return fmt.Errorf("list schema: %w", err)
	}
	for _, file := range files {
		ddl, err := schemaFiles.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read schema: %w", err)
		}
		if _, err := db.Exec(string(ddl)); err != nil {
			return fmt.Errorf("apply %s: %w", file, err)
		}
	}
	// PRAGMA does not accept bound parameters; SchemaVersion is a constant.
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, SchemaVersion)); err != nil {
		return fmt.Errorf("record schema version: %w", err)
	}
	return nil
}

func dsn(path string) (string, error) {
	// synchronous=FULL because the collector confirms a sample once its commit
	// returns, and the agent then deletes the only other copy. NORMAL leaves
	// the latest commits in WAL mode for a power cut to undo.
	pragmas := "_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(FULL)" +
		// Take the write lock when a write transaction begins rather than
		// on its first write, so two writers queue instead of deadlocking
		// mid-transaction.
		"&_txlock=immediate"

	if path == ":memory:" {
		return "file::memory:?" + pragmas, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	// The default location lives in a per-user data directory that may not
	// exist yet.
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return "", fmt.Errorf("create database directory: %w", err)
	}
	return "file:" + abs + "?" + pragmas, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return errors.Join(s.q.Close(), s.db.Close()) }

func msOf(t time.Time) int64    { return t.UTC().UnixMilli() }
func timeOf(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func msPtr(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	ms := msOf(*t)
	return &ms
}

func timePtr(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := timeOf(*ms)
	return &t
}
