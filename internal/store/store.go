// Package store provides ReleasePlane's durable SQLite state store.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const timestampLayout = time.RFC3339Nano

// Store owns a SQLite database. All mutations use explicit transactions and
// SQLite is configured for durable WAL-backed writes.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens or creates a store and applies all migrations.
func Open(path string) (*Store, error) {
	return OpenContext(context.Background(), path)
}

// OpenContext opens or creates a store and applies all migrations.
func OpenContext(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: database path is required", ErrInvalid)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// One connection guarantees that connection-local pragmas such as
	// foreign_keys apply to every operation. SQLite still provides durable
	// concurrency between this process and readers through WAL.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db, now: time.Now}
	if err := s.configure(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) configure(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = FULL",
	}
	for _, statement := range pragmas {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("configure sqlite (%s): %w", statement, err)
		}
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping sqlite: %w", err)
	}
	return nil
}

// Close releases the database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

type migration struct {
	version    int
	statements []string
}

var migrations = []migration{
	{
		version: 1,
		statements: []string{
			`CREATE TABLE projects (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				repository_path TEXT NOT NULL,
				manifest_path TEXT NOT NULL DEFAULT '',
				default_branch TEXT NOT NULL,
				forge TEXT NOT NULL,
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE runs (
				id TEXT PRIMARY KEY,
				project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
				status TEXT NOT NULL CHECK (status IN (
					'queued', 'preparing', 'reviewing', 'repairing', 'testing',
					'awaiting_approval', 'merging', 'deploying', 'verifying',
					'cancelling', 'succeeded', 'failed', 'cancelled', 'interrupted'
				)),
				trigger_name TEXT NOT NULL DEFAULT '',
				base_sha TEXT NOT NULL DEFAULT '',
				head_sha TEXT NOT NULL DEFAULT '',
				tested_tree_sha TEXT NOT NULL DEFAULT '',
				artifact_digest TEXT NOT NULL DEFAULT '',
				merge_sha TEXT NOT NULL DEFAULT '',
				error_message TEXT NOT NULL DEFAULT '',
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL,
				started_at TEXT,
				updated_at TEXT NOT NULL,
				finished_at TEXT
			)`,
			`CREATE INDEX runs_project_created_idx ON runs(project_id, created_at DESC, id DESC)`,
			`CREATE INDEX runs_status_idx ON runs(status)`,
			`CREATE TABLE steps (
				run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
				id TEXT NOT NULL,
				name TEXT NOT NULL,
				position INTEGER NOT NULL CHECK (position >= 0),
				status TEXT NOT NULL CHECK (status IN (
					'queued', 'running', 'succeeded', 'failed', 'skipped',
					'cancelled', 'interrupted'
				)),
				attempt INTEGER NOT NULL CHECK (attempt >= 0),
				required INTEGER NOT NULL CHECK (required IN (0, 1)),
				error_message TEXT NOT NULL DEFAULT '',
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL,
				started_at TEXT,
				updated_at TEXT NOT NULL,
				finished_at TEXT,
				PRIMARY KEY (run_id, id)
			)`,
			`CREATE INDEX steps_run_position_idx ON steps(run_id, position, id)`,
			`CREATE TABLE events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				project_id TEXT REFERENCES projects(id) ON DELETE CASCADE,
				run_id TEXT REFERENCES runs(id) ON DELETE CASCADE,
				type TEXT NOT NULL,
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL
			)`,
			`CREATE INDEX events_run_id_idx ON events(run_id, id)`,
			`CREATE INDEX events_project_id_idx ON events(project_id, id)`,
			`CREATE TABLE approvals (
				id TEXT PRIMARY KEY,
				run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
				step_id TEXT NOT NULL DEFAULT '',
				environment TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled')),
				requested_at TEXT NOT NULL,
				resolved_at TEXT,
				resolved_by TEXT NOT NULL DEFAULT '',
				comment TEXT NOT NULL DEFAULT '',
				payload TEXT NOT NULL
			)`,
			`CREATE INDEX approvals_run_status_idx ON approvals(run_id, status, requested_at)`,
			`CREATE TABLE deployment_receipts (
				id TEXT PRIMARY KEY,
				run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
				environment TEXT NOT NULL,
				adapter TEXT NOT NULL,
				status TEXT NOT NULL CHECK (status IN ('started', 'succeeded', 'failed')),
				base_sha TEXT NOT NULL DEFAULT '',
				head_sha TEXT NOT NULL DEFAULT '',
				tested_tree_sha TEXT NOT NULL DEFAULT '',
				artifact_digest TEXT NOT NULL DEFAULT '',
				merge_sha TEXT NOT NULL DEFAULT '',
				deployed_sha TEXT NOT NULL DEFAULT '',
				verified INTEGER NOT NULL CHECK (verified IN (0, 1)),
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL,
				verified_at TEXT
			)`,
			`CREATE INDEX deployment_receipts_run_created_idx ON deployment_receipts(run_id, created_at, id)`,
		},
	},
	{
		version: 2,
		statements: []string{
			`ALTER TABLE deployment_receipts RENAME TO deployment_receipts_v1`,
			`CREATE TABLE deployment_receipts (
				id TEXT PRIMARY KEY,
				run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
				environment TEXT NOT NULL,
				adapter TEXT NOT NULL,
				status TEXT NOT NULL CHECK (status IN ('started', 'succeeded', 'failed', 'interrupted')),
				base_sha TEXT NOT NULL DEFAULT '',
				head_sha TEXT NOT NULL DEFAULT '',
				tested_tree_sha TEXT NOT NULL DEFAULT '',
				artifact_digest TEXT NOT NULL DEFAULT '',
				merge_sha TEXT NOT NULL DEFAULT '',
				deployed_sha TEXT NOT NULL DEFAULT '',
				verified INTEGER NOT NULL CHECK (verified IN (0, 1)),
				payload TEXT NOT NULL,
				created_at TEXT NOT NULL,
				verified_at TEXT
			)`,
			`INSERT INTO deployment_receipts (
				id, run_id, environment, adapter, status, base_sha, head_sha, tested_tree_sha,
				artifact_digest, merge_sha, deployed_sha, verified, payload, created_at, verified_at
			) SELECT
				id, run_id, environment, adapter, status, base_sha, head_sha, tested_tree_sha,
				artifact_digest, merge_sha, deployed_sha, verified, payload, created_at, verified_at
			FROM deployment_receipts_v1`,
			`DROP TABLE deployment_receipts_v1`,
			`CREATE INDEX deployment_receipts_run_created_idx ON deployment_receipts(run_id, created_at, id)`,
		},
	},
}

// Migrate applies pending schema migrations transactionally. It is safe to call
// repeatedly.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}

	var current int
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return fmt.Errorf("read migration version: %w", err)
	}
	latest := 0
	if len(migrations) != 0 {
		latest = migrations[len(migrations)-1].version
	}
	if current > latest {
		return fmt.Errorf("%w: database schema version %d is newer than supported version %d", ErrConflict, current, latest)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		for _, statement := range m.statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("apply migration %d: %w", m.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)",
			m.version, formatTime(s.clock())); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
		current = m.version
	}
	return nil
}

func (s *Store) clock() time.Time {
	return s.now().UTC().Round(0)
}

func formatTime(t time.Time) string {
	return t.UTC().Round(0).Format(timestampLayout)
}

func formatOptionalTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatTime(*t)
}

func parseTime(value string) (time.Time, error) {
	t, err := time.Parse(timestampLayout, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse timestamp %q: %w", value, err)
	}
	return t.UTC(), nil
}

func parseOptionalTime(value sql.NullString) (*time.Time, error) {
	if !value.Valid {
		return nil, nil
	}
	t, err := parseTime(value.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func normalizeTime(value time.Time, fallback time.Time) time.Time {
	if value.IsZero() {
		value = fallback
	}
	return value.UTC().Round(0)
}

func normalizeOptionalTime(value *time.Time) *time.Time {
	if value == nil || value.IsZero() {
		return nil
	}
	t := value.UTC().Round(0)
	return &t
}

func normalizeJSON(value json.RawMessage) (json.RawMessage, error) {
	if len(value) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid(value) {
		return nil, fmt.Errorf("%w: payload is not valid JSON", ErrInvalid)
	}
	return append(json.RawMessage(nil), value...), nil
}

func classifyWriteError(operation string, err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unique constraint") ||
		strings.Contains(lower, "primary key") {
		return fmt.Errorf("%w: %s: %v", ErrConflict, operation, err)
	}
	if strings.Contains(lower, "constraint failed") ||
		strings.Contains(lower, "foreign key constraint") {
		return fmt.Errorf("%w: %s: %v", ErrInvalid, operation, err)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func rollback(tx *sql.Tx) {
	_ = tx.Rollback()
}
