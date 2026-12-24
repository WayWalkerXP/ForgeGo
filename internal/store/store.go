// Package store implements persistent SQLite storage for forge using pure-Go
// modernc.org/sqlite with WAL mode, embedded SQL migrations, and typed CRUD helpers.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	// timestampLayout is fixed-width UTC RFC3339 with microsecond precision so
	// timestamps are both human-readable and lexicographically sortable in SQLite.
	timestampLayout = "2006-01-02T15:04:05.000000Z"

	defaultBusyTimeout = 5 * time.Second
)

var (
	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("record not found")
	// ErrConflict is returned when an insert or update violates a uniqueness constraint.
	ErrConflict = errors.New("record conflict")
	// ErrInvalidInput is returned when a caller passes invalid entity fields.
	ErrInvalidInput = errors.New("invalid input")
	// ErrSchemaNewer is returned when the database schema version exceeds what this binary knows.
	ErrSchemaNewer = errors.New("database schema version is newer than supported")
)

// Option configures Store behavior during Open.
type Option func(*openOptions)

type openOptions struct {
	busyTimeout  time.Duration
	maxReadConns int
	skipMigrate  bool
}

// WithBusyTimeout sets the SQLite busy_timeout duration on all connections.
func WithBusyTimeout(d time.Duration) Option {
	return func(o *openOptions) {
		if d >= 0 {
			o.busyTimeout = d
		}
	}
}

// WithMaxReadConns sets the maximum number of concurrent read connections for file-backed stores.
func WithMaxReadConns(n int) Option {
	return func(o *openOptions) {
		if n > 0 {
			o.maxReadConns = n
		}
	}
}

// WithSkipMigrate opens the database without automatically running pending migrations.
func WithSkipMigrate() Option {
	return func(o *openOptions) {
		o.skipMigrate = true
	}
}

// Store wraps SQLite read and write connection pools.
//
// File-backed databases use WAL mode with a single-connection writer pool and a
// bounded multi-connection read-only pool so concurrent readers never stall writers
// and concurrent writers serialize cleanly without lock storms.
type Store struct {
	path     string
	inMemory bool
	writeDB  *sql.DB
	readDB   *sql.DB
}

// Open opens (or creates) a SQLite database at path, configures WAL mode and
// pragmas, and runs embedded migrations unless WithSkipMigrate is passed.
func Open(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: database path must not be empty", ErrInvalidInput)
	}

	cfg := openOptions{
		busyTimeout:  defaultBusyTimeout,
		maxReadConns: max(4, runtime.NumCPU()),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	inMemory := path == ":memory:" || strings.Contains(path, "mode=memory")
	if !inMemory && !strings.HasPrefix(path, "file:") {
		absPath, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolving database path %q: %w", path, err)
		}
		path = absPath
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("creating database directory: %w", err)
		}
	}

	writeDSN := buildDSN(path, inMemory, cfg.busyTimeout, false)
	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("opening write database: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	if err := writeDB.PingContext(ctx); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("pinging write database: %w", err)
	}

	if !inMemory {
		if err := ensureWALMode(ctx, writeDB, cfg.busyTimeout); err != nil {
			_ = writeDB.Close()
			return nil, err
		}
	}

	readDB := writeDB
	if !inMemory {
		readDSN := buildDSN(path, false, cfg.busyTimeout, true)
		readDB, err = sql.Open("sqlite", readDSN)
		if err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("opening read database: %w", err)
		}
		readDB.SetMaxOpenConns(cfg.maxReadConns)
		readDB.SetMaxIdleConns(cfg.maxReadConns)
		readDB.SetConnMaxLifetime(5 * time.Minute)
		readDB.SetConnMaxIdleTime(1 * time.Minute)

		if err := readDB.PingContext(ctx); err != nil {
			_ = readDB.Close()
			_ = writeDB.Close()
			return nil, fmt.Errorf("pinging read database: %w", err)
		}
	}

	s := &Store{
		path:     path,
		inMemory: inMemory,
		writeDB:  writeDB,
		readDB:   readDB,
	}

	if !cfg.skipMigrate {
		if err := s.Migrate(ctx); err != nil {
			_ = s.Close()
			return nil, err
		}
	}

	return s, nil
}

// Close closes the underlying database connection pools.
func (s *Store) Close() error {
	var errs []error
	if s.readDB != nil && s.readDB != s.writeDB {
		if err := s.readDB.Close(); err != nil {
			errs = append(errs, fmt.Errorf("closing read pool: %w", err))
		}
	}
	if s.writeDB != nil {
		if err := s.writeDB.Close(); err != nil {
			errs = append(errs, fmt.Errorf("closing write pool: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Ping verifies connectivity on both write and read pools.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.writeDB.PingContext(ctx); err != nil {
		return fmt.Errorf("pinging writer: %w", err)
	}
	if s.readDB != s.writeDB {
		if err := s.readDB.PingContext(ctx); err != nil {
			return fmt.Errorf("pinging reader: %w", err)
		}
	}
	return nil
}

// Path returns the resolved database path.
func (s *Store) Path() string {
	return s.path
}

// JournalMode reports the active SQLite journal_mode pragma.
func (s *Store) JournalMode(ctx context.Context) (string, error) {
	var mode string
	if err := s.readDB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return "", fmt.Errorf("querying journal_mode: %w", err)
	}
	return strings.ToLower(mode), nil
}

// ForeignKeysEnabled reports whether PRAGMA foreign_keys is active on the writer pool.
func (s *Store) ForeignKeysEnabled(ctx context.Context) (bool, error) {
	var enabled int
	if err := s.writeDB.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&enabled); err != nil {
		return false, fmt.Errorf("querying foreign_keys: %w", err)
	}
	return enabled == 1, nil
}

func ensureWALMode(ctx context.Context, db *sql.DB, timeout time.Duration) error {
	deadline := time.Now().Add(max(timeout, time.Second))
	for {
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err == nil && strings.EqualFold(mode, "wal") {
			return nil
		}

		err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode)
		if err == nil {
			if strings.EqualFold(mode, "wal") {
				return nil
			}
			return fmt.Errorf("expected WAL journal mode, got %q", mode)
		}
		if !isSQLiteBusy(err) || time.Now().After(deadline) {
			return fmt.Errorf("enabling WAL mode: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("enabling WAL mode: %w", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func isSQLiteBusy(err error) bool {
	if sqlErr, ok := errors.AsType[*sqlite.Error](err); ok {
		code := sqlErr.Code()
		return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
	}
	return false
}

func buildDSN(path string, inMemory bool, busyTimeout time.Duration, readOnly bool) string {
	params := url.Values{}
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	params.Add("_pragma", "foreign_keys(ON)")
	params.Add("_pragma", "temp_store(MEMORY)")
	if !inMemory {
		params.Add("_pragma", "synchronous(NORMAL)")
	}
	if readOnly {
		params.Add("_pragma", "query_only(ON)")
	} else {
		params.Add("_txlock", "immediate")
	}

	if strings.HasPrefix(path, "file:") {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		return path + sep + params.Encode()
	}

	if inMemory {
		return "file::memory:?" + params.Encode()
	}

	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: params.Encode(),
	}
	return u.String()
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(timestampLayout)
}

func formatNullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return formatTime(*t)
}

func parseTime(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(timestampLayout, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("parsing timestamp %q", raw)
}

func parseNullTime(raw sql.NullString) (*time.Time, error) {
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	t, err := parseTime(raw.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func mapWriteError(err error) error {
	if err == nil {
		return nil
	}
	if sqlErr, ok := errors.AsType[*sqlite.Error](err); ok {
		switch sqlErr.Code() {
		case sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE:
			return fmt.Errorf("%w: %w", ErrConflict, err)
		case sqlite3.SQLITE_CONSTRAINT_CHECK, sqlite3.SQLITE_CONSTRAINT_NOTNULL, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
			return fmt.Errorf("%w: %w", ErrInvalidInput, err)
		}
	}
	return err
}
