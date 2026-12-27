package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// ErrShelfCollision indicates the rendered target folder in library_dir already
// contains another audiobook and shelving must be held to preserve the strict
// one-.m4b-per-folder Audiobookshelf invariant.
var ErrShelfCollision = errors.New("target library folder already contains an audiobook")

// ShelfCollisionError provides structured details about a blocked shelving collision.
type ShelfCollisionError struct {
	TargetDir       string
	ExistingPath    string
	CollidingBookID string
}

func (e *ShelfCollisionError) Error() string {
	if e.ExistingPath != "" {
		return fmt.Sprintf("%s: %s (existing: %s)", ErrShelfCollision, e.TargetDir, filepath.Base(e.ExistingPath))
	}
	return fmt.Sprintf("%s: %s", ErrShelfCollision, e.TargetDir)
}

func (e *ShelfCollisionError) Unwrap() error {
	return ErrShelfCollision
}

// ReplaceDuplicateOptions customizes upgrading an existing shelved Library copy
// with a replacement Incoming copy.
type ReplaceDuplicateOptions struct {
	// CopyLibraryTags copies non-empty curated metadata (and embedded/URL cover
	// when incoming lacks one) from the retired library book onto the incoming book.
	CopyLibraryTags bool
	// PreserveBitrate overrides book.PreserveBitrate when non-nil so high-bitrate
	// replacements can bypass the default downcode cap.
	PreserveBitrate *bool
}

// RenderedBookShelfDir returns the absolute target book directory in library_dir
// for b using configured naming templates and b.ShelfSuffix.
func (p *Pipeline) RenderedBookShelfDir(b store.Book) (string, bool) {
	if !p.cfg.CanShelve() {
		return "", false
	}
	meta := overlayBookMetadata(media.Metadata{}, b)
	if !HasValidCoreMetadata(meta.EffectiveAuthor(), meta.EffectiveTitle()) {
		return "", false
	}
	desired, err := RenderShelfPathWithSuffix(
		p.cfg.Paths.LibraryDir,
		p.cfg.Naming.ShelfTemplate,
		p.cfg.Naming.FilenameTemplate,
		meta,
		b.ShelfSuffix,
		".m4b",
	)
	if err != nil {
		return "", false
	}
	return filepath.Clean(filepath.Dir(desired)), true
}

// DetectIncomingCollision checks whether an incoming book collides with a shelved
// library book either by occupying the same target folder on disk in library_dir
// (including unsynced folders) or by matching a tracked shelved book in SQLite.
func (p *Pipeline) DetectIncomingCollision(ctx context.Context, b store.Book) (collidingForgeID string, reason string, collided bool) {
	// 1. Physical folder collision on library_dir is NEVER ignored (strict 1 M4B/folder).
	if incDir, ok := p.RenderedBookShelfDir(b); ok {
		if occDir, occFiles := findOccupiedBookDir(p.cfg.Paths.LibraryDir, incDir); len(occFiles) > 0 {
			if occBook, ok := p.ensureLibraryFolderIndexed(ctx, occDir, occFiles, b.ForgeID); ok {
				return occBook.ForgeID, "Target library folder already occupied (" + p.relativePath(occDir) + ")", true
			}
		}
	}

	// 2. Existing DuplicateOf link: keep if the linked shelved book still exists and still matches.
	if existingDup := strings.TrimSpace(b.DuplicateOf); existingDup != "" && existingDup != b.ForgeID {
		if target, err := p.store.GetBook(ctx, existingDup); err == nil && target.Disposition == store.DispositionShelved {
			if p.isDisambiguatedKeepBoth(b, target) {
				// User explicitly disambiguated shelf folder away from target.
			} else if p.booksStillMatch(b, target) {
				return target.ForgeID, p.duplicateMatchReason(b, target), true
			}
		}
	}

	// 3. SQLite shelved duplicate match (fingerprint, ASIN, or Author+Title).
	if dupBook, matchReason, found := p.store.FindShelvedDuplicate(ctx, b.Fingerprint, b.AudibleASIN, b.Author, b.Title); found && dupBook.ForgeID != b.ForgeID {
		if p.isDisambiguatedKeepBoth(b, dupBook) {
			return "", "", false
		}
		return dupBook.ForgeID, matchReason, true
	}

	return "", "", false
}

// KeepBothIncomingDuplicate resolves an incoming duplicate as a separate book/edition
// by validating that its rendered shelf folder (with optional rawShelfSuffix) does not
// collide with the existing library copy or any occupied folder on disk, then clearing
// DuplicateOf and recording DuplicateIgnoredOf so future scans do not re-flag it.
func (p *Pipeline) KeepBothIncomingDuplicate(ctx context.Context, incomingForgeID, rawShelfSuffix string) (store.Book, string, error) {
	inc, err := p.store.GetBook(ctx, incomingForgeID)
	if err != nil {
		return store.Book{}, "", err
	}
	if inc.Disposition == store.DispositionShelved {
		return store.Book{}, "", errors.New("book is already shelved in library")
	}

	inc.ShelfSuffix = FormatShelfSuffix(rawShelfSuffix)
	if !HasValidCoreMetadata(inc.Author, inc.Title) {
		return store.Book{}, "", fmt.Errorf("%w: edit Author and Title before keeping both copies", ErrMissingCoreMetadata)
	}

	var relTargetDir string
	if p.cfg.CanShelve() {
		incDir, ok := p.RenderedBookShelfDir(inc)
		if !ok {
			return store.Book{}, "", errors.New("could not render target shelf folder for incoming book")
		}
		relTargetDir = p.relativePath(incDir)

		if inc.DuplicateOf != "" {
			if lib, err := p.store.GetBook(ctx, inc.DuplicateOf); err == nil && lib.Disposition == store.DispositionShelved {
				if p.booksCollideOnShelf(inc, lib) {
					return store.Book{}, "", fmt.Errorf(
						"target folder %q collides with the existing Library copy - pick or enter a folder disambiguator (such as narrator, edition, or ASIN) or edit the Title first",
						relTargetDir,
					)
				}
			}
		}

		if occDir, occFiles := findOccupiedBookDir(p.cfg.Paths.LibraryDir, incDir); len(occFiles) > 0 {
			return store.Book{}, "", fmt.Errorf(
				"target folder %q already contains an audiobook on disk (%s) - choose a distinct folder disambiguator",
				p.relativePath(occDir),
				filepath.Base(occFiles[0]),
			)
		}
	}

	prevDup := inc.DuplicateOf
	inc.DuplicateOf = ""
	if prevDup != "" {
		inc.DuplicateIgnoredOf = prevDup
	}
	updated, err := p.store.UpdateBook(ctx, inc)
	if err != nil {
		return store.Book{}, "", err
	}
	return updated, relTargetDir, nil
}

func (p *Pipeline) isDisambiguatedKeepBoth(inc, lib store.Book) bool {
	if !HasValidCoreMetadata(inc.Author, inc.Title) {
		return false
	}
	if inc.DuplicateIgnoredOf != lib.ForgeID && strings.TrimSpace(inc.ShelfSuffix) == "" {
		return false
	}
	return !p.booksCollideOnShelf(inc, lib)
}

func (p *Pipeline) booksStillMatch(inc, lib store.Book) bool {
	if !HasValidCoreMetadata(inc.Author, inc.Title) {
		return true
	}
	if inc.Fingerprint != "" && inc.Fingerprint == lib.Fingerprint {
		return true
	}
	if a := strings.TrimSpace(inc.AudibleASIN); a != "" && strings.EqualFold(a, strings.TrimSpace(lib.AudibleASIN)) {
		return true
	}
	if strings.TrimSpace(inc.Author) != "" && strings.TrimSpace(inc.Title) != "" &&
		strings.EqualFold(strings.TrimSpace(inc.Author), strings.TrimSpace(lib.Author)) &&
		strings.EqualFold(strings.TrimSpace(inc.Title), strings.TrimSpace(lib.Title)) {
		return true
	}
	return p.booksCollideOnShelf(inc, lib)
}

func (p *Pipeline) duplicateMatchReason(inc, lib store.Book) string {
	switch {
	case inc.Fingerprint != "" && inc.Fingerprint == lib.Fingerprint:
		return "Exact audio fingerprint match"
	case strings.TrimSpace(inc.AudibleASIN) != "" && strings.EqualFold(strings.TrimSpace(inc.AudibleASIN), strings.TrimSpace(lib.AudibleASIN)):
		return "Matching Audible ASIN (" + strings.ToUpper(strings.TrimSpace(inc.AudibleASIN)) + ")"
	case strings.TrimSpace(inc.Author) != "" && strings.TrimSpace(inc.Title) != "" &&
		strings.EqualFold(strings.TrimSpace(inc.Author), strings.TrimSpace(lib.Author)) &&
		strings.EqualFold(strings.TrimSpace(inc.Title), strings.TrimSpace(lib.Title)):
		return "Matching Author & Title"
	case p.booksCollideOnShelf(inc, lib):
		return "Target library folder collision"
	default:
		return "Matching book in Library"
	}
}

func (p *Pipeline) booksCollideOnShelf(inc, lib store.Book) bool {
	incDir, ok := p.RenderedBookShelfDir(inc)
	if !ok {
		return false
	}

	if libLive, liveOK := p.resolveBookPathFromModel(lib); liveOK {
		libLiveDir := libLive
		if info, err := os.Stat(libLive); err == nil && !info.IsDir() {
			libLiveDir = filepath.Dir(libLive)
		}
		if strings.EqualFold(filepath.Clean(incDir), filepath.Clean(libLiveDir)) {
			return true
		}
	}

	if strings.TrimSpace(lib.RelativePath) != "" && p.cfg.Paths.LibraryDir != "" {
		libRelFull := lib.RelativePath
		if !filepath.IsAbs(libRelFull) {
			libRelFull = filepath.Join(p.cfg.Paths.LibraryDir, filepath.FromSlash(libRelFull))
		}
		if strings.EqualFold(filepath.Clean(incDir), filepath.Clean(filepath.Dir(libRelFull))) {
			return true
		}
	}

	if libRenderedDir, rOK := p.RenderedBookShelfDir(lib); rOK {
		if strings.EqualFold(filepath.Clean(incDir), filepath.Clean(libRenderedDir)) {
			return true
		}
	}

	return false
}

// findOccupiedBookDir checks whether targetDir (or a case-insensitive sibling
// directory in its parent) inside libraryRoot already contains any audio file.
func findOccupiedBookDir(libraryRoot, targetDir string) (string, []string) {
	if strings.TrimSpace(libraryRoot) == "" || strings.TrimSpace(targetDir) == "" {
		return "", nil
	}
	cleanRoot := filepath.Clean(libraryRoot)
	cleanTarget := filepath.Clean(targetDir)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", nil
	}

	if files := audioFilesInDir(cleanTarget); len(files) > 0 {
		return cleanTarget, files
	}

	parent := filepath.Dir(cleanTarget)
	wantBase := filepath.Base(cleanTarget)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", nil
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.EqualFold(e.Name(), wantBase) {
			continue
		}
		candDir := filepath.Join(parent, e.Name())
		if files := audioFilesInDir(candDir); len(files) > 0 {
			return candDir, files
		}
	}
	return "", nil
}

func audioFilesInDir(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(dir, e.Name())
		if IsInProgress(full) || !IsAudioFile(full) {
			continue
		}
		files = append(files, full)
	}
	sort.Slice(files, func(i, j int) bool {
		return NaturalLess(files[i], files[j])
	})
	return files
}

// ensureLibraryFolderIndexed resolves an occupied book folder inside library_dir
// to a tracked shelved store.Book, performing a read-only single-folder import
// (without modifying audio files) if SyncLibrary has not yet indexed it.
func (p *Pipeline) ensureLibraryFolderIndexed(ctx context.Context, occupiedDir string, audioFiles []string, excludeForgeID string) (store.Book, bool) {
	if len(audioFiles) == 0 {
		return store.Book{}, false
	}
	primary := audioFiles[0]
	rel := p.relativePath(primary)

	sidecarID, sidecarErr := identity.ReadSidecar(occupiedDir)
	if sidecarErr != nil || !identity.IsValidForgeID(sidecarID) {
		sidecarID = ""
	}

	if sidecarID != "" && sidecarID != excludeForgeID {
		if b, err := p.store.GetBook(ctx, sidecarID); err == nil {
			if b.Disposition != store.DispositionShelved || b.RelativePath != rel {
				b.Disposition = store.DispositionShelved
				b.RelativePath = rel
				if updated, updErr := p.store.UpdateBook(ctx, b); updErr == nil {
					b = updated
				}
			}
			return b, true
		}
	}

	if b, err := p.store.GetBookByRelativePath(ctx, rel); err == nil && b.ForgeID != excludeForgeID {
		if b.Disposition != store.DispositionShelved {
			b.Disposition = store.DispositionShelved
			if updated, updErr := p.store.UpdateBook(ctx, b); updErr == nil {
				b = updated
			}
		}
		if sidecarID != b.ForgeID {
			_ = identity.WriteSidecar(occupiedDir, b.ForgeID)
		}
		return b, true
	}

	// Read-only single-folder import of an unsynced library book.
	st, statErr := os.Stat(primary)
	var fileSize, fileMtime int64
	if statErr == nil {
		fileSize = st.Size()
		fileMtime = st.ModTime().Unix()
	}

	meta, err := media.ReadTags(ctx, primary)
	if err != nil {
		meta = media.Metadata{}
	}

	var (
		totalDur    float64
		primaryInfo media.AudioInfo
	)
	for idx, f := range audioFiles {
		info, probeErr := media.Probe(ctx, f)
		if probeErr != nil {
			continue
		}
		if idx == 0 {
			primaryInfo = info
		}
		totalDur += info.DurationSec
	}

	fp, _ := identity.Fingerprint(primary, totalDur)

	var (
		forgeID    string
		tagStamped bool
	)
	if identity.IsValidForgeID(meta.ForgeID) && meta.ForgeID != excludeForgeID {
		forgeID = meta.ForgeID
		tagStamped = true
	} else if sidecarID != "" && sidecarID != excludeForgeID {
		forgeID = sidecarID
	} else {
		minted, mintErr := identity.NewForgeID()
		if mintErr != nil {
			return store.Book{}, false
		}
		forgeID = minted
	}

	if sidecarID != forgeID {
		_ = identity.WriteSidecar(occupiedDir, forgeID)
	}

	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(primary)), ".")
	hasCoverVal := primaryInfo.Artwork != nil || media.HasFolderCover(occupiedDir)
	chapterCountVal := primaryInfo.ChapterCount
	trackCountVal := max(1, len(audioFiles))
	if prev, err := p.store.GetBook(ctx, forgeID); err == nil {
		prev.Fingerprint = fp
		prev.RelativePath = rel
		prev.Disposition = store.DispositionShelved
		prev.DurationSec = totalDur
		prev.BitrateKbps = primaryInfo.BitrateKbps()
		prev.Channels = primaryInfo.Channels
		prev.Format = format
		prev.TagStamped = tagStamped || prev.TagStamped
		prev.FileSize = fileSize
		prev.FileMtime = fileMtime
		prev.HasCover = &hasCoverVal
		prev.ChapterCount = &chapterCountVal
		prev.TrackCount = &trackCountVal
		applyMetadataToBook(&prev, meta)
		if updated, updErr := p.store.UpdateBook(ctx, prev); updErr == nil {
			return updated, true
		}
		return prev, true
	}

	libBook := store.Book{
		ForgeID:      forgeID,
		Fingerprint:  fp,
		RelativePath: rel,
		Disposition:  store.DispositionShelved,
		DurationSec:  totalDur,
		BitrateKbps:  primaryInfo.BitrateKbps(),
		Channels:     primaryInfo.Channels,
		Format:       format,
		TagStamped:   tagStamped,
		FileSize:     fileSize,
		FileMtime:    fileMtime,
		HasCover:     &hasCoverVal,
		ChapterCount: &chapterCountVal,
		TrackCount:   &trackCountVal,
	}
	applyMetadataToBook(&libBook, meta)
	if strings.TrimSpace(libBook.Title) == "" {
		libBook.Title = strings.TrimSuffix(filepath.Base(primary), filepath.Ext(primary))
	}
	created, err := p.store.CreateBook(ctx, libBook)
	if err != nil {
		p.logger.Warn("failed indexing colliding unsynced library book", "path", primary, "err", err)
		return store.Book{}, false
	}
	return created, true
}
