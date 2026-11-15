// Package db owns the SQLite store: schema migrations and typed queries.
package db

import (
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const schemaVersion = 2

type Store struct {
	db *sql.DB

	// Invoked after any write to the templates table so the API layer can
	// drop its in-memory listing snapshot. Set via SetTemplatesChangedHook.
	templatesChanged func()
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer. A single connection avoids the SQLITE_BUSY
	// class of bugs entirely and is far beyond this workload's throughput.
	sqlDB.SetMaxOpenConns(1)
	if err := sqlDB.Ping(); err != nil {
		return nil, err
	}
	s := &Store{db: sqlDB}
	if err := s.migrate(); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v >= schemaVersion {
		return nil
	}
	if v == 0 {
		if _, err := s.db.Exec(schemaSQL); err != nil {
			return err
		}
		// schema.sql is written for the latest version — fresh installs skip
		// the chained migrations below entirely.
	} else if v < 2 {
		// v1 -> v2: storefront merchandising columns (see internal/merchsync).
		for _, stmt := range []string{
			`ALTER TABLE templates ADD COLUMN active INTEGER NOT NULL DEFAULT 1`,
			`ALTER TABLE templates ADD COLUMN thumb_url TEXT NOT NULL DEFAULT ''`,
		} {
			if _, err := s.db.Exec(stmt); err != nil {
				return err
			}
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return err
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }
