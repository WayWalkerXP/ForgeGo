package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
)

func TestMigrate_IdempotentAndTracksHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "migrate.sqlite3")

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if ver != 14 {
		t.Fatalf("SchemaVersion = %d, want 14", ver)
	}

	// Re-running Migrate must be a no-op.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}

	applied, err := st.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if len(applied) != 14 {
		t.Fatalf("len(applied) = %d, want 14", len(applied))
	}
	if applied[0].Version != 1 || applied[0].Name != "initial" ||
		applied[1].Version != 2 || applied[1].Name != "audible_and_prompts" ||
		applied[2].Version != 3 || applied[2].Name != "incoming_library_workflow" ||
		applied[3].Version != 4 || applied[3].Name != "audio_stream_info" ||
		applied[4].Version != 5 || applied[4].Name != "duplicate_link" ||
		applied[5].Version != 6 || applied[5].Name != "proposal_acknowledged" ||
		applied[6].Version != 7 || applied[6].Name != "archive_reviewed" ||
		applied[7].Version != 8 || applied[7].Name != "duplicate_upgrade_options" ||
		applied[8].Version != 9 || applied[8].Name != "incoming_track_overrides" ||
		applied[9].Version != 10 || applied[9].Name != "library_health_and_normalize" ||
		applied[10].Version != 11 || applied[10].Name != "library_duplicates" ||
		applied[11].Version != 12 || applied[11].Name != "duplicate_disposition_ops" ||
		applied[12].Version != 13 || applied[12].Name != "ignored_pair_rationale" ||
		applied[13].Version != 14 || applied[13].Name != "series_tracking" {
		t.Errorf("unexpected migration records: %+v", applied)
	}
	if applied[0].AppliedAt.IsZero() {
		t.Error("expected non-zero AppliedAt timestamp")
	}
}

func TestMigrate_IncrementalAndRollbackOnFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "incremental.sqlite3")

	st, err := Open(ctx, dbPath, WithSkipMigrate())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ver, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion before migrate: %v", err)
	}
	if ver != 0 {
		t.Fatalf("SchemaVersion before migrate = %d, want 0", ver)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("initial Migrate: %v", err)
	}

	// Apply a failing migration 11 and confirm rollback leaves schema at v10 without creating the table.
	failing := []migrationFile{
		{version: 1, name: "initial", sql: "SELECT 1;"},
		{version: 2, name: "audible_and_prompts", sql: "SELECT 1;"},
		{version: 3, name: "incoming_library_workflow", sql: "SELECT 1;"},
		{version: 4, name: "audio_stream_info", sql: "SELECT 1;"},
		{version: 5, name: "duplicate_link", sql: "SELECT 1;"},
		{version: 6, name: "proposal_acknowledged", sql: "SELECT 1;"},
		{version: 7, name: "archive_reviewed", sql: "SELECT 1;"},
		{version: 8, name: "duplicate_upgrade_options", sql: "SELECT 1;"},
		{version: 9, name: "incoming_track_overrides", sql: "SELECT 1;"},
		{version: 10, name: "library_health_and_normalize", sql: "SELECT 1;"},
		{version: 11, name: "library_duplicates", sql: "SELECT 1;"},
		{version: 12, name: "duplicate_disposition_ops", sql: "SELECT 1;"},
		{version: 13, name: "ignored_pair_rationale", sql: "SELECT 1;"},
		{version: 14, name: "series_tracking", sql: "SELECT 1;"},
		{version: 15, name: "broken", sql: "CREATE TABLE should_rollback (id INTEGER PRIMARY KEY); THIS IS INVALID SQL;"},
	}
	if err := st.applyMigrations(ctx, failing); err == nil {
		t.Fatal("expected error from broken migration, got nil")
	}

	ver, err = st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion after rollback: %v", err)
	}
	if ver != 14 {
		t.Fatalf("SchemaVersion after failed migration = %d, want 14", ver)
	}

	var tableCount int
	if err := st.readDB.QueryRowContext(
		ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='should_rollback'",
	).Scan(&tableCount); err != nil {
		t.Fatalf("checking rolled-back table: %v", err)
	}
	if tableCount != 0 {
		t.Fatalf("expected rolled-back table not to exist, got count=%d", tableCount)
	}

	// Now apply a valid v13 migration.
	valid := []migrationFile{
		{version: 1, name: "initial", sql: "SELECT 1;"},
		{version: 2, name: "audible_and_prompts", sql: "SELECT 1;"},
		{version: 3, name: "incoming_library_workflow", sql: "SELECT 1;"},
		{version: 4, name: "audio_stream_info", sql: "SELECT 1;"},
		{version: 5, name: "duplicate_link", sql: "SELECT 1;"},
		{version: 6, name: "proposal_acknowledged", sql: "SELECT 1;"},
		{version: 7, name: "archive_reviewed", sql: "SELECT 1;"},
		{version: 8, name: "duplicate_upgrade_options", sql: "SELECT 1;"},
		{version: 9, name: "incoming_track_overrides", sql: "SELECT 1;"},
		{version: 10, name: "library_health_and_normalize", sql: "SELECT 1;"},
		{version: 11, name: "library_duplicates", sql: "SELECT 1;"},
		{version: 12, name: "duplicate_disposition_ops", sql: "SELECT 1;"},
		{version: 13, name: "ignored_pair_rationale", sql: "SELECT 1;"},
		{version: 14, name: "series_tracking", sql: "SELECT 1;"},
		{version: 15, name: "extra_table", sql: "CREATE TABLE extra_table (id TEXT PRIMARY KEY, payload TEXT NOT NULL);"},
	}
	if err := st.applyMigrations(ctx, valid); err != nil {
		t.Fatalf("valid v15 migration failed: %v", err)
	}
	ver, err = st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion after v15: %v", err)
	}
	if ver != 15 {
		t.Fatalf("SchemaVersion = %d, want 15", ver)
	}

	// Running Migrate with only v14 known must return ErrSchemaNewer rather than downgrading.
	if err := st.Migrate(ctx); !errors.Is(err, ErrSchemaNewer) {
		t.Fatalf("Migrate on newer DB err = %v, want ErrSchemaNewer", err)
	}
}

func TestLoadMigrations_ValidationErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files fstest.MapFS
	}{
		{
			name: "missing underscore separator",
			files: fstest.MapFS{
				"migrations/0001.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
			},
		},
		{
			name: "non-numeric version",
			files: fstest.MapFS{
				"migrations/abc_init.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
			},
		},
		{
			name: "duplicate version numbers",
			files: fstest.MapFS{
				"migrations/0001_first.sql":  &fstest.MapFile{Data: []byte("SELECT 1;")},
				"migrations/0001_second.sql": &fstest.MapFile{Data: []byte("SELECT 2;")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadMigrations(tt.files, "migrations"); err == nil {
				t.Fatal("expected loadMigrations error, got nil")
			}
		})
	}
}

func TestMigrate_ConcurrentOpenersOnFreshDB(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "concurrent-init.sqlite3")

	const openers = 8
	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		errCh = make(chan error, openers)
	)

	for i := range openers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			st, err := Open(ctx, dbPath)
			if err != nil {
				errCh <- fmt.Errorf("opener %d: %w", id, err)
				return
			}
			defer st.Close()

			ver, err := st.SchemaVersion(ctx)
			if err != nil {
				errCh <- fmt.Errorf("opener %d schema version: %w", id, err)
				return
			}
			if ver != 14 {
				errCh <- fmt.Errorf("opener %d schema version = %d, want 14", id, ver)
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent migration opener failed: %v", err)
	}
}
