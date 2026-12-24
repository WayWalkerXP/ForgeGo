package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// MigrationRecord describes one applied schema migration.
type MigrationRecord struct {
	Version   int
	Name      string
	AppliedAt time.Time
}

type migrationFile struct {
	version int
	name    string
	sql     string
}

// Migrate applies all pending embedded SQL migrations in version order.
// Each migration runs atomically inside its own transaction.
func (s *Store) Migrate(ctx context.Context) error {
	migrations, err := loadMigrations(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	return s.applyMigrations(ctx, migrations)
}

// SchemaVersion returns the highest applied schema migration version, or 0 if none.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	if err := s.ensureMigrationsTable(ctx); err != nil {
		return 0, err
	}
	var version int
	if err := s.readDB.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&version); err != nil {
		return 0, fmt.Errorf("reading schema version: %w", err)
	}
	return version, nil
}

// AppliedMigrations returns all applied migrations ordered by version ascending.
func (s *Store) AppliedMigrations(ctx context.Context) ([]MigrationRecord, error) {
	if err := s.ensureMigrationsTable(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(
		ctx,
		"SELECT version, name, applied_at FROM schema_migrations ORDER BY version ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("listing applied migrations: %w", err)
	}
	defer rows.Close()

	var records []MigrationRecord
	for rows.Next() {
		var rec MigrationRecord
		var appliedRaw string
		if err := rows.Scan(&rec.Version, &rec.Name, &appliedRaw); err != nil {
			return nil, fmt.Errorf("scanning migration record: %w", err)
		}
		t, err := parseTime(appliedRaw)
		if err != nil {
			return nil, err
		}
		rec.AppliedAt = t
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating migration records: %w", err)
	}
	return records, nil
}

func (s *Store) ensureMigrationsTable(ctx context.Context) error {
	const ddl = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	applied_at TEXT NOT NULL
);`
	if _, err := s.writeDB.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("creating schema_migrations table: %w", err)
	}
	return nil
}

func (s *Store) applyMigrations(ctx context.Context, migrations []migrationFile) error {
	if err := s.ensureMigrationsTable(ctx); err != nil {
		return err
	}

	maxKnown := 0
	if len(migrations) > 0 {
		maxKnown = migrations[len(migrations)-1].version
	}

	// Verify schema version is not newer than this binary supports.
	var maxApplied int
	if err := s.writeDB.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&maxApplied); err != nil {
		return fmt.Errorf("reading max schema version: %w", err)
	}
	if maxApplied > maxKnown {
		return fmt.Errorf("%w: database at v%d, binary supports up to v%d", ErrSchemaNewer, maxApplied, maxKnown)
	}

	conn, err := s.writeDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquiring writer connection for migrations: %w", err)
	}
	defer conn.Close()

	// Disable foreign keys outside the transaction so table-rebuild migrations
	// (CREATE new -> COPY -> DROP old -> RENAME) preserve child rows safely.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("disabling foreign_keys for migration: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}()

	for _, m := range migrations {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("starting migration %04d_%s: %w", m.version, m.name, err)
		}

		// Re-check inside the IMMEDIATE write transaction so concurrent openers
		// on a fresh database never race to apply the same migration twice.
		var alreadyApplied int
		if err := tx.QueryRowContext(
			ctx,
			"SELECT COUNT(*) FROM schema_migrations WHERE version = ?",
			m.version,
		).Scan(&alreadyApplied); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("checking migration %04d_%s status: %w", m.version, m.name, err)
		}
		if alreadyApplied > 0 {
			_ = tx.Rollback()
			continue
		}

		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("executing migration %04d_%s: %w", m.version, m.name, err)
		}

		if _, err := tx.ExecContext(
			ctx,
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.version,
			m.name,
			formatTime(time.Now().UTC()),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("recording migration %04d_%s: %w", m.version, m.name, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("committing migration %04d_%s: %w", m.version, m.name, err)
		}
	}

	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("re-enabling foreign_keys after migration: %w", err)
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("running foreign_key_check after migration: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return fmt.Errorf("foreign key integrity violation detected after migration")
	}

	return nil
}

func loadMigrations(fsys fs.FS, dir string) ([]migrationFile, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("reading migrations directory %q: %w", dir, err)
	}

	var files []migrationFile
	seen := make(map[int]string)

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, name, err := parseMigrationFilename(entry.Name())
		if err != nil {
			return nil, err
		}
		if prev, exists := seen[version]; exists {
			return nil, fmt.Errorf("duplicate migration version %d (%s and %s)", version, prev, entry.Name())
		}
		seen[version] = entry.Name()

		raw, err := fs.ReadFile(fsys, path.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("reading migration %q: %w", entry.Name(), err)
		}
		files = append(files, migrationFile{
			version: version,
			name:    name,
			sql:     string(raw),
		})
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].version < files[j].version
	})

	return files, nil
}

func parseMigrationFilename(filename string) (int, string, error) {
	base := strings.TrimSuffix(filename, ".sql")
	versionStr, name, found := strings.Cut(base, "_")
	if !found || versionStr == "" || name == "" {
		return 0, "", fmt.Errorf("invalid migration filename %q: expected NNNN_name.sql", filename)
	}
	version, err := strconv.Atoi(versionStr)
	if err != nil || version <= 0 {
		return 0, "", fmt.Errorf("invalid migration version in %q: %w", filename, err)
	}
	return version, name, nil
}
