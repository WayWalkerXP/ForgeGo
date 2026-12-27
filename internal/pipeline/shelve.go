package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// ErrDestinationExists is returned when an atomic move refuses to overwrite an existing file.
var ErrDestinationExists = errors.New("destination already exists")

// AtomicMove moves src to dst without ever overwriting an existing destination.
// On the same filesystem it uses os.Link + os.Remove; across filesystems it
// performs an exclusive-create copy, verifies SHA-256 byte identity, and only
// then removes src.
func AtomicMove(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("creating parent directory for %q: %w", dst, err)
	}

	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("%w: %q", ErrDestinationExists, dst)
	}

	if err := os.Link(src, dst); err == nil {
		if rmErr := os.Remove(src); rmErr != nil {
			// Roll back link if source could not be unlinked so we do not duplicate silently.
			_ = os.Remove(dst)
			return fmt.Errorf("unlinking source %q after link: %w", src, rmErr)
		}
		return nil
	} else if os.IsExist(err) {
		return fmt.Errorf("%w: %q", ErrDestinationExists, dst)
	} else if !isCrossDeviceOrUnsupportedLink(err) {
		return fmt.Errorf("linking %q to %q: %w", src, dst, err)
	}

	// Cross-device fallback: exclusive-create copy, SHA-256 verify, then unlink src.
	if err := copyExclusiveAndVerify(src, dst); err != nil {
		return err
	}
	if err := os.Remove(src); err != nil {
		return fmt.Errorf("copied and verified %q -> %q but failed removing source: %w", src, dst, err)
	}
	return nil
}

// ArchiveOriginal moves an original file or multi-track folder into archiveRoot,
// mirroring its path relative to sourceRoot and never overwriting existing archives.
func ArchiveOriginal(srcPath, sourceRoot, archiveRoot string) (string, error) {
	rel, err := filepath.Rel(sourceRoot, srcPath)
	if err != nil || rel == ".." || filepath.IsAbs(rel) {
		rel = filepath.Base(srcPath)
	}

	desired := filepath.Join(archiveRoot, rel)
	if err := os.MkdirAll(filepath.Dir(desired), 0o755); err != nil {
		return "", fmt.Errorf("creating archive parent for %q: %w", desired, err)
	}
	dest, err := CollisionSafePath(desired, nil)
	if err != nil {
		return "", err
	}

	info, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("stat source %q for archive: %w", srcPath, err)
	}

	// Verify source can be moved/unlinked before copying bytes into archiveRoot
	// so permission errors never leave a duplicate copy stranded in archiveRoot.
	if err := verifySourceMovable(srcPath); err != nil {
		return "", fmt.Errorf("archiving %q -> %q: %w", srcPath, dest, err)
	}

	if !info.IsDir() {
		if err := AtomicMove(srcPath, dest); err != nil {
			return "", fmt.Errorf("archiving file %q -> %q: %w", srcPath, dest, err)
		}
		return dest, nil
	}

	// Directory move: try same-FS rename first (only if dest doesn't exist), then recursive copy + remove.
	if err := os.Rename(srcPath, dest); err == nil {
		return dest, nil
	}

	if err := copyDirVerified(srcPath, dest); err != nil {
		_ = os.RemoveAll(dest)
		return "", fmt.Errorf("archiving folder %q -> %q: %w", srcPath, dest, err)
	}
	if err := os.RemoveAll(srcPath); err != nil {
		return "", fmt.Errorf("removing archived folder %q: %w", srcPath, err)
	}
	return dest, nil
}

func isCrossDeviceOrUnsupportedLink(err error) bool {
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		err = linkErr.Err
	}
	return errors.Is(err, syscall.EXDEV) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EMLINK)
}

func copyExclusiveAndVerify(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", src, err)
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening source %q: %w", src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, srcInfo.Mode().Perm())
	if err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%w: %q", ErrDestinationExists, dst)
		}
		return fmt.Errorf("creating destination %q: %w", dst, err)
	}

	srcHash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, srcHash), in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("copying %q -> %q: %w", src, dst, err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("syncing %q: %w", dst, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("closing %q: %w", dst, err)
	}

	dstHash, err := fileSHA256(dst)
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("verifying destination hash %q: %w", dst, err)
	}
	if hex.EncodeToString(srcHash.Sum(nil)) != dstHash {
		_ = os.Remove(dst)
		return fmt.Errorf("hash mismatch verifying %q -> %q", src, dst)
	}

	_ = os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime())
	return nil
}

func copyDirVerified(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyExclusiveAndVerify(path, target)
	})
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// removeEmptyParents prunes empty directories walking upward from dir, stopping before stopAt.
func removeEmptyParents(dir, stopAt string) {
	cleanStop := filepath.Clean(stopAt)
	curr := filepath.Clean(dir)
	for curr != cleanStop && curr != "." && curr != string(filepath.Separator) {
		entries, err := os.ReadDir(curr)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(curr); err != nil {
			return
		}
		next := filepath.Dir(curr)
		if next == curr {
			return
		}
		curr = next
	}
}
