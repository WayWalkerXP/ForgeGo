package pipeline_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func newStage1TestPipeline(t *testing.T) (*pipeline.Pipeline, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		LogLevel: "error",
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			ArchiveDir:  archDir,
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
	}

	return pipeline.New(cfg, st, nil), st, inDir
}

func TestSaveIncomingUpload_AtomicCollisionAndSanitization(t *testing.T) {
	t.Parallel()
	p, _, inDir := newStage1TestPipeline(t)
	ctx := context.Background()

	// First upload places exact sanitized filename.
	res1, err := p.SaveIncomingUpload(ctx, "Dune.m4b", bytes.NewReader([]byte("first-copy")), nil)
	if err != nil {
		t.Fatalf("SaveIncomingUpload 1: %v", err)
	}
	if res1.FinalName != "Dune.m4b" || res1.CollisionRenamed || res1.SizeBytes != 10 {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	// Second upload with same name auto-suffixes rather than overwriting.
	res2, err := p.SaveIncomingUpload(ctx, "Dune.m4b", bytes.NewReader([]byte("second-copy")), nil)
	if err != nil {
		t.Fatalf("SaveIncomingUpload 2: %v", err)
	}
	if res2.FinalName != "Dune (1).m4b" || !res2.CollisionRenamed {
		t.Fatalf("unexpected res2: %+v", res2)
	}

	// Third upload with different casing still collides case-insensitively.
	res3, err := p.SaveIncomingUpload(ctx, "dune.M4B", bytes.NewReader([]byte("third-copy")), nil)
	if err != nil {
		t.Fatalf("SaveIncomingUpload 3: %v", err)
	}
	if res3.FinalName != "dune (2).m4b" || !res3.CollisionRenamed {
		t.Fatalf("unexpected res3: %+v", res3)
	}

	// Verify first copy was NOT overwritten.
	got1, _ := os.ReadFile(filepath.Join(inDir, "Dune.m4b"))
	if string(got1) != "first-copy" {
		t.Fatalf("Dune.m4b overwritten: got %q, want %q", string(got1), "first-copy")
	}

	// Path traversal filenames are sanitized cleanly into incoming_dir.
	resTrav, err := p.SaveIncomingUpload(ctx, `../../etc/..\My:Book?.mp3`, bytes.NewReader([]byte("mp3-data")), nil)
	if err != nil {
		t.Fatalf("SaveIncomingUpload traversal: %v", err)
	}
	if filepath.Dir(resTrav.FinalPath) != filepath.Clean(inDir) {
		t.Fatalf("traversal escaped incoming_dir: %q", resTrav.FinalPath)
	}
	if strings.Contains(resTrav.FinalName, "..") || strings.ContainsAny(resTrav.FinalName, `/\:`) {
		t.Fatalf("unsanitized filename: %q", resTrav.FinalName)
	}

	// .aac extension is accepted.
	if _, err := p.SaveIncomingUpload(ctx, "Sample.aac", bytes.NewReader([]byte("aac-data")), nil); err != nil {
		t.Fatalf("SaveIncomingUpload .aac: %v", err)
	}

	// Disallowed extensions and directory names are rejected.
	for _, bad := range []string{"book.zip", "notes.txt", "evil.exe", "folder/", ""} {
		if _, err := p.SaveIncomingUpload(ctx, bad, bytes.NewReader([]byte("data")), nil); err == nil {
			t.Errorf("expected error for %q, got nil", bad)
		}
	}

	// Empty payload is rejected and leaves no .upload-*.part temp files behind.
	if _, err := p.SaveIncomingUpload(ctx, "Empty.m4b", bytes.NewReader(nil), nil); !errors.Is(err, pipeline.ErrEmptyUpload) {
		t.Fatalf("empty upload err = %v, want ErrEmptyUpload", err)
	}

	// Cancelled stream cleans up hidden .upload-*.part temp file.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.SaveIncomingUpload(cancelCtx, "Aborted.m4b", io.LimitReader(bytes.NewReader([]byte("partial")), 7), nil); err == nil {
		t.Fatal("expected cancellation error, got nil")
	}

	entries, _ := os.ReadDir(inDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".upload-") || strings.HasSuffix(e.Name(), ".part") {
			t.Errorf("leftover temp file in incoming_dir: %q", e.Name())
		}
	}
}

func TestScanAndSettle_StrictlyIgnoreUploadPartFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	goodFile := filepath.Join(dir, "GoodBook.m4b")
	uploadPart := filepath.Join(dir, ".upload-abc123.part")
	nonHiddenPart := filepath.Join(dir, "InFlight.m4b.part")
	folder := filepath.Join(dir, "MultiFolder")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	folderTrack := filepath.Join(folder, "01.mp3")
	folderPart := filepath.Join(folder, ".upload-xyz987.part")

	old := time.Now().Add(-10 * time.Minute)
	for _, p := range []string{goodFile, uploadPart, nonHiddenPart, folderTrack, folderPart} {
		if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		_ = os.Chtimes(p, old, old)
	}

	scanRes, err := pipeline.Scan(dir)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(scanRes.Candidates) != 2 {
		t.Fatalf("Candidates = %+v, want 2 (GoodBook.m4b and MultiFolder)", scanRes.Candidates)
	}
	for _, c := range scanRes.Candidates {
		for _, f := range c.Files {
			if pipeline.IsUploadTempFile(f) || strings.HasSuffix(f, ".part") {
				t.Errorf("Scan leaked temp file into candidates: %q", f)
			}
		}
	}

	// Even if passed directly to PartitionSettled, .upload-*.part files are stripped/excluded.
	split, err := pipeline.PartitionSettled(context.Background(), []pipeline.Candidate{
		{Path: uploadPart, Files: []string{uploadPart}},
		{Path: nonHiddenPart, Files: []string{nonHiddenPart}},
		{Path: folder, IsFolder: true, Files: []string{folderTrack, folderPart}},
		{Path: goodFile, Files: []string{goodFile}},
	}, 0, time.Minute)
	if err != nil {
		t.Fatalf("PartitionSettled: %v", err)
	}
	if len(split.Ready) != 2 || len(split.Pending) != 0 {
		t.Fatalf("Ready=%d Pending=%d, want 2 ready and 0 pending", len(split.Ready), len(split.Pending))
	}
	for _, c := range split.Ready {
		for _, f := range c.Files {
			if strings.HasSuffix(f, ".part") {
				t.Errorf("PartitionSettled kept .part file: %q", f)
			}
		}
	}
}

func TestCleanTitleFromFilename(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"01 - Prologue.mp3", "Prologue"},
		{"Track 02 - The Awakening.m4a", "The Awakening"},
		{"[03] Battle of Endor.flac", "Battle of Endor"},
		{"(04) Epilogue.ogg", "Epilogue"},
		{"001_Chapter_One.mp3", "Chapter One"},
		{"1-02. Arrival at Dawn.mp3", "Arrival at Dawn"},
		{"01 Prelude.mp3", "Prelude"},
		{"1984.mp3", "1984"},
		{"01.mp3", "01"},
		{"Track 05.mp3", "Track 05"},
	}

	for _, tt := range tests {
		if got := pipeline.CleanTitleFromFilename(tt.in); got != tt.want {
			t.Errorf("CleanTitleFromFilename(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestResolveBookTrackFile_Security(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	bookDir := filepath.Join(base, "MyBook")
	outsideDir := filepath.Join(base, "Outside")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatalf("mkdir bookDir: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("mkdir outsideDir: %v", err)
	}

	validTrack := filepath.Join(bookDir, "01 - Intro.mp3")
	notAudio := filepath.Join(bookDir, "notes.txt")
	partFile := filepath.Join(bookDir, ".upload-123.part")
	outsideAudio := filepath.Join(outsideDir, "secret.mp3")
	for _, p := range []string{validTrack, notAudio, partFile, outsideAudio} {
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	// Symlink inside bookDir pointing outside bookDir.
	escapeLink := filepath.Join(bookDir, "escape.mp3")
	_ = os.Symlink(outsideAudio, escapeLink)

	full, rel, err := pipeline.ResolveBookTrackFile(bookDir, "01 - Intro.mp3")
	if err != nil {
		t.Fatalf("valid track error: %v", err)
	}
	if full != validTrack || rel != "01 - Intro.mp3" {
		t.Fatalf("got (%q, %q), want (%q, %q)", full, rel, validTrack, "01 - Intro.mp3")
	}

	invalidCases := []string{
		"",
		"../Outside/secret.mp3",
		`..\Outside\secret.mp3`,
		"/etc/passwd",
		"notes.txt",
		".upload-123.part",
		"01 - Intro.mp3\x00.txt",
		"escape.mp3",
	}
	for _, bad := range invalidCases {
		if _, _, err := pipeline.ResolveBookTrackFile(bookDir, bad); !errors.Is(err, pipeline.ErrInvalidTrackPath) {
			t.Errorf("ResolveBookTrackFile(%q) err = %v, want ErrInvalidTrackPath", bad, err)
		}
	}
}

func TestReconcileIncomingFolderTracks_PrunesRemovedAndAddsNew(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	p, st, inDir := newStage1TestPipeline(t)
	ctx := context.Background()

	bookDir := filepath.Join(inDir, "MessyBook")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	genMP3 := func(name, title string) {
		out := filepath.Join(bookDir, name)
		cmd := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1", "-c:a", "libmp3lame", "-b:a", "64k", "-metadata", "title="+title, out)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %v (%s)", name, err, string(b))
		}
	}
	genMP3("01_alpha.mp3", "Probed Alpha")
	genMP3("02_beta.mp3", "Probed Beta")
	genMP3("03_gamma.mp3", "Probed Gamma")

	bookID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		RelativePath: "MessyBook",
		Disposition:  store.DispositionIncoming,
		Author:       "Author",
		Title:        "Messy Book",
		Format:       "mp3",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// Stage custom order reversing 02 ahead of 01, plus an override for 03.
	if _, err := p.SaveIncomingFolderTracks(ctx, bookID, []store.IncomingTrackOverride{
		{RelPath: "02_beta.mp3", TrackNumber: 1, ChapterTitle: "Custom First"},
		{RelPath: "01_alpha.mp3", TrackNumber: 2, ChapterTitle: "Custom Second"},
		{RelPath: "03_gamma.mp3", TrackNumber: 3, ChapterTitle: "Will Be Deleted"},
	}, false); err != nil {
		t.Fatalf("SaveIncomingFolderTracks: %v", err)
	}

	// Now delete 03_gamma.mp3 and add 04_delta.mp3 on disk.
	if err := os.Remove(filepath.Join(bookDir, "03_gamma.mp3")); err != nil {
		t.Fatalf("remove 03_gamma: %v", err)
	}
	genMP3("04_delta.mp3", "Probed Delta")

	_, _, tracks, hasOverrides, err := p.ReconcileIncomingFolderTracks(ctx, bookID)
	if err != nil {
		t.Fatalf("ReconcileIncomingFolderTracks: %v", err)
	}
	if !hasOverrides {
		t.Fatal("expected hasOverrides=true")
	}
	if len(tracks) != 3 {
		t.Fatalf("len(tracks) = %d, want 3", len(tracks))
	}

	// Expected order: 02_beta (1, Custom First), 01_alpha (2, Custom Second), 04_delta (3, Probed Delta).
	wantRel := []string{"02_beta.mp3", "01_alpha.mp3", "04_delta.mp3"}
	wantTitle := []string{"Custom First", "Custom Second", "Probed Delta"}
	for i := range wantRel {
		if tracks[i].RelPath != wantRel[i] || tracks[i].TrackNumber != i+1 || tracks[i].ChapterTitle != wantTitle[i] {
			t.Errorf("track[%d] = %+v, want rel=%q num=%d title=%q", i, tracks[i], wantRel[i], i+1, wantTitle[i])
		}
	}

	// Stale override for removed 03_gamma.mp3 must have been pruned from SQLite.
	dbOverrides, _ := st.ListIncomingTrackOverrides(ctx, bookID)
	for _, ov := range dbOverrides {
		if ov.RelPath == "03_gamma.mp3" {
			t.Errorf("stale override for removed file 03_gamma.mp3 was not pruned")
		}
	}
}
