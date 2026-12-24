package pipeline

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MaxArchiveFileBytes caps any single extracted entry (8 GiB) as a zip-bomb safeguard.
	MaxArchiveFileBytes int64 = 8 << 30
	// MaxArchiveTotalBytes caps total uncompressed bytes extracted from one archive (16 GiB).
	MaxArchiveTotalBytes int64 = 16 << 30
)

// ErrUnsafeArchiveEntry is returned when an archive contains a path traversal or unsafe link.
var ErrUnsafeArchiveEntry = errors.New("unsafe archive entry")

// ExtractResult describes the extracted directory and files from one archive.
type ExtractResult struct {
	ArchivePath    string
	DestinationDir string
	ExtractedFiles []string
}

// IsArchive reports whether path is a supported archive format (.zip, .tar, .tar.gz, .tgz).
func IsArchive(path string) bool {
	lower := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(lower, ".zip") ||
		strings.HasSuffix(lower, ".tar") ||
		strings.HasSuffix(lower, ".tar.gz") ||
		strings.HasSuffix(lower, ".tgz")
}

// ExtractArchive safely extracts a zip or tar(.gz) archive into a collision-safe
// directory under destParent, rejecting path traversal, symlinks, and oversized entries.
func ExtractArchive(ctx context.Context, archivePath, destParent string) (ExtractResult, error) {
	if err := ctx.Err(); err != nil {
		return ExtractResult{}, err
	}

	stem := archiveStem(filepath.Base(archivePath))
	if stem == "" {
		stem = "extracted"
	}
	destDir, err := CollisionSafePath(filepath.Join(destParent, SanitizeComponent(stem)), nil)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("choosing extraction directory for %q: %w", archivePath, err)
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return ExtractResult{}, fmt.Errorf("creating extraction directory %q: %w", destDir, err)
	}

	lower := strings.ToLower(archivePath)
	var files []string
	switch {
	case strings.HasSuffix(lower, ".zip"):
		files, err = extractZip(ctx, archivePath, destDir)
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		files, err = extractTar(ctx, archivePath, destDir, true)
	case strings.HasSuffix(lower, ".tar"):
		files, err = extractTar(ctx, archivePath, destDir, false)
	default:
		_ = os.RemoveAll(destDir)
		return ExtractResult{}, fmt.Errorf("unsupported archive format: %q", archivePath)
	}

	if err != nil {
		_ = os.RemoveAll(destDir)
		return ExtractResult{}, err
	}

	return ExtractResult{
		ArchivePath:    archivePath,
		DestinationDir: destDir,
		ExtractedFiles: files,
	}, nil
}

func extractZip(ctx context.Context, archivePath, destDir string) ([]string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("opening zip %q: %w", archivePath, err)
	}
	defer zr.Close()

	var (
		totalWritten int64
		extracted    []string
	)
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: symlink %q rejected", ErrUnsafeArchiveEntry, f.Name)
		}

		target, err := safeJoinUnder(destDir, f.Name)
		if err != nil {
			return nil, err
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, fmt.Errorf("creating directory %q: %w", target, err)
			}
			continue
		}

		written, err := extractZipFile(f, target, MaxArchiveFileBytes, MaxArchiveTotalBytes-totalWritten)
		if err != nil {
			return nil, err
		}
		totalWritten += written
		extracted = append(extracted, target)
	}
	return extracted, nil
}

func extractZipFile(f *zip.File, target string, maxSingle, remainingTotal int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, fmt.Errorf("creating parent dir for %q: %w", target, err)
	}
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("opening zip entry %q: %w", f.Name, err)
	}
	defer rc.Close()

	return writeBoundedFile(target, rc, min(maxSingle, remainingTotal))
}

func extractTar(ctx context.Context, archivePath, destDir string, gzipped bool) ([]string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, fmt.Errorf("opening tar %q: %w", archivePath, err)
	}
	defer f.Close()

	var r io.Reader = f
	if gzipped {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("opening gzip reader for %q: %w", archivePath, err)
		}
		defer gz.Close()
		r = gz
	}

	tr := tar.NewReader(r)
	var (
		totalWritten int64
		extracted    []string
	)

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading tar entry in %q: %w", archivePath, err)
		}

		switch hdr.Typeflag {
		case tar.TypeSymlink, tar.TypeLink:
			return nil, fmt.Errorf("%w: link entry %q rejected", ErrUnsafeArchiveEntry, hdr.Name)
		case tar.TypeDir:
			target, err := safeJoinUnder(destDir, hdr.Name)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, fmt.Errorf("creating directory %q: %w", target, err)
			}
		case tar.TypeReg:
			target, err := safeJoinUnder(destDir, hdr.Name)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return nil, fmt.Errorf("creating parent dir for %q: %w", target, err)
			}
			written, err := writeBoundedFile(target, tr, min(MaxArchiveFileBytes, MaxArchiveTotalBytes-totalWritten))
			if err != nil {
				return nil, err
			}
			totalWritten += written
			extracted = append(extracted, target)
		}
	}
	return extracted, nil
}

func writeBoundedFile(target string, r io.Reader, limit int64) (int64, error) {
	if limit < 0 {
		return 0, fmt.Errorf("%w: archive extraction limit exceeded", ErrUnsafeArchiveEntry)
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("creating extracted file %q: %w", target, err)
	}
	defer out.Close()

	written, err := io.Copy(out, io.LimitReader(r, limit+1))
	if err != nil {
		return 0, fmt.Errorf("extracting %q: %w", target, err)
	}
	if written > limit {
		return 0, fmt.Errorf("%w: entry %q exceeds size limit", ErrUnsafeArchiveEntry, filepath.Base(target))
	}
	return written, nil
}

func safeJoinUnder(destDir, entryName string) (string, error) {
	// Normalize both slash styles before checking locality so Windows-style "..\evil" is caught on Linux too.
	normalized := strings.ReplaceAll(entryName, `\`, "/")
	cleaned := filepath.Clean(filepath.FromSlash(normalized))
	if cleaned == "." {
		return destDir, nil
	}
	if filepath.IsAbs(cleaned) || !filepath.IsLocal(cleaned) {
		return "", fmt.Errorf("%w: path traversal %q", ErrUnsafeArchiveEntry, entryName)
	}

	target := filepath.Join(destDir, cleaned)
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes destination %q", ErrUnsafeArchiveEntry, entryName)
	}
	return target, nil
}

func archiveStem(filename string) string {
	lower := strings.ToLower(filename)
	for _, suffix := range []string{".tar.gz", ".tgz", ".zip", ".tar"} {
		if strings.HasSuffix(lower, suffix) {
			return filename[:len(filename)-len(suffix)]
		}
	}
	return strings.TrimSuffix(filename, filepath.Ext(filename))
}
