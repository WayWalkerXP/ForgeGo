package pipeline_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func newDeleteTestPipeline(t *testing.T) (*pipeline.Pipeline, *store.Store, string, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, libDir, stateDir} {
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
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
	}
	return pipeline.New(cfg, st, nil), st, inDir, libDir, base
}

func writeDummyFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestPipeline_DeleteBookPermanently(t *testing.T) {
	t.Parallel()

	t.Run("single incoming file", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pipe, st, inDir, _, _ := newDeleteTestPipeline(t)

		filePath := filepath.Join(inDir, "raw.m4b")
		writeDummyFile(t, filePath, []byte("audio-bytes"))

		id, _ := identity.NewForgeID()
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      id,
			RelativePath: "raw.m4b",
			Disposition:  store.DispositionIncoming,
			Author:       "Author",
			Title:        "Raw Book",
			Format:       "m4b",
		}); err != nil {
			t.Fatalf("CreateBook: %v", err)
		}

		res, err := pipe.DeleteBookPermanently(ctx, id)
		if err != nil {
			t.Fatalf("DeleteBookPermanently: %v", err)
		}
		if res.WasFolder || res.WasMissing || res.DeletedPath != filePath {
			t.Fatalf("unexpected DeleteBookResult: %+v", res)
		}
		if _, err := os.Stat(filePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected file to be deleted, stat err = %v", err)
		}
		if _, err := os.Stat(inDir); err != nil {
			t.Fatalf("incoming_dir must remain intact: %v", err)
		}
		if _, err := st.GetBook(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound in SQLite after delete, got %v", err)
		}
	})

	t.Run("multi-track incoming folder prunes empty parent", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pipe, st, inDir, _, _ := newDeleteTestPipeline(t)

		authorDir := filepath.Join(inDir, "Some Author")
		bookDir := filepath.Join(authorDir, "Some Book")
		writeDummyFile(t, filepath.Join(bookDir, "01.mp3"), []byte("track1"))
		writeDummyFile(t, filepath.Join(bookDir, "02.mp3"), []byte("track2"))

		id, _ := identity.NewForgeID()
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      id,
			RelativePath: "Some Author/Some Book",
			Disposition:  store.DispositionIncoming,
			Author:       "Some Author",
			Title:        "Some Book",
			Format:       "mp3",
		}); err != nil {
			t.Fatalf("CreateBook: %v", err)
		}

		res, err := pipe.DeleteBookPermanently(ctx, id)
		if err != nil {
			t.Fatalf("DeleteBookPermanently: %v", err)
		}
		if !res.WasFolder || res.WasMissing || res.DeletedPath != bookDir {
			t.Fatalf("unexpected DeleteBookResult: %+v", res)
		}
		if _, err := os.Stat(bookDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected book folder deleted, stat err = %v", err)
		}
		if _, err := os.Stat(authorDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected empty parent author folder pruned, stat err = %v", err)
		}
		if _, err := os.Stat(inDir); err != nil {
			t.Fatalf("incoming_dir must remain intact: %v", err)
		}
		if _, err := st.GetBook(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound in SQLite after delete, got %v", err)
		}
	})

	t.Run("shelved library book removes sidecar, empty parents, and clears duplicate link", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pipe, st, inDir, libDir, _ := newDeleteTestPipeline(t)

		authorDir := filepath.Join(libDir, "Frank Herbert")
		seriesDir := filepath.Join(authorDir, "Dune")
		bookDir := filepath.Join(seriesDir, "Dune")
		m4bPath := filepath.Join(bookDir, "Dune.m4b")
		writeDummyFile(t, m4bPath, []byte("library-m4b"))

		libID, _ := identity.NewForgeID()
		if err := identity.WriteSidecar(bookDir, libID); err != nil {
			t.Fatalf("WriteSidecar: %v", err)
		}
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      libID,
			RelativePath: "Frank Herbert/Dune/Dune/Dune.m4b",
			Disposition:  store.DispositionShelved,
			Author:       "Frank Herbert",
			Title:        "Dune",
			Format:       "m4b",
		}); err != nil {
			t.Fatalf("CreateBook library: %v", err)
		}

		// Register an incoming duplicate pointing to the library book.
		incID, _ := identity.NewForgeID()
		writeDummyFile(t, filepath.Join(inDir, "dune_dup.m4b"), []byte("incoming-dup"))
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      incID,
			RelativePath: "dune_dup.m4b",
			Disposition:  store.DispositionIncoming,
			Author:       "Frank Herbert",
			Title:        "Dune",
			Format:       "m4b",
			DuplicateOf:  libID,
		}); err != nil {
			t.Fatalf("CreateBook incoming dup: %v", err)
		}

		res, err := pipe.DeleteBookPermanently(ctx, libID)
		if err != nil {
			t.Fatalf("DeleteBookPermanently: %v", err)
		}
		if res.WasFolder || res.WasMissing || res.DeletedPath != m4bPath {
			t.Fatalf("unexpected DeleteBookResult: %+v", res)
		}
		for _, gone := range []string{m4bPath, identity.SidecarPath(bookDir), bookDir, seriesDir, authorDir} {
			if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected %q to be removed, stat err = %v", gone, err)
			}
		}
		if _, err := os.Stat(libDir); err != nil {
			t.Fatalf("library_dir must remain intact: %v", err)
		}
		if _, err := st.GetBook(ctx, libID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected library book deleted from SQLite, got %v", err)
		}

		incAfter, err := st.GetBook(ctx, incID)
		if err != nil {
			t.Fatalf("GetBook incoming dup: %v", err)
		}
		if incAfter.DuplicateOf != "" {
			t.Errorf("expected incoming DuplicateOf cleared, got %q", incAfter.DuplicateOf)
		}
	})

	t.Run("shared directory preserves sibling audio file", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pipe, st, inDir, _, _ := newDeleteTestPipeline(t)

		sharedDir := filepath.Join(inDir, "Shared")
		targetPath := filepath.Join(sharedDir, "book1.m4b")
		siblingPath := filepath.Join(sharedDir, "book2.m4b")
		writeDummyFile(t, targetPath, []byte("b1"))
		writeDummyFile(t, siblingPath, []byte("b2"))

		id, _ := identity.NewForgeID()
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      id,
			RelativePath: "Shared/book1.m4b",
			Disposition:  store.DispositionIncoming,
			Title:        "Book 1",
			Format:       "m4b",
		}); err != nil {
			t.Fatalf("CreateBook: %v", err)
		}

		if _, err := pipe.DeleteBookPermanently(ctx, id); err != nil {
			t.Fatalf("DeleteBookPermanently: %v", err)
		}
		if _, err := os.Stat(targetPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected target deleted, stat err = %v", err)
		}
		if _, err := os.Stat(siblingPath); err != nil {
			t.Errorf("expected sibling file untouched, stat err = %v", err)
		}
	})

	t.Run("rejects path traversal and absolute paths outside configured roots", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pipe, st, _, _, base := newDeleteTestPipeline(t)

		outsidePath := filepath.Join(base, "outside.m4b")
		writeDummyFile(t, outsidePath, []byte("do-not-delete"))

		cases := []struct {
			name    string
			relPath string
		}{
			{name: "relative traversal", relPath: "../outside.m4b"},
			{name: "absolute outside root", relPath: outsidePath},
			{name: "root dot", relPath: "."},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				id, _ := identity.NewForgeID()
				if _, err := st.CreateBook(ctx, store.Book{
					ForgeID:      id,
					RelativePath: tc.relPath,
					Disposition:  store.DispositionIncoming,
					Title:        "Unsafe",
					Format:       "m4b",
				}); err != nil {
					t.Fatalf("CreateBook: %v", err)
				}

				_, err := pipe.DeleteBookPermanently(ctx, id)
				if !errors.Is(err, pipeline.ErrPathOutsideRoots) {
					t.Fatalf("DeleteBookPermanently(%q) err = %v, want ErrPathOutsideRoots", tc.relPath, err)
				}
				if _, statErr := os.Stat(outsidePath); statErr != nil {
					t.Fatalf("outside file must remain untouched: %v", statErr)
				}
				if _, getErr := st.GetBook(ctx, id); getErr != nil {
					t.Fatalf("SQLite row must remain untouched on rejected delete: %v", getErr)
				}
			})
		}
	})
}
