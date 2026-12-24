package pipeline_test

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/pipeline"
)

func TestExtractArchive_ZipAndTarGz(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	// Create valid zip.
	zipPath := filepath.Join(dir, "book-pack.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("chapter1.txt")
	if err != nil {
		t.Fatalf("zip create entry: %v", err)
	}
	_, _ = w.Write([]byte("chapter 1 content"))
	_ = zw.Close()
	_ = zf.Close()

	res, err := pipeline.ExtractArchive(ctx, zipPath, dir)
	if err != nil {
		t.Fatalf("ExtractArchive zip: %v", err)
	}
	if len(res.ExtractedFiles) != 1 {
		t.Fatalf("extracted count = %d, want 1", len(res.ExtractedFiles))
	}
	data, err := os.ReadFile(res.ExtractedFiles[0])
	if err != nil || string(data) != "chapter 1 content" {
		t.Fatalf("unexpected extracted content: %q (err=%v)", string(data), err)
	}

	// Create valid tar.gz.
	tgzPath := filepath.Join(dir, "bundle.tar.gz")
	tf, err := os.Create(tgzPath)
	if err != nil {
		t.Fatalf("create tgz: %v", err)
	}
	gz := gzip.NewWriter(tf)
	tw := tar.NewWriter(gz)
	payload := []byte("tar audio placeholder")
	_ = tw.WriteHeader(&tar.Header{Name: "sub/track.txt", Mode: 0o644, Size: int64(len(payload))})
	_, _ = tw.Write(payload)
	_ = tw.Close()
	_ = gz.Close()
	_ = tf.Close()

	resTgz, err := pipeline.ExtractArchive(ctx, tgzPath, dir)
	if err != nil {
		t.Fatalf("ExtractArchive tar.gz: %v", err)
	}
	if len(resTgz.ExtractedFiles) != 1 {
		t.Fatalf("tar.gz extracted count = %d, want 1", len(resTgz.ExtractedFiles))
	}
}

func TestExtractArchive_RejectsPathTraversal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	evilZip := filepath.Join(dir, "evil.zip")
	f, err := os.Create(evilZip)
	if err != nil {
		t.Fatalf("create evil zip: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatalf("zip create traversal entry: %v", err)
	}
	_, _ = w.Write([]byte("pwned"))
	_ = zw.Close()
	_ = f.Close()

	if _, err := pipeline.ExtractArchive(ctx, evilZip, dir); !errors.Is(err, pipeline.ErrUnsafeArchiveEntry) {
		t.Fatalf("ExtractArchive evil zip err = %v, want ErrUnsafeArchiveEntry", err)
	}

	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("path traversal file was written outside extraction root")
	}
}
