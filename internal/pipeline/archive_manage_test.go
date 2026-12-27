package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestPipeline_ArchiveListMatchAndSafeDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			ArchiveDir:  archDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
	}
	pipe := pipeline.New(cfg, st, nil)

	// 1. Shelved book in library_dir + multi-track folder archived in archive_dir linked via convert operation.
	shelvedRel := "Brandon Sanderson/Mistborn/Mistborn.m4b"
	shelvedFull := filepath.Join(libDir, filepath.FromSlash(shelvedRel))
	writeDummyFile(t, shelvedFull, []byte("shelved-m4b-content"))

	bookID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionShelved,
		RelativePath: shelvedRel,
		Author:       "Brandon Sanderson",
		Title:        "Mistborn",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	archAuthorDir := filepath.Join(archDir, "Brandon Sanderson")
	archBookDir := filepath.Join(archAuthorDir, "Mistborn MP3s")
	writeDummyFile(t, filepath.Join(archBookDir, "01.mp3"), []byte("track-one"))
	writeDummyFile(t, filepath.Join(archBookDir, "02.mp3"), []byte("track-two"))

	afterSnap, _ := json.Marshal(pipeline.ConvertSnapshot{
		SourcePath:  filepath.Join(inDir, "Brandon Sanderson", "Mistborn MP3s"),
		OutputPath:  filepath.Join(outDir, "Mistborn.m4b"),
		ArchivePath: archBookDir,
		Codec:       "aac",
	})
	if _, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:    bookID,
		Operation:  store.OperationConvert,
		Source:     store.SourceAuto,
		AfterJSON:  string(afterSnap),
	}); err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}

	// 2. Unmatched raw zip archive sitting in archive_dir.
	zipPath := filepath.Join(archDir, "old_upload.zip")
	writeDummyFile(t, zipPath, []byte("PK-dummy-zip"))

	if count := pipe.CountArchiveEntries(); count != 2 {
		t.Fatalf("CountArchiveEntries = %d, want 2", count)
	}

	entries, err := pipe.ListArchiveEntries(ctx)
	if err != nil {
		t.Fatalf("ListArchiveEntries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(entries))
	}

	var matchedEntry, zipEntry *pipeline.ArchiveEntry
	for i := range entries {
		if entries[i].IsFolder {
			matchedEntry = &entries[i]
		} else if entries[i].IsArchiveFile {
			zipEntry = &entries[i]
		}
	}
	if matchedEntry == nil || zipEntry == nil {
		t.Fatalf("expected both folder entry and zip entry, got %+v", entries)
	}
	if matchedEntry.MatchedBook == nil || matchedEntry.MatchedBook.ForgeID != bookID {
		t.Fatalf("expected matched book %s, got %+v", bookID, matchedEntry.MatchedBook)
	}
	if !matchedEntry.ShelvedExists || matchedEntry.ShelvedPath != shelvedFull {
		t.Fatalf("expected ShelvedExists=true path=%q, got exists=%v path=%q", shelvedFull, matchedEntry.ShelvedExists, matchedEntry.ShelvedPath)
	}
	if matchedEntry.TrackCount != 2 || matchedEntry.MatchSource != "convert_op" {
		t.Errorf("unexpected matched entry details: %+v", matchedEntry)
	}
	if zipEntry.MatchedBook != nil || zipEntry.ShelvedExists {
		t.Errorf("expected zip entry unmatched, got %+v", zipEntry)
	}

	// Deleting archived folder removes folder + empty parent dir in archive_dir,
	// while keeping shelved library file, SQLite book, and archive_dir root intact.
	deleted, err := pipe.DeleteArchiveEntry(ctx, matchedEntry.EntryID)
	if err != nil {
		t.Fatalf("DeleteArchiveEntry: %v", err)
	}
	if deleted.EntryID != matchedEntry.EntryID {
		t.Errorf("deleted.EntryID = %q, want %q", deleted.EntryID, matchedEntry.EntryID)
	}
	if _, err := os.Stat(archBookDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected archived folder removed, stat err = %v", err)
	}
	if _, err := os.Stat(archAuthorDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected empty parent dir pruned inside archive_dir, stat err = %v", err)
	}
	if _, err := os.Stat(archDir); err != nil {
		t.Fatalf("archive_dir root must remain intact: %v", err)
	}
	if _, err := os.Stat(shelvedFull); err != nil {
		t.Fatalf("shelved library file must remain untouched: %v", err)
	}
	if _, err := st.GetBook(ctx, bookID); err != nil {
		t.Fatalf("SQLite book must remain untouched: %v", err)
	}
	if count := pipe.CountArchiveEntries(); count != 1 {
		t.Fatalf("CountArchiveEntries after delete = %d, want 1", count)
	}

	// Unknown or path-traversal entry IDs must return ErrNotFound.
	if _, err := pipe.DeleteArchiveEntry(ctx, "../library/Brandon Sanderson/Mistborn/Mistborn.m4b"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for traversal ID, got %v", err)
	}

	// Test Reviewed toggle and DeleteReviewedArchiveEntries batch deletion.
	keepPath := filepath.Join(archDir, "keep_unreviewed.mp3")
	writeDummyFile(t, keepPath, []byte("keep-bytes"))
	keepID := pipeline.ArchiveEntryID("keep_unreviewed.mp3")

	toggled, err := pipe.ToggleArchiveEntryReviewed(ctx, zipEntry.EntryID, nil)
	if err != nil {
		t.Fatalf("ToggleArchiveEntryReviewed: %v", err)
	}
	if !toggled.Reviewed {
		t.Fatalf("expected zip entry marked reviewed")
	}

	// Unreviewed item stays untouched while reviewed zip gets deleted.
	delCount, freedBytes, err := pipe.DeleteReviewedArchiveEntries(ctx)
	if err != nil {
		t.Fatalf("DeleteReviewedArchiveEntries: %v", err)
	}
	if delCount != 1 || freedBytes != int64(len("PK-dummy-zip")) {
		t.Fatalf("DeleteReviewedArchiveEntries = (%d, %d), want (1, %d)", delCount, freedBytes, len("PK-dummy-zip"))
	}
	if _, err := os.Stat(zipPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected reviewed zip deleted, stat err = %v", err)
	}
	if _, err := os.Stat(keepPath); err != nil {
		t.Fatalf("expected unreviewed file untouched: %v", err)
	}
	if rev, err := st.IsArchiveReviewed(ctx, zipEntry.EntryID); err != nil || rev {
		t.Fatalf("expected review row cleared after bulk delete, got reviewed=%v err=%v", rev, err)
	}
	if _, err := pipe.GetArchiveEntry(ctx, keepID); err != nil {
		t.Fatalf("expected keep entry still discoverable: %v", err)
	}
}

func TestPipeline_HoldingDuplicatesBucketAndIsolatedReviews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	dupDir := filepath.Join(inDir, "duplicates") // default EffectiveDuplicatesDir
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, dupDir, libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			ArchiveDir:  archDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
	}
	pipe := pipeline.New(cfg, st, nil)

	// Shelved book + duplicate conflict pointing at duplicates_dir.
	shelvedRel := "Andy Weir/The Martian/The Martian.m4b"
	shelvedFull := filepath.Join(libDir, filepath.FromSlash(shelvedRel))
	writeDummyFile(t, shelvedFull, []byte("shelved-martian"))
	bookID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionShelved,
		RelativePath: shelvedRel,
		Author:       "Andy Weir",
		Title:        "The Martian",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// Put the exact same filename in BOTH archive_dir and duplicates_dir to prove EntryID & review isolation.
	archFile := filepath.Join(archDir, "SameName.mp3")
	dupFile := filepath.Join(dupDir, "SameName.mp3")
	writeDummyFile(t, archFile, []byte("arch-copy"))
	writeDummyFile(t, dupFile, []byte("dup-copy-123"))

	if _, err := st.CreateDuplicateConflict(ctx, store.DuplicateConflict{
		ForgeID: bookID,
		PathA:   shelvedFull,
		PathB:   dupFile,
	}); err != nil {
		t.Fatalf("CreateDuplicateConflict: %v", err)
	}

	archID := pipeline.HoldingEntryID(pipeline.HoldingBucketArchive, "SameName.mp3")
	dupID := pipeline.HoldingEntryID(pipeline.HoldingBucketDuplicates, "SameName.mp3")
	if archID == dupID {
		t.Fatalf("expected distinct HoldingEntryID across buckets, both = %q", archID)
	}

	if got := pipe.CountHoldingEntries(pipeline.HoldingBucketArchive); got != 1 {
		t.Fatalf("CountHoldingEntries(archive) = %d, want 1", got)
	}
	if got := pipe.CountHoldingEntries(pipeline.HoldingBucketDuplicates); got != 1 {
		t.Fatalf("CountHoldingEntries(duplicates) = %d, want 1", got)
	}

	dupEntries, err := pipe.ListHoldingEntries(ctx, pipeline.HoldingBucketDuplicates)
	if err != nil || len(dupEntries) != 1 {
		t.Fatalf("ListHoldingEntries(duplicates) = (%d, %v), want 1", len(dupEntries), err)
	}
	if dupEntries[0].MatchedBook == nil || dupEntries[0].MatchedBook.ForgeID != bookID || dupEntries[0].MatchSource != "duplicate_conflict" {
		t.Fatalf("expected duplicate_conflict match to %s, got %+v", bookID, dupEntries[0])
	}

	// Mark BOTH archive and duplicate entries reviewed; delete reviewed in duplicates ONLY.
	if _, err := pipe.ToggleHoldingEntryReviewed(ctx, pipeline.HoldingBucketArchive, archID, nil); err != nil {
		t.Fatalf("toggle archive: %v", err)
	}
	if _, err := pipe.ToggleHoldingEntryReviewed(ctx, pipeline.HoldingBucketDuplicates, dupID, nil); err != nil {
		t.Fatalf("toggle duplicate: %v", err)
	}

	delCount, freed, err := pipe.DeleteReviewedHoldingEntries(ctx, pipeline.HoldingBucketDuplicates)
	if err != nil || delCount != 1 || freed != int64(len("dup-copy-123")) {
		t.Fatalf("DeleteReviewedHoldingEntries(duplicates) = (%d, %d, %v), want (1, %d, nil)", delCount, freed, err, len("dup-copy-123"))
	}
	if _, err := os.Stat(dupFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected duplicate file deleted, stat err = %v", err)
	}
	if _, err := os.Stat(archFile); err != nil {
		t.Fatalf("expected archive file untouched: %v", err)
	}
	if rev, err := st.IsArchiveReviewed(ctx, archID); err != nil || !rev {
		t.Fatalf("expected archive reviewed flag preserved after deleting duplicates, got rev=%v err=%v", rev, err)
	}
}
