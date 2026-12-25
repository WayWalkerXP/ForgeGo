package pipeline_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func createTestM4B(t *testing.T, path, title, album, artist, series, seriesPart, asin string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "1",
		"-c:a", "aac",
		"-b:a", "64k",
		"-f", "ipod",
		path,
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg creating %s: %v (%s)", path, err, string(out))
	}
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(context.Background(), path, media.TagPatch{
		Author:      strPtr(artist),
		Title:       strPtr(title),
		Album:       strPtr(album),
		Series:      strPtr(series),
		SeriesIndex: strPtr(seriesPart),
		AudibleASIN: strPtr(asin),
	}, true); err != nil {
		t.Fatalf("tagging test M4B %s: %v", path, err)
	}
}

func TestPipeline_SyncLibrary_SidecarFastPathMoveAndMissing(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	base := t.TempDir()
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	bookDir := filepath.Join(libDir, "Frank Herbert", "Dune", "01 - Dune")
	bookPath := filepath.Join(bookDir, "Dune.m4b")
	createTestM4B(t, bookPath, "Dune", "Dune", "Frank Herbert", "Dune", "1", "B000000001")

	// Also add an anomalous folder with 2 .m4b files to ensure SyncLibrary warns and skips cleanly.
	anomDir := filepath.Join(libDir, "Anomalous", "TwoBooks")
	createTestM4B(t, filepath.Join(anomDir, "A.m4b"), "A", "A", "Auth", "", "", "")
	createTestM4B(t, filepath.Join(anomDir, "B.m4b"), "B", "B", "Auth", "", "", "")

	origStat, err := os.Stat(bookPath)
	if err != nil {
		t.Fatalf("stat bookPath: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		Paths:       config.PathsConfig{LibraryDir: libDir, StateDir: stateDir},
		Concurrency: config.ConcurrencyConfig{IOWorkers: 2, FFmpegWorkers: 1, AIWorkers: 1},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
	}
	p := pipeline.New(cfg, st, nil)

	// 1. Initial import: writes .forge_id without touching audio file mtime/size.
	sum, err := p.SyncLibrary(ctx, nil)
	if err != nil {
		t.Fatalf("SyncLibrary 1: %v", err)
	}
	if sum.Imported != 1 || sum.Missing != 0 {
		t.Fatalf("SyncLibrary 1 summary = %+v, want imported=1 missing=0", sum)
	}
	if len(sum.Warnings) == 0 {
		t.Errorf("expected warning for anomalous multi-m4b folder, got none")
	}

	afterStat, err := os.Stat(bookPath)
	if err != nil {
		t.Fatalf("stat after sync: %v", err)
	}
	if !afterStat.ModTime().Equal(origStat.ModTime()) || afterStat.Size() != origStat.Size() {
		t.Errorf("SyncLibrary modified audio file on disk! before=(%d,%v) after=(%d,%v)",
			origStat.Size(), origStat.ModTime(), afterStat.Size(), afterStat.ModTime())
	}

	sidecarID, err := identity.ReadSidecar(bookDir)
	if err != nil || !identity.IsValidForgeID(sidecarID) {
		t.Fatalf("ReadSidecar = (%q, %v), want valid UUIDv7", sidecarID, err)
	}

	book, err := st.GetBook(ctx, sidecarID)
	if err != nil {
		t.Fatalf("GetBook imported: %v", err)
	}
	if book.Disposition != store.DispositionShelved || book.TagStamped {
		t.Errorf("imported book = (disp=%s, tagStamped=%v), want (shelved, false)", book.Disposition, book.TagStamped)
	}

	// 2. Re-sync unchanged: fast-path marks unchanged=1.
	sum2, err := p.SyncLibrary(ctx, nil)
	if err != nil {
		t.Fatalf("SyncLibrary 2: %v", err)
	}
	if sum2.Unchanged != 1 || sum2.Imported != 0 {
		t.Fatalf("SyncLibrary 2 summary = %+v, want unchanged=1 imported=0", sum2)
	}

	// 3. Move book folder externally -> SyncLibrary recognizes .forge_id and updates relative_path.
	movedDir := filepath.Join(libDir, "Herbert, Frank", "01 - Dune")
	if err := os.MkdirAll(filepath.Dir(movedDir), 0o755); err != nil {
		t.Fatalf("mkdir moved parent: %v", err)
	}
	if err := os.Rename(bookDir, movedDir); err != nil {
		t.Fatalf("rename book dir: %v", err)
	}
	sum3, err := p.SyncLibrary(ctx, nil)
	if err != nil {
		t.Fatalf("SyncLibrary 3 (moved): %v", err)
	}
	if sum3.Updated != 1 || sum3.Imported != 0 || sum3.Missing != 0 {
		t.Fatalf("SyncLibrary 3 summary = %+v, want updated=1", sum3)
	}
	movedBook, err := st.GetBook(ctx, sidecarID)
	if err != nil {
		t.Fatalf("GetBook moved: %v", err)
	}
	if movedBook.RelativePath != "Herbert, Frank/01 - Dune/Dune.m4b" {
		t.Errorf("movedBook.RelativePath = %q", movedBook.RelativePath)
	}

	// 4. Delete moved book folder externally -> SyncLibrary flags it missing without deleting DB row.
	if err := os.RemoveAll(movedDir); err != nil {
		t.Fatalf("remove moved dir: %v", err)
	}
	sum4, err := p.SyncLibrary(ctx, nil)
	if err != nil {
		t.Fatalf("SyncLibrary 4 (missing): %v", err)
	}
	if sum4.Missing != 1 {
		t.Fatalf("SyncLibrary 4 summary = %+v, want missing=1", sum4)
	}
	missingBook, err := st.GetBook(ctx, sidecarID)
	if err != nil {
		t.Fatalf("GetBook missing: %v", err)
	}
	if missingBook.Disposition != store.DispositionMissing {
		t.Errorf("missingBook.Disposition = %s, want missing", missingBook.Disposition)
	}
}

func TestPipeline_ScanIncomingAndGatedRun(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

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

	// Book 1: Missing author (should be held back even if user tries to include it).
	noAuthPath := filepath.Join(inDir, "mystery.m4b")
	createTestM4B(t, noAuthPath, "Mystery Book", "Mystery Book", "", "", "", "")

	// Book 2: Valid author & title, starts unmarked -> held back until marked ready.
	goodPath := filepath.Join(inDir, "ready_book.m4b")
	createTestM4B(t, goodPath, "Ender's Game", "Ender's Game", "Orson Scott Card", "Ender's Saga", "1", "B000000009")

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
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Encoding: config.EncodingConfig{
			MaxBitrateKbps: 64,
			PreferredCodec: "aac",
			FallbackCodec:  "aac",
		},
		Safety: config.SafetyConfig{SafeTagWrites: true},
		AI:     config.AIConfig{AutoApplyThreshold: 0.90},
	}
	p := pipeline.New(cfg, st, nil)

	// ScanIncoming indexes both books into SQLite without moving/converting them.
	scanSum, err := p.ScanIncoming(ctx, nil)
	if err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	if scanSum.Added != 2 {
		t.Fatalf("ScanIncoming added = %d, want 2", scanSum.Added)
	}

	// Gated Run with nothing marked ready holds back both books.
	run1, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	if len(run1.Results) != 0 || len(run1.HeldBack) != 2 {
		t.Fatalf("Run 1 = (results=%d, heldBack=%d), want (0, 2)", len(run1.Results), len(run1.HeldBack))
	}

	// Mark both IncludeInRun=true; only the book with Author+Title should process & shelve.
	books, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	var goodID, badID string
	for _, b := range books {
		if _, err := st.SetBookIncludeInRun(ctx, b.ForgeID, true); err != nil {
			t.Fatalf("SetBookIncludeInRun: %v", err)
		}
		if b.Title == "Ender's Game" {
			goodID = b.ForgeID
		} else {
			badID = b.ForgeID
		}
	}

	// Direct ShelveBook on the book missing author must fail with ErrMissingCoreMetadata.
	if _, _, err := p.ShelveBook(ctx, badID, noAuthPath); !errors.Is(err, pipeline.ErrMissingCoreMetadata) {
		t.Fatalf("ShelveBook missing author err = %v, want ErrMissingCoreMetadata", err)
	}

	// Gated Run processes Ender's Game and holds back Mystery Book.
	run2, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if len(run2.Results) != 1 || !run2.Results[0].Shelved || len(run2.HeldBack) != 1 {
		t.Fatalf("Run 2 = %+v, want 1 shelved + 1 held back", run2)
	}

	// Confirm shelved book has .forge_id sidecar written alongside it in library_dir!
	shelvedDir := filepath.Dir(run2.Results[0].FinalPath)
	scID, err := identity.ReadSidecar(shelvedDir)
	if err != nil || scID != goodID {
		t.Fatalf("shelved .forge_id = (%q, %v), want %q", scID, err, goodID)
	}

	// Ensure mtime helper isn't unused if we ever check timestamps.
	_ = time.Second
}

func TestPipeline_DowncodesHighBitrateStereoM4BAutomatically(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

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

	// Create a 128k stereo M4B (just like Kraken Rider Z at 126/2).
	srcPath := filepath.Join(inDir, "stereo_128k.m4b")
	if out, err := exec.Command("ffmpeg",
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2",
		"-ac", "2",
		"-c:a", "aac",
		"-b:a", "128k",
		"-f", "ipod",
		srcPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg creating stereo M4B: %v (%s)", err, string(out))
	}
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(ctx, srcPath, media.TagPatch{
		Author: strPtr("David Estes"),
		Title:  strPtr("Kraken Rider Z"),
		Album:  strPtr("Kraken Rider Z"),
	}, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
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
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Encoding: config.EncodingConfig{
			MaxBitrateKbps: 64,
			PreferredCodec: "aac",
			FallbackCodec:  "aac",
		},
		Safety: config.SafetyConfig{SafeTagWrites: true},
		AI:     config.AIConfig{AutoApplyThreshold: 0.90},
	}
	p := pipeline.New(cfg, st, nil)

	if _, err := p.ScanIncoming(ctx, nil); err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	books, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if len(books) != 1 {
		t.Fatalf("expected 1 incoming book, got %d", len(books))
	}
	if _, err := st.SetBookIncludeInRun(ctx, books[0].ForgeID, true); err != nil {
		t.Fatalf("SetBookIncludeInRun: %v", err)
	}

	// Run with default automatic EncodeMode ("") — must downcode 128k/2 -> 64k/1!
	runRes, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(runRes.Results) != 1 {
		t.Fatalf("expected 1 processed book, got %+v", runRes)
	}
	r := runRes.Results[0]
	if r.Err != nil {
		t.Fatalf("book run error: %v", r.Err)
	}
	if !r.Converted {
		t.Fatalf("expected 128k stereo M4B to be downcoded (Converted=true), got false")
	}
	if !r.Shelved {
		t.Fatalf("expected book to be shelved")
	}
	if r.ArchivePath == "" {
		t.Errorf("expected original 128k stereo M4B to be archived")
	}

	info, err := media.Probe(ctx, r.FinalPath)
	if err != nil {
		t.Fatalf("Probe final shelved M4B: %v", err)
	}
	if info.Channels != 1 {
		t.Errorf("final channels = %d, want 1 (mono)", info.Channels)
	}
	if info.NormalizedBitrateKbps() > 72 {
		t.Errorf("final bitrate = %d kbps, want ~64 kbps", info.BitrateKbps())
	}

	updated, err := st.GetBook(ctx, books[0].ForgeID)
	if err != nil {
		t.Fatalf("GetBook after run: %v", err)
	}
	if updated.Channels != 1 || updated.BitrateKbps > 72 {
		t.Errorf("DB stream info = %d/%d, want ~64/1", updated.BitrateKbps, updated.Channels)
	}
}

func TestPipeline_IncomingDuplicateDetectionAndReplace(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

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

	// Seed an existing shelved book in Library.
	libBookDir := filepath.Join(libDir, "Craig A. Reed", "Elements of Treason")
	libPath := filepath.Join(libBookDir, "Elements of Treason.m4b")
	createTestM4B(t, libPath, "Elements of Treason", "Elements of Treason", "Craig A. Reed", "", "", "B0HSSZSCK8")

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
		Naming:      config.NamingConfig{ShelfTemplate: config.DefaultShelfTemplate, FilenameTemplate: config.DefaultFilenameTemplate},
		Encoding:    config.EncodingConfig{MaxBitrateKbps: 64, PreferredCodec: "aac", FallbackCodec: "aac"},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
		Concurrency: config.ConcurrencyConfig{IOWorkers: 2, FFmpegWorkers: 1, AIWorkers: 1},
		AI:          config.AIConfig{AutoApplyThreshold: 0.90},
	}
	p := pipeline.New(cfg, st, nil)

	if _, err := p.SyncLibrary(ctx, nil); err != nil {
		t.Fatalf("SyncLibrary: %v", err)
	}
	libBooks, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved})
	if len(libBooks) != 1 {
		t.Fatalf("expected 1 shelved library book, got %d", len(libBooks))
	}
	libID := libBooks[0].ForgeID

	// Now delete the library file externally and copy a fresh copy into incoming (exact user workflow!).
	if err := os.Remove(libPath); err != nil {
		t.Fatalf("remove lib file: %v", err)
	}
	inPath := filepath.Join(inDir, "Elements_Reupload.m4b")
	createTestM4B(t, inPath, "Elements of Treason", "Elements of Treason", "Craig A. Reed", "", "", "B0HSSZSCK8")

	// ScanIncoming MUST surface the book in Incoming with DuplicateOf pointing to the shelved DB entry!
	scanSum, err := p.ScanIncoming(ctx, nil)
	if err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	if scanSum.Added != 1 {
		t.Fatalf("ScanIncoming added = %d, want 1 (duplicate should still appear in Incoming)", scanSum.Added)
	}
	inBooks, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if len(inBooks) != 1 {
		t.Fatalf("expected 1 incoming book, got %d", len(inBooks))
	}
	if inBooks[0].DuplicateOf != libID {
		t.Fatalf("DuplicateOf = %q, want %q", inBooks[0].DuplicateOf, libID)
	}
	if pipeline.IncomingStatus(inBooks[0], 0.90, false) != "duplicate" {
		t.Errorf("IncomingStatus = %q, want duplicate", pipeline.IncomingStatus(inBooks[0], 0.90, false))
	}

	// Resolving with ReplaceLibraryWithIncoming removes the stale library DB row, clears DuplicateOf, and marks ready!
	replaced, _, err := p.ReplaceLibraryWithIncoming(ctx, inBooks[0].ForgeID)
	if err != nil {
		t.Fatalf("ReplaceLibraryWithIncoming: %v", err)
	}
	if replaced.DuplicateOf != "" || !replaced.IncludeInRun {
		t.Fatalf("replaced incoming = (dup=%q, ready=%v), want ('', true)", replaced.DuplicateOf, replaced.IncludeInRun)
	}
	if _, err := st.GetBook(ctx, libID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expected old library DB row to be deleted, got err=%v", err)
	}
}
