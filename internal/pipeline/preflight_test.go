package pipeline_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestRun_PreflightFailsFastOnNonWritableFolderWithoutOrphanOutput(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses filesystem DAC permissions")
	}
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

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		LogLevel: "error",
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
	}
	p := pipeline.New(cfg, st, nil)

	bookDir := filepath.Join(inDir, "ReadOnlyBook")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatalf("mkdir bookDir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(bookDir, 0o755) })

	for _, name := range []string{"01 - Opening.mp3", "02 - Ending.mp3"} {
		out := filepath.Join(bookDir, name)
		cmd := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1", "-c:a", "libmp3lame", "-b:a", "64k", "-metadata", "artist=Jane Author", "-metadata", "album=Locked Book", out)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %v (%s)", name, err, string(b))
		}
	}

	if _, err := p.ScanIncoming(ctx, nil); err != nil {
		t.Fatalf("ScanIncoming: %v", err)
	}
	books, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionIncoming})
	if err != nil || len(books) != 1 {
		t.Fatalf("ListBooks = (%d, %v), want 1 incoming book", len(books), err)
	}
	bookID := books[0].ForgeID
	if _, err := st.SetBookIncludeInRun(ctx, bookID, true); err != nil {
		t.Fatalf("SetBookIncludeInRun: %v", err)
	}

	// Simulate an scp-dropped folder lacking group/service write permission.
	if err := os.Chmod(bookDir, 0o555); err != nil {
		t.Fatalf("chmod 0555: %v", err)
	}

	summary, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("Run returned unexpected fatal error: %v", err)
	}
	if len(summary.Results) != 1 {
		t.Fatalf("Results count = %d, want 1", len(summary.Results))
	}
	res := summary.Results[0]
	if !errors.Is(res.Err, pipeline.ErrPermissionPreflight) {
		t.Fatalf("res.Err = %v, want ErrPermissionPreflight", res.Err)
	}
	if res.Converted || res.Shelved {
		t.Fatalf("expected Converted=false Shelved=false on preflight failure, got %+v", res)
	}

	// Verify output_dir and archive_dir are both completely clean (zero orphans/copies).
	if outEntries, _ := os.ReadDir(outDir); len(outEntries) != 0 {
		t.Fatalf("expected empty output_dir, found %d entries", len(outEntries))
	}
	if archEntries, _ := os.ReadDir(archDir); len(archEntries) != 0 {
		t.Fatalf("expected empty archive_dir, found %d entries", len(archEntries))
	}

	// Verify SQLite book state is completely intact for recovery.
	stillIncoming, err := st.GetBook(ctx, bookID)
	if err != nil {
		t.Fatalf("GetBook after failed run: %v", err)
	}
	if stillIncoming.Disposition != store.DispositionIncoming || !stillIncoming.IncludeInRun {
		t.Fatalf("unexpected book state after preflight failure: disp=%s ready=%v", stillIncoming.Disposition, stillIncoming.IncludeInRun)
	}

	// Restore write permission and re-run: book must now convert, archive, and shelve cleanly.
	if err := os.Chmod(bookDir, 0o755); err != nil {
		t.Fatalf("chmod 0755: %v", err)
	}
	summary2, err := p.Run(ctx, pipeline.RunOptions{SkipSettle: true, RequireReady: true})
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(summary2.Results) != 1 || summary2.Results[0].Err != nil || !summary2.Results[0].Shelved {
		t.Fatalf("expected clean shelve after restoring permissions, got %+v", summary2.Results)
	}
}

func TestArchiveOriginal_RejectsNonWritableFolderBeforeCopying(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses filesystem DAC permissions")
	}

	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	archDir := filepath.Join(base, "archive")
	bookDir := filepath.Join(inDir, "LockedFolder")
	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.MkdirAll(archDir, 0o755); err != nil {
		t.Fatalf("mkdir arch: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(bookDir, 0o755) })

	if err := os.WriteFile(filepath.Join(bookDir, "01.mp3"), []byte("audio"), 0o644); err != nil {
		t.Fatalf("write track: %v", err)
	}
	if err := os.Chmod(bookDir, 0o555); err != nil {
		t.Fatalf("chmod 0555: %v", err)
	}

	_, err := pipeline.ArchiveOriginal(bookDir, inDir, archDir)
	if !errors.Is(err, pipeline.ErrPermissionPreflight) {
		t.Fatalf("ArchiveOriginal err = %v, want ErrPermissionPreflight", err)
	}
	if entries, _ := os.ReadDir(archDir); len(entries) != 0 {
		t.Fatalf("expected archive_dir to remain empty on preflight rejection, found %d entries", len(entries))
	}
}
