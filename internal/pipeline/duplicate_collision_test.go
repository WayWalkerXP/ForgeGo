package pipeline_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func createTestM4BStream(t *testing.T, path string, channels int, bitrateKbps string, meta media.TagPatch) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	layout := "mono"
	if channels > 1 {
		layout = "stereo"
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2",
		"-ac", "1",
		"-c:a", "aac",
		"-b:a", bitrateKbps,
		"-f", "ipod",
		path,
	}
	if layout == "stereo" {
		args = []string{
			"-y", "-v", "error",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2",
			"-ac", "2",
			"-c:a", "aac",
			"-b:a", bitrateKbps,
			"-f", "ipod",
			path,
		}
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg creating %s: %v (%s)", path, err, string(out))
	}
	if _, _, err := media.WriteTags(context.Background(), path, meta, true); err != nil {
		t.Fatalf("WriteTags %s: %v", path, err)
	}
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := range 32 {
		for x := range 32 {
			img.Set(x, y, color.RGBA{R: 214, G: 93, B: 14, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestIsBookReadyForRun_BlocksDuplicatesEvenWhenIncludeInRunTrue(t *testing.T) {
	t.Parallel()

	conf := 0.99
	dupBook := store.Book{
		Author:          "Dennis E. Taylor",
		Title:           "We Are Legion",
		IncludeInRun:    true,
		MatchConfidence: &conf,
		DuplicateOf:     "01920000-0000-7000-8000-000000000001",
	}
	if pipeline.IsBookReadyForRun(dupBook, 0.90) {
		t.Fatal("IsBookReadyForRun = true for book with DuplicateOf set, want false")
	}
	if got := pipeline.IncomingStatus(dupBook, 0.90, false); got != "duplicate" {
		t.Errorf("IncomingStatus = %q, want duplicate", got)
	}

	dupBook.DuplicateOf = ""
	if !pipeline.IsBookReadyForRun(dupBook, 0.90) {
		t.Fatal("IsBookReadyForRun = false after clearing DuplicateOf, want true")
	}
}

func TestShelveBook_NeverCreatesNumberedDuplicateInLibraryFolder(t *testing.T) {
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

	strPtr := func(s string) *string { return &s }

	// Seed an UNSYNCED audiobook directly on library_dir (SyncLibrary has NOT been run).
	libBookDir := filepath.Join(libDir, "Andy Weir", "Project Hail Mary")
	libPath := filepath.Join(libBookDir, "Project Hail Mary.m4b")
	createTestM4BStream(t, libPath, 1, "64k", media.TagPatch{
		Author: strPtr("Andy Weir"),
		Title:  strPtr("Project Hail Mary"),
		Album:  strPtr("Project Hail Mary"),
	})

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

	// Place a colliding incoming book in incoming_dir and run Pipeline.Run directly.
	inPath := filepath.Join(inDir, "PHM_NewCopy.m4b")
	createTestM4BStream(t, inPath, 1, "64k", media.TagPatch{
		Author: strPtr("Andy Weir"),
		Title:  strPtr("Project Hail Mary"),
		Album:  strPtr("Project Hail Mary"),
	})

	runSum, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true})
	if err != nil {
		t.Fatalf("Pipeline.Run: %v", err)
	}
	if len(runSum.Results) != 0 || len(runSum.HeldBack) != 1 {
		t.Fatalf("expected colliding book to be held back before shelving, got results=%d held=%d errors=%v",
			len(runSum.Results), len(runSum.HeldBack), runSum.Errors)
	}

	// Verify NO "(2)" file exists anywhere in library_dir and original file is untouched.
	entries, err := os.ReadDir(libBookDir)
	if err != nil {
		t.Fatalf("ReadDir library folder: %v", err)
	}
	m4bCount := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), "(2)") {
			t.Fatalf("unexpected numbered duplicate created in library folder: %s", e.Name())
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".m4b") {
			m4bCount++
		}
	}
	if m4bCount != 1 {
		t.Fatalf("m4bCount in library folder = %d, want 1", m4bCount)
	}

	// Verify unsynced library book was indexed into SQLite with its own .forge_id sidecar,
	// and incoming book is held with DuplicateOf pointing to it.
	sidecarID, err := identity.ReadSidecar(libBookDir)
	if err != nil || !identity.IsValidForgeID(sidecarID) {
		t.Fatalf("expected valid .forge_id sidecar in library folder, got %q (err=%v)", sidecarID, err)
	}
	inBooks, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if err != nil || len(inBooks) != 1 {
		t.Fatalf("expected 1 incoming book held in SQLite, got %d (err=%v)", len(inBooks), err)
	}
	if inBooks[0].DuplicateOf != sidecarID {
		t.Fatalf("incoming DuplicateOf = %q, want %q", inBooks[0].DuplicateOf, sidecarID)
	}
	if inBooks[0].IncludeInRun {
		t.Errorf("expected incoming IncludeInRun = false when held for collision")
	}

	// Calling ShelveBook directly against the occupied folder must also return ErrShelfCollision
	// without writing a (2).m4b file.
	if _, _, err := p.ShelveBook(ctx, inBooks[0].ForgeID, inPath); !errors.Is(err, pipeline.ErrShelfCollision) {
		t.Fatalf("direct ShelveBook err = %v, want ErrShelfCollision", err)
	}
	if _, err := os.Stat(inPath); err != nil {
		t.Fatalf("expected incoming file to remain safely at %q after blocked ShelveBook: %v", inPath, err)
	}
}

func TestReplaceLibraryWithIncoming_CopyTagsCoverAndPreserveBitrate(t *testing.T) {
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

	strPtr := func(s string) *string { return &s }
	year := 2016

	// Seed a curated 64k mono library book with Series, Narrator, ASIN, and embedded JPEG cover.
	libBookDir := filepath.Join(libDir, "Dennis E. Taylor", "Bobiverse", "01 - We Are Legion")
	libPath := filepath.Join(libBookDir, "We Are Legion (2016) [B01L082SCI].m4b")
	createTestM4BStream(t, libPath, 1, "64k", media.TagPatch{
		Author:      strPtr("Dennis E. Taylor"),
		Title:       strPtr("We Are Legion"),
		Album:       strPtr("We Are Legion"),
		Series:      strPtr("Bobiverse"),
		SeriesIndex: strPtr("1"),
		Narrator:    strPtr("Ray Porter"),
		Year:        &year,
		AudibleASIN: strPtr("B01L082SCI"),
	})
	coverBytes := makeTestJPEG(t)
	if err := media.EmbedCover(ctx, libPath, coverBytes, true); err != nil {
		t.Fatalf("EmbedCover on library copy: %v", err)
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

	// Incoming high-bitrate 128k stereo M4B with minimal tags (missing series, narrator, ASIN, cover).
	inPath := filepath.Join(inDir, "WeAreLegion_HQ.m4b")
	createTestM4BStream(t, inPath, 2, "128k", media.TagPatch{
		Author: strPtr("Dennis E. Taylor"),
		Title:  strPtr("We Are Legion"),
		Album:  strPtr("We Are Legion"),
	})

	if _, err := p.ScanIncoming(ctx, nil); err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	inBooks, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if len(inBooks) != 1 || inBooks[0].DuplicateOf == "" {
		t.Fatalf("expected 1 incoming duplicate book, got %+v", inBooks)
	}

	keepBitrate := true
	replaced, archivedPath, err := p.ReplaceLibraryWithIncoming(ctx, inBooks[0].ForgeID, pipeline.ReplaceDuplicateOptions{
		CopyLibraryTags: true,
		PreserveBitrate: &keepBitrate,
	})
	if err != nil {
		t.Fatalf("ReplaceLibraryWithIncoming: %v", err)
	}
	if archivedPath == "" {
		t.Fatal("expected retired library book to be moved to archive_dir")
	}
	if _, err := os.Stat(archivedPath); err != nil {
		t.Fatalf("archived library file missing at %q: %v", archivedPath, err)
	}
	if !replaced.PreserveBitrate {
		t.Error("expected PreserveBitrate=true on replacement book")
	}
	if replaced.Series != "Bobiverse" || replaced.Narrator != "Ray Porter" || replaced.AudibleASIN != "B01L082SCI" {
		t.Fatalf("expected curated library tags copied, got series=%q narrator=%q asin=%q",
			replaced.Series, replaced.Narrator, replaced.AudibleASIN)
	}

	// Run pipeline: must shelve at canonical path (no "(2)"), keep 128k stereo, and embed cover.
	runSum, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Pipeline.Run: %v", err)
	}
	if len(runSum.Results) != 1 || runSum.Results[0].Err != nil || !runSum.Results[0].Shelved {
		t.Fatalf("expected 1 shelved replacement, got %+v (errors=%v)", runSum.Results, runSum.Errors)
	}
	finalPath := runSum.Results[0].FinalPath
	if finalPath != libPath {
		t.Errorf("FinalPath = %q, want canonical %q (no (2) suffix)", finalPath, libPath)
	}
	if runSum.Results[0].Converted {
		t.Errorf("expected single M4B with PreserveBitrate=true to skip re-encoding (Converted=false)")
	}

	probed, err := media.Probe(ctx, finalPath)
	if err != nil {
		t.Fatalf("Probe final M4B: %v", err)
	}
	if probed.Channels != 2 {
		t.Errorf("final channels = %d, want 2 (stereo preserved)", probed.Channels)
	}
	if probed.BitrateKbps() < 96 {
		t.Errorf("final bitrate = %d kbps, want high bitrate preserved (>=96 kbps)", probed.BitrateKbps())
	}

	tags, err := media.ReadTags(ctx, finalPath)
	if err != nil {
		t.Fatalf("ReadTags final M4B: %v", err)
	}
	if tags.Series != "Bobiverse" || tags.Narrator != "Ray Porter" || tags.AudibleASIN != "B01L082SCI" {
		t.Errorf("final tags missing curated metadata: %+v", tags)
	}

	extractedCover, _, err := media.ExtractCover(ctx, finalPath)
	if err != nil || len(extractedCover) == 0 {
		t.Fatalf("expected inherited library cover embedded on replacement M4B, err=%v", err)
	}
}

func TestKeepBothIncomingDuplicate_RequiresDistinctFolderAndSurvivesRescan(t *testing.T) {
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

	strPtr := func(s string) *string { return &s }

	libBookDir := filepath.Join(libDir, "Brandon Sanderson", "Elantris")
	libPath := filepath.Join(libBookDir, "Elantris.m4b")
	createTestM4BStream(t, libPath, 1, "64k", media.TagPatch{
		Author:   strPtr("Brandon Sanderson"),
		Title:    strPtr("Elantris"),
		Album:    strPtr("Elantris"),
		Narrator: strPtr("Jack Garrett"),
	})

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

	inPath := filepath.Join(inDir, "Elantris_GraphicAudio.m4b")
	createTestM4BStream(t, inPath, 1, "64k", media.TagPatch{
		Author:   strPtr("Brandon Sanderson"),
		Title:    strPtr("Elantris"),
		Album:    strPtr("Elantris"),
		Narrator: strPtr("Full Cast"),
	})

	if _, err := p.ScanIncoming(ctx, nil); err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	inBooks, _ := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if len(inBooks) != 1 || inBooks[0].DuplicateOf == "" {
		t.Fatalf("expected 1 incoming duplicate book, got %+v", inBooks)
	}
	incID := inBooks[0].ForgeID

	// Blank suffix collides with existing Library folder and MUST be rejected.
	if _, _, err := p.KeepBothIncomingDuplicate(ctx, incID, ""); err == nil {
		t.Fatal("expected KeepBothIncomingDuplicate with blank suffix to fail on folder collision")
	}

	// Disambiguated suffix succeeds.
	updated, relTargetDir, err := p.KeepBothIncomingDuplicate(ctx, incID, "GraphicAudio")
	if err != nil {
		t.Fatalf("KeepBothIncomingDuplicate: %v", err)
	}
	if updated.ShelfSuffix != "(GraphicAudio)" {
		t.Errorf("ShelfSuffix = %q, want (GraphicAudio)", updated.ShelfSuffix)
	}
	if updated.DuplicateOf != "" {
		t.Errorf("DuplicateOf = %q, want empty", updated.DuplicateOf)
	}
	if !strings.HasSuffix(relTargetDir, "Elantris (GraphicAudio)") {
		t.Errorf("relTargetDir = %q, want suffix Elantris (GraphicAudio)", relTargetDir)
	}

	// Re-running ScanIncoming must NOT re-flag this disambiguated book as a duplicate.
	if _, err := p.ScanIncoming(ctx, nil); err != nil {
		t.Fatalf("second ScanIncoming: %v", err)
	}
	afterRescan, err := st.GetBook(ctx, incID)
	if err != nil {
		t.Fatalf("GetBook after rescan: %v", err)
	}
	if afterRescan.DuplicateOf != "" {
		t.Fatalf("ScanIncoming re-flagged disambiguated KeepBoth book: DuplicateOf=%q", afterRescan.DuplicateOf)
	}

	// Mark ready and run: must shelve into its own dedicated folder while leaving original untouched.
	if _, err := st.SetBookIncludeInRun(ctx, incID, true); err != nil {
		t.Fatalf("SetBookIncludeInRun: %v", err)
	}
	runSum, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Pipeline.Run: %v", err)
	}
	if len(runSum.Results) != 1 || runSum.Results[0].Err != nil || !runSum.Results[0].Shelved {
		t.Fatalf("expected 1 shelved book in disambiguated folder, got %+v (errors=%v)", runSum.Results, runSum.Errors)
	}

	wantSeparatePath := filepath.Join(libDir, "Brandon Sanderson", "Elantris (GraphicAudio)", "Elantris.m4b")
	if runSum.Results[0].FinalPath != wantSeparatePath {
		t.Errorf("FinalPath = %q, want %q", runSum.Results[0].FinalPath, wantSeparatePath)
	}
	if _, err := os.Stat(libPath); err != nil {
		t.Fatalf("original library copy missing at %q: %v", libPath, err)
	}
	if _, err := identity.ReadSidecar(filepath.Dir(wantSeparatePath)); err != nil {
		t.Errorf("expected .forge_id sidecar in separate folder: %v", err)
	}
}
