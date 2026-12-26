package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

// ErrPathOutsideRoots is returned when a book's recorded path resolves to or
// escapes outside all configured audiobook root directories.
var ErrPathOutsideRoots = errors.New("book path is outside configured directories")

// BookDiskTarget describes the resolved on-disk file or folder for a tracked book.
type BookDiskTarget struct {
	Exists     bool
	Path       string
	RootDir    string
	IsFolder   bool
	AudioFiles int
	TotalBytes int64
}

// DeleteBookResult summarizes a permanent book + disk deletion.
type DeleteBookResult struct {
	Book        store.Book
	DeletedPath string
	WasFolder   bool
	WasMissing  bool
}

// InspectBookDiskTarget safely resolves a book's on-disk file or folder within
// the configured root directories without following symlinks outside those roots.
func (p *Pipeline) InspectBookDiskTarget(book store.Book) (BookDiskTarget, error) {
	rawPath := strings.TrimSpace(book.RelativePath)
	if rawPath == "" {
		return BookDiskTarget{Exists: false}, nil
	}

	absRoots := p.orderedDiskRoots(book.Disposition)
	if len(absRoots) == 0 {
		return BookDiskTarget{}, fmt.Errorf("%w: no configured root directories", ErrPathOutsideRoots)
	}

	if filepath.IsAbs(rawPath) {
		cand := filepath.Clean(rawPath)
		var matchedRoot string
		for _, root := range absRoots {
			if isStrictlyWithinDir(cand, root) {
				matchedRoot = root
				break
			}
		}
		if matchedRoot == "" {
			return BookDiskTarget{}, fmt.Errorf("%w: %q", ErrPathOutsideRoots, rawPath)
		}
		return inspectResolvedTarget(cand, matchedRoot, book.FileSize)
	}

	norm := filepath.FromSlash(strings.ReplaceAll(rawPath, `\`, "/"))
	if filepath.IsAbs(norm) || !filepath.IsLocal(norm) {
		return BookDiskTarget{}, fmt.Errorf("%w: %q", ErrPathOutsideRoots, rawPath)
	}

	for _, root := range absRoots {
		cand := filepath.Join(root, norm)
		if !isStrictlyWithinDir(cand, root) {
			return BookDiskTarget{}, fmt.Errorf("%w: %q", ErrPathOutsideRoots, rawPath)
		}
		target, err := inspectResolvedTarget(cand, root, book.FileSize)
		if err != nil {
			return BookDiskTarget{}, err
		}
		if target.Exists {
			return target, nil
		}
	}

	return BookDiskTarget{Exists: false}, nil
}

// DeleteBookPermanently permanently removes a book's audio file or multi-track
// folder from disk (plus its .forge_id sidecar and empty parent folders within
// the configured root) and purges its SQLite record and duplicate links.
func (p *Pipeline) DeleteBookPermanently(ctx context.Context, forgeID string) (DeleteBookResult, error) {
	book, err := p.store.GetBook(ctx, forgeID)
	if err != nil {
		return DeleteBookResult{}, err
	}

	target, err := p.InspectBookDiskTarget(book)
	if err != nil {
		return DeleteBookResult{}, err
	}

	if target.Exists {
		if !isStrictlyWithinDir(target.Path, target.RootDir) {
			return DeleteBookResult{}, fmt.Errorf("%w: %q", ErrPathOutsideRoots, target.Path)
		}

		if target.IsFolder {
			if err := os.RemoveAll(target.Path); err != nil {
				return DeleteBookResult{}, fmt.Errorf("deleting book folder %q: %w", target.Path, err)
			}
			removeEmptyParents(filepath.Dir(target.Path), target.RootDir)
		} else {
			if err := os.Remove(target.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return DeleteBookResult{}, fmt.Errorf("deleting book file %q: %w", target.Path, err)
			}
			parentDir := filepath.Dir(target.Path)
			if isStrictlyWithinDir(parentDir, target.RootDir) {
				scPath := identity.SidecarPath(parentDir)
				if _, statErr := os.Lstat(scPath); statErr == nil {
					if scID, scErr := identity.ReadSidecar(parentDir); (scErr == nil && scID == book.ForgeID) || !dirHasAudioFiles(parentDir) {
						_ = os.Remove(scPath)
					}
				}
				removeEmptyParents(parentDir, target.RootDir)
			}
		}
	}

	_ = p.store.ClearDuplicateLinks(ctx, book.ForgeID)
	if err := p.store.DeleteBook(ctx, book.ForgeID); err != nil {
		return DeleteBookResult{}, err
	}

	if p.logger != nil {
		p.logger.Info("permanently deleted book",
			"forge_id", book.ForgeID,
			"disposition", book.Disposition,
			"deleted_path", target.Path,
			"was_missing", !target.Exists,
		)
	}

	return DeleteBookResult{
		Book:        book,
		DeletedPath: target.Path,
		WasFolder:   target.IsFolder,
		WasMissing:  !target.Exists,
	}, nil
}

func (p *Pipeline) orderedDiskRoots(disp store.Disposition) []string {
	var rawRoots []string
	if disp == store.DispositionShelved || disp == store.DispositionMissing {
		rawRoots = []string{p.cfg.Paths.LibraryDir, p.cfg.Paths.OutputDir, p.cfg.Paths.IncomingDir}
	} else {
		rawRoots = []string{p.cfg.Paths.IncomingDir, p.cfg.Paths.OutputDir, p.cfg.Paths.LibraryDir}
	}

	absRoots := make([]string, 0, len(rawRoots))
	seen := make(map[string]struct{}, len(rawRoots))
	for _, r := range rawRoots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			continue
		}
		clean := filepath.Clean(abs)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		absRoots = append(absRoots, clean)
	}
	return absRoots
}

func inspectResolvedTarget(cand, absRoot string, fallbackBytes int64) (BookDiskTarget, error) {
	info, err := os.Lstat(cand)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return BookDiskTarget{Exists: false}, nil
		}
		return BookDiskTarget{}, fmt.Errorf("inspecting %q: %w", cand, err)
	}

	if err := verifyParentWithinRoot(cand, absRoot); err != nil {
		return BookDiskTarget{}, err
	}

	target := BookDiskTarget{
		Exists:   true,
		Path:     cand,
		RootDir:  absRoot,
		IsFolder: info.IsDir(),
	}

	if info.IsDir() {
		var (
			sum        int64
			audioCount int
		)
		_ = filepath.WalkDir(cand, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if IsAudioFile(d.Name()) {
				audioCount++
			}
			if fi, fiErr := d.Info(); fiErr == nil && fi.Mode().IsRegular() {
				sum += fi.Size()
			}
			return nil
		})
		if sum == 0 {
			sum = fallbackBytes
		}
		target.AudioFiles = audioCount
		target.TotalBytes = sum
		return target, nil
	}

	size := info.Size()
	if size == 0 {
		size = fallbackBytes
	}
	target.AudioFiles = 1
	target.TotalBytes = size
	return target, nil
}

func isStrictlyWithinDir(target, root string) bool {
	cleanRoot := filepath.Clean(root)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func verifyParentWithinRoot(target, absRoot string) error {
	evalRoot, errRoot := filepath.EvalSymlinks(absRoot)
	evalParent, errParent := filepath.EvalSymlinks(filepath.Dir(target))
	if errRoot != nil || errParent != nil {
		return nil
	}
	cleanRoot := filepath.Clean(evalRoot)
	cleanParent := filepath.Clean(evalParent)
	if cleanParent == cleanRoot || isStrictlyWithinDir(cleanParent, cleanRoot) {
		return nil
	}
	return fmt.Errorf("%w: parent symlink escapes configured root", ErrPathOutsideRoots)
}

func dirHasAudioFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if IsAudioFile(e.Name()) {
			return true
		}
	}
	return false
}
