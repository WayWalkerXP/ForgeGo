package pipeline_test

import (
	"archive/zip"
	"context"
	"errors"
	"io"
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

func createTestMP3(t *testing.T, path, title, album, artist, series, seriesPart, asin string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
		"-t", "1",
		"-c:a", "libmp3lame",
		"-b:a", "128k",
		"-metadata", "title=" + title,
		"-metadata", "album=" + album,
		"-metadata", "artist=" + artist,
		"-metadata", "date=1982",
		path,
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg creating %s: %v (%s)", path, err, string(out))
	}
	// Write custom audiobook TXXX tags via media.WriteTags so series & ASIN are embedded cleanly.
	year := 1982
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(context.Background(), path, media.TagPatch{
		Author:      strPtr(artist),
		Title:       strPtr(title),
		Album:       strPtr(album),
		Series:      strPtr(series),
		SeriesIndex: strPtr(seriesPart),
		Year:        &year,
		AudibleASIN: strPtr(asin),
	}, true); err != nil {
		t.Fatalf("tagging test MP3 %s: %v", path, err)
	}
}

func zipDirectoryFiles(t *testing.T, zipPath string, files map[string]string) {
	t.Helper()
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer zf.Close()

	zw := zip.NewWriter(zf)
	defer zw.Close()

	for entryName, diskPath := range files {
		src, err := os.Open(diskPath)
		if err != nil {
			t.Fatalf("open %s for zip: %v", diskPath, err)
		}
		w, err := zw.Create(entryName)
		if err != nil {
			_ = src.Close()
			t.Fatalf("zip create %s: %v", entryName, err)
		}
		if _, err := io.Copy(w, src); err != nil {
			_ = src.Close()
			t.Fatalf("zip copy %s: %v", entryName, err)
		}
		_ = src.Close()
	}
}

// TestPipeline_EndToEndIngestDuplicateAndRevert verifies all Phase 2 exit criteria:
//  1. Ingests a messy incoming folder (archive + multi-track MP3 + hidden/in-progress noise)
//  2. Stamps immutable FORGE_ID (UUIDv7) and content fingerprint
//  3. Converts to chaptered M4B, tags, and atomically shelves into library_dir
//  4. Logs operations with before_json / after_json snapshots in SQLite
//  5. Detects a duplicated FORGE_ID copy and records a duplicate_conflict without clobbering library
//  6. Cleanly reverts both a tag edit and a shelve move via RevertOperation(id)
func TestPipeline_EndToEndIngestDuplicateAndRevert(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	base := t.TempDir()
	incomingDir := filepath.Join(base, "incoming")
	outputDir := filepath.Join(base, "output")
	archiveDir := filepath.Join(base, "archive")
	libraryDir := filepath.Join(base, "library")
	dupsDir := filepath.Join(base, "duplicates")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")

	for _, d := range []string{incomingDir, outputDir, archiveDir, libraryDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	cfg := config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir:   incomingDir,
			OutputDir:     outputDir,
			ArchiveDir:    archiveDir,
			LibraryDir:    libraryDir,
			DuplicatesDir: dupsDir,
			StateDir:      stateDir,
			DBPath:        dbPath,
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Encoding: config.EncodingConfig{
			MaxBitrateKbps: 64,
			PreferredCodec: "libfdk_aac",
			FallbackCodec:  "aac",
		},
		Safety: config.SafetyConfig{
			SafeTagWrites: true,
			SettleSeconds: 0,
			MinAgeSeconds: 0,
		},
		Concurrency: config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 1},
		Server:      config.ServerConfig{Host: "127.0.0.1", Port: 8484},
		Database:    config.DatabaseConfig{BusyTimeout: 5 * time.Second},
		AI:          config.AIConfig{AutoApplyThreshold: 0.90, RequestTimeout: 30 * time.Second},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Build a messy incoming directory:
	// - A zip archive containing a 2-track MP3 audiobook
	// - A hidden dotfile and an in-progress .tmp.m4b file that must be ignored
	staging := t.TempDir()
	track1 := filepath.Join(staging, "01 - Prologue.mp3")
	track2 := filepath.Join(staging, "02 - Chapter One.mp3")
	createTestMP3(t, track1, "Prologue", "Pawn of Prophecy", "David Eddings", "The Belgariad", "1", "B002V0QUOA")
	createTestMP3(t, track2, "Chapter One", "Pawn of Prophecy", "David Eddings", "The Belgariad", "1", "B002V0QUOA")

	zipPath := filepath.Join(incomingDir, "Messy_Release_Pawn_Of_Prophecy.zip")
	zipDirectoryFiles(t, zipPath, map[string]string{
		"Disc1/01 - Prologue.mp3":    track1,
		"Disc1/02 - Chapter One.mp3": track2,
		"Disc1/readme.nfo":           track1, // non-audio noise ignored by scan
	})
	if err := os.WriteFile(filepath.Join(incomingDir, ".DS_Store"), []byte("noise"), 0o644); err != nil {
		t.Fatalf("write dotfile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(incomingDir, "Incomplete.tmp.m4b"), []byte("partial"), 0o644); err != nil {
		t.Fatalf("write tmp noise: %v", err)
	}

	p := pipeline.New(cfg, st, nil)

	// 1. Run full pipeline.
	var progressCallbacks int
	summary, err := p.Run(ctx, pipeline.RunOptions{
		SkipSettle: true,
		OnProgress: func(media.Progress) { progressCallbacks++ },
	})
	if err != nil {
		t.Fatalf("pipeline.Run: %v", err)
	}
	if len(summary.Errors) > 0 {
		t.Fatalf("unexpected pipeline errors: %v", summary.Errors)
	}
	if len(summary.ExtractedArchives) != 1 {
		t.Fatalf("ExtractedArchives = %d, want 1", len(summary.ExtractedArchives))
	}
	if len(summary.Results) != 1 {
		t.Fatalf("Results = %d, want 1", len(summary.Results))
	}

	res := summary.Results[0]
	if !res.Converted || !res.Shelved || res.DuplicateConflict {
		t.Fatalf("unexpected book result: %+v", res)
	}
	if !identity.IsValidForgeID(res.ForgeID) {
		t.Fatalf("invalid ForgeID: %q", res.ForgeID)
	}
	if progressCallbacks == 0 {
		t.Error("expected ffmpeg progress callbacks during conversion")
	}

	// Verify shelved file path, FORGE_ID tag on disk, chapters, and SQLite state.
	wantShelf := filepath.Join(libraryDir, "David Eddings", "The Belgariad", "01 - Pawn of Prophecy", "Pawn of Prophecy (1982) [B002V0QUOA].m4b")
	if res.FinalPath != wantShelf {
		t.Fatalf("FinalPath = %q, want %q", res.FinalPath, wantShelf)
	}

	stampedID, err := identity.ReadForgeID(ctx, wantShelf)
	if err != nil || stampedID != res.ForgeID {
		t.Fatalf("ReadForgeID(%q) = %q (err=%v), want %q", wantShelf, stampedID, err, res.ForgeID)
	}

	shelvedInfo, err := media.Probe(ctx, wantShelf)
	if err != nil {
		t.Fatalf("Probe shelved m4b: %v", err)
	}
	if shelvedInfo.ChapterCount != 2 {
		t.Errorf("shelved ChapterCount = %d, want 2", shelvedInfo.ChapterCount)
	}

	book, err := st.GetBook(ctx, res.ForgeID)
	if err != nil {
		t.Fatalf("GetBook: %v", err)
	}
	if book.Disposition != store.DispositionShelved {
		t.Errorf("book.Disposition = %q, want shelved", book.Disposition)
	}

	ops, err := st.ListOperationsByBook(ctx, res.ForgeID, 20)
	if err != nil {
		t.Fatalf("ListOperationsByBook: %v", err)
	}
	if len(ops) < 3 {
		t.Fatalf("expected convert + tag_write + move operations logged, got %d", len(ops))
	}

	// Find the shelve move operation ID for later rollback test.
	var shelveOpID int64
	for _, op := range ops {
		if op.Operation == store.OperationMove {
			shelveOpID = op.ID
			break
		}
	}
	if shelveOpID == 0 {
		t.Fatal("could not find logged shelve move operation")
	}

	// 2. Duplicate FORGE_ID conflict detection:
	// Copy the shelved M4B (carrying the exact same FORGE_ID) back into incoming_dir.
	dupIncoming := filepath.Join(incomingDir, "Pawn_Duplicate_Copy.m4b")
	shelvedBytes, err := os.ReadFile(wantShelf)
	if err != nil {
		t.Fatalf("read shelved m4b: %v", err)
	}
	if err := os.WriteFile(dupIncoming, shelvedBytes, 0o644); err != nil {
		t.Fatalf("write dup incoming: %v", err)
	}

	dupSummary, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true})
	if err != nil {
		t.Fatalf("pipeline.Run duplicate pass: %v", err)
	}
	if len(dupSummary.Results) != 1 || !dupSummary.Results[0].DuplicateConflict {
		t.Fatalf("expected duplicate conflict result, got %+v", dupSummary.Results)
	}
	conflicts, err := st.ListDuplicateConflicts(ctx, true)
	if err != nil {
		t.Fatalf("ListDuplicateConflicts: %v", err)
	}
	if len(conflicts) != 1 || conflicts[0].ForgeID != res.ForgeID || conflicts[0].PathA != wantShelf {
		t.Fatalf("unexpected duplicate conflicts: %+v", conflicts)
	}
	// Shelved file must remain untouched and duplicate must be set aside in duplicates_dir.
	if _, err := os.Stat(wantShelf); err != nil {
		t.Fatalf("shelved file missing after duplicate detection: %v", err)
	}
	if _, err := os.Stat(conflicts[0].PathB); err != nil {
		t.Fatalf("set-aside duplicate missing at %q: %v", conflicts[0].PathB, err)
	}

	// 3. Tag mutation + clean revert via RevertOperation:
	newTitle := "Wrongly Edited Title"
	tagOp, updatedMeta, err := p.ApplyTagPatch(
		ctx,
		res.ForgeID,
		wantShelf,
		media.TagPatch{Album: &newTitle, Title: &newTitle},
		store.SourceManual,
		store.OperationTagWrite,
		"",
		nil,
	)
	if err != nil {
		t.Fatalf("ApplyTagPatch: %v", err)
	}
	if updatedMeta.Album != newTitle {
		t.Fatalf("Album after patch = %q, want %q", updatedMeta.Album, newTitle)
	}

	revertTagOp, err := p.RevertOperation(ctx, tagOp.ID)
	if err != nil {
		t.Fatalf("RevertOperation(tagOp): %v", err)
	}
	if revertTagOp.Operation != store.OperationRevert {
		t.Errorf("revert audit op type = %q, want revert", revertTagOp.Operation)
	}
	revertedMeta, err := media.ReadTags(ctx, wantShelf)
	if err != nil {
		t.Fatalf("ReadTags after tag revert: %v", err)
	}
	if revertedMeta.Album != "Pawn of Prophecy" {
		t.Errorf("Album after revert = %q, want Pawn of Prophecy", revertedMeta.Album)
	}
	revertedBook, err := st.GetBook(ctx, res.ForgeID)
	if err != nil {
		t.Fatalf("GetBook after tag revert: %v", err)
	}
	if revertedBook.Title != "Pawn of Prophecy" {
		t.Errorf("SQLite book.Title after tag revert = %q, want Pawn of Prophecy", revertedBook.Title)
	}
	// Second revert of the same operation must return ErrAlreadyReverted.
	if _, err := p.RevertOperation(ctx, tagOp.ID); !errors.Is(err, pipeline.ErrAlreadyReverted) {
		t.Fatalf("second RevertOperation err = %v, want ErrAlreadyReverted", err)
	}

	// 4. Shelve move revert via RevertOperation:
	if _, err := p.RevertOperation(ctx, shelveOpID); err != nil {
		t.Fatalf("RevertOperation(shelveOp): %v", err)
	}
	if _, err := os.Stat(wantShelf); !os.IsNotExist(err) {
		t.Fatalf("expected shelved file %q to be moved back, stat err=%v", wantShelf, err)
	}
	restoredOutPath := filepath.Join(outputDir, "Pawn of Prophecy (1982) [B002V0QUOA].m4b")
	if _, err := os.Stat(restoredOutPath); err != nil {
		t.Fatalf("expected file restored to %q: %v", restoredOutPath, err)
	}
	bookAfterMoveRevert, err := st.GetBook(ctx, res.ForgeID)
	if err != nil {
		t.Fatalf("GetBook after move revert: %v", err)
	}
	if bookAfterMoveRevert.Disposition != store.DispositionIncoming {
		t.Errorf("book.Disposition after move revert = %q, want incoming", bookAfterMoveRevert.Disposition)
	}
}
