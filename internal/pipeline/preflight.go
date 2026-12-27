package pipeline

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/waywalkerxp/forgego/internal/media"
)

// ErrPermissionPreflight is returned when an incoming candidate or target
// directory lacks the write/move permissions required by the forge process.
var ErrPermissionPreflight = errors.New("permission preflight failed")

// probeDirWritable tests real kernel/ACL/NFS/SMB write permission in dir by
// creating and immediately removing a hidden temp file (ignored by Scan), then
// restoring dir's modification time best-effort.
func probeDirWritable(dir string) error {
	clean := filepath.Clean(dir)
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("%w: directory %q not accessible: %w", ErrPermissionPreflight, clean, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %q is not a directory", ErrPermissionPreflight, clean)
	}

	f, err := os.CreateTemp(clean, ".forge-permcheck-*")
	if err != nil {
		return fmt.Errorf("%w: directory %q is not writable by forge (%w) — ensure forge user/group has write permission (g+w / ACL)", ErrPermissionPreflight, clean, err)
	}
	probePath := f.Name()
	_ = f.Close()
	if rmErr := os.Remove(probePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("%w: cannot remove probe file in %q: %w", ErrPermissionPreflight, clean, rmErr)
	}
	_ = os.Chtimes(clean, info.ModTime(), info.ModTime())
	return nil
}

// verifySourceMovable verifies that srcPath can be moved/unlinked out of its
// parent directory and—when srcPath is a folder—that srcPath and every nested
// subdirectory are writable so rename(2) and cross-FS archive cleanup succeed.
func verifySourceMovable(srcPath string) error {
	clean := filepath.Clean(srcPath)
	info, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("%w: source %q not accessible: %w", ErrPermissionPreflight, clean, err)
	}

	if err := probeDirWritable(filepath.Dir(clean)); err != nil {
		return fmt.Errorf("cannot move %q out of parent directory: %w", filepath.Base(clean), err)
	}

	if !info.IsDir() {
		return nil
	}

	return filepath.WalkDir(clean, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("%w: walking %q: %w", ErrPermissionPreflight, path, walkErr)
		}
		if !d.IsDir() {
			return nil
		}
		if err := probeDirWritable(path); err != nil {
			return fmt.Errorf("incoming folder %q cannot be moved/archived: %w", filepath.Base(clean), err)
		}
		return nil
	})
}

// deepestExistingDirWithinRoot walks upward from targetDir toward rootDir until
// it finds an existing directory (without ever auto-creating rootDir).
func deepestExistingDirWithinRoot(targetDir, rootDir string) (string, error) {
	cleanRoot := filepath.Clean(rootDir)
	rootInfo, err := os.Stat(cleanRoot)
	if err != nil {
		return "", fmt.Errorf("%w: root directory %q does not exist: %w", ErrPermissionPreflight, cleanRoot, err)
	}
	if !rootInfo.IsDir() {
		return "", fmt.Errorf("%w: root %q is not a directory", ErrPermissionPreflight, cleanRoot)
	}

	curr := filepath.Clean(targetDir)
	if curr != cleanRoot && !isStrictlyWithinDir(curr, cleanRoot) {
		return cleanRoot, nil
	}
	for {
		if info, statErr := os.Stat(curr); statErr == nil && info.IsDir() {
			return curr, nil
		}
		if curr == cleanRoot {
			return cleanRoot, nil
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return cleanRoot, nil
		}
		curr = parent
	}
}

// preflightCandidatePermissions verifies source and destination writability
// before spending CPU on ffmpeg conversion or mutating disk.
func (p *Pipeline) preflightCandidatePermissions(cand Candidate, meta media.Metadata, shelfSuffix string, needsConvert bool, disableShelve bool) error {
	if err := verifySourceMovable(cand.Path); err != nil {
		return err
	}

	if needsConvert {
		outDir := p.cfg.Paths.OutputDir
		if strings.TrimSpace(outDir) == "" {
			outDir = filepath.Dir(cand.Path)
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return fmt.Errorf("%w: creating output_dir %q: %w", ErrPermissionPreflight, outDir, err)
		}
		if err := probeDirWritable(outDir); err != nil {
			return err
		}

		if strings.TrimSpace(p.cfg.Paths.ArchiveDir) != "" {
			rel, err := filepath.Rel(p.cfg.Paths.IncomingDir, cand.Path)
			if err != nil || rel == ".." || filepath.IsAbs(rel) {
				rel = filepath.Base(cand.Path)
			}
			archParent := filepath.Dir(filepath.Join(p.cfg.Paths.ArchiveDir, rel))
			if err := os.MkdirAll(archParent, 0o755); err != nil {
				return fmt.Errorf("%w: creating archive parent %q: %w", ErrPermissionPreflight, archParent, err)
			}
			if err := probeDirWritable(archParent); err != nil {
				return err
			}
		}
	} else if strings.TrimSpace(p.cfg.Paths.OutputDir) != "" && (!p.cfg.CanShelve() || disableShelve) {
		if err := os.MkdirAll(p.cfg.Paths.OutputDir, 0o755); err != nil {
			return fmt.Errorf("%w: creating output_dir %q: %w", ErrPermissionPreflight, p.cfg.Paths.OutputDir, err)
		}
		if err := probeDirWritable(p.cfg.Paths.OutputDir); err != nil {
			return err
		}
	}

	if p.cfg.CanShelve() && !disableShelve {
		targetDir := p.cfg.Paths.LibraryDir
		if HasValidCoreMetadata(meta.EffectiveAuthor(), meta.EffectiveTitle()) {
			if desired, err := RenderShelfPathWithSuffix(
				p.cfg.Paths.LibraryDir,
				p.cfg.Naming.ShelfTemplate,
				p.cfg.Naming.FilenameTemplate,
				meta,
				shelfSuffix,
				".m4b",
			); err == nil {
				targetDir = filepath.Dir(desired)
			}
		}
		ancestor, err := deepestExistingDirWithinRoot(targetDir, p.cfg.Paths.LibraryDir)
		if err != nil {
			return err
		}
		if err := probeDirWritable(ancestor); err != nil {
			return err
		}
	}

	return nil
}
