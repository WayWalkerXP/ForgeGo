package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

var (
	// ErrNotIncomingFolder is returned when track editing is requested on a non-folder
	// or already-shelved book.
	ErrNotIncomingFolder = errors.New("track editor is only available for incoming folder books")
	// ErrInvalidTrackPath is returned when a track rel_path is invalid or escapes the book folder.
	ErrInvalidTrackPath = errors.New("invalid track path")

	// Matches leading track numbers when followed by a separator and title text, e.g.:
	//   "01 - Prologue", "Track 02 - Intro", "[03] Arrival", "(04) Finale", "1-02. Scene", "01. Chapter"
	leadingTrackPrefixSepRe = regexp.MustCompile(`(?i)^\s*(?:track\s*)?(?:\[\s*\d+(?:[.-]\d+)?\s*\]|\(\s*\d+(?:[.-]\d+)?\s*\)|\d+(?:[.-]\d+)?)\s*[-–—.:_]+\s*(.+?)\s*$`)
	// Matches leading bracketed or zero-padded track numbers followed by whitespace and non-digit text, e.g.:
	//   "[01] Prologue", "(02) Awakening", "Track 03 Awakening", "01 Prologue"
	leadingTrackPrefixSpaceRe = regexp.MustCompile(`(?i)^\s*(?:track\s+\d+|(?:\[\s*\d+\s*\]|\(\s*\d+\s*\))|0\d+)\s+(.+?)\s*$`)
)

// FolderTrack represents one reconciled audio track in a multi-file incoming folder book.
type FolderTrack struct {
	RelPath       string  `json:"rel_path"`
	FullPath      string  `json:"-"`
	NaturalIndex  int     `json:"natural_index"`  // 1..N natural filename order
	TrackNumber   int     `json:"track_number"`   // 1..N effective order
	ChapterTitle  string  `json:"chapter_title"`  // effective chapter title
	DetectedTitle string  `json:"detected_title"` // probed embedded tag or filename stem
	FilenameTitle string  `json:"filename_title"` // cleaned title derived from filename
	DurationSec   float64 `json:"duration_sec"`
	HasOverride   bool    `json:"has_override"`
}

// CleanTitleFromFilename derives a human-readable chapter title from a track filename
// by stripping the extension and common leading track-number prefixes.
func CleanTitleFromFilename(relPath string) string {
	base := filepath.Base(filepath.FromSlash(strings.ReplaceAll(relPath, `\`, "/")))
	ext := filepath.Ext(base)
	stem := strings.TrimSpace(strings.TrimSuffix(base, ext))
	if stem == "" {
		return ""
	}
	if strings.Contains(stem, "_") && !strings.Contains(stem, " ") {
		stem = strings.ReplaceAll(stem, "_", " ")
	}
	stem = multiSpaceRe.ReplaceAllString(strings.TrimSpace(stem), " ")

	if m := leadingTrackPrefixSepRe.FindStringSubmatch(stem); len(m) == 2 {
		cleaned := strings.TrimSpace(m[1])
		if cleaned != "" {
			return cleaned
		}
	}
	if m := leadingTrackPrefixSpaceRe.FindStringSubmatch(stem); len(m) == 2 {
		cleaned := strings.TrimSpace(m[1])
		if cleaned != "" {
			return cleaned
		}
	}
	return stem
}

// ResolveBookTrackFile validates that rawRelPath points to an existing, non-hidden,
// supported audio file strictly inside bookDir (blocking path traversal and symlink escapes).
func ResolveBookTrackFile(bookDir, rawRelPath string) (fullPath string, cleanRel string, err error) {
	if strings.TrimSpace(bookDir) == "" {
		return "", "", fmt.Errorf("%w: book folder is empty", ErrInvalidTrackPath)
	}
	absBookDir, err := filepath.Abs(bookDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolving book folder: %v", ErrInvalidTrackPath, err)
	}
	dirInfo, err := os.Stat(absBookDir)
	if err != nil {
		return "", "", err
	}
	if !dirInfo.IsDir() {
		return "", "", fmt.Errorf("%w: book path is not a folder", ErrInvalidTrackPath)
	}

	if strings.TrimSpace(rawRelPath) == "" {
		return "", "", fmt.Errorf("%w: track path is empty", ErrInvalidTrackPath)
	}
	if strings.ContainsRune(rawRelPath, '\x00') || strings.ContainsRune(rawRelPath, '\\') || strings.HasPrefix(rawRelPath, "/") {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidTrackPath, rawRelPath)
	}

	relOS := filepath.FromSlash(rawRelPath)
	if filepath.IsAbs(relOS) || !filepath.IsLocal(relOS) {
		return "", "", fmt.Errorf("%w: %q escapes book folder", ErrInvalidTrackPath, rawRelPath)
	}

	cand := filepath.Join(absBookDir, relOS)
	if !isStrictlyWithinDir(cand, absBookDir) {
		return "", "", fmt.Errorf("%w: %q escapes book folder", ErrInvalidTrackPath, rawRelPath)
	}

	linfo, err := os.Lstat(cand)
	if err != nil {
		return "", "", err
	}

	evalRoot, errRoot := filepath.EvalSymlinks(absBookDir)
	evalCand, errCand := filepath.EvalSymlinks(cand)
	if errRoot != nil || errCand != nil {
		return "", "", fmt.Errorf("%w: unable to resolve track symlink safely", ErrInvalidTrackPath)
	}
	if !isStrictlyWithinDir(evalCand, evalRoot) {
		return "", "", fmt.Errorf("%w: %q resolves outside book folder", ErrInvalidTrackPath, rawRelPath)
	}

	if linfo.IsDir() {
		return "", "", fmt.Errorf("%w: %q is a directory", ErrInvalidTrackPath, rawRelPath)
	}
	info, err := os.Stat(evalCand)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%w: %q is not a regular file", ErrInvalidTrackPath, rawRelPath)
	}
	if IsInProgress(cand) || !IsAudioFile(cand) {
		return "", "", fmt.Errorf("%w: %q is not a supported audio track", ErrInvalidTrackPath, rawRelPath)
	}

	relClean, err := filepath.Rel(absBookDir, cand)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalidTrackPath, err)
	}
	return cand, filepath.ToSlash(relClean), nil
}

// ListFolderAudioFiles returns naturally sorted audio files directly inside bookDir,
// excluding hidden and in-progress files (such as .upload-*.part).
func ListFolderAudioFiles(bookDir string) (fullPaths []string, relPaths []string, err error) {
	entries, err := os.ReadDir(bookDir)
	if err != nil {
		return nil, nil, err
	}
	type pair struct {
		full string
		rel  string
	}
	var pairs []pair
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(bookDir, e.Name())
		if IsInProgress(full) || !IsAudioFile(full) {
			continue
		}
		pairs = append(pairs, pair{full: full, rel: filepath.ToSlash(e.Name())})
	}
	sort.Slice(pairs, func(i, j int) bool {
		return NaturalLess(pairs[i].rel, pairs[j].rel)
	})
	fullPaths = make([]string, len(pairs))
	relPaths = make([]string, len(pairs))
	for i, pr := range pairs {
		fullPaths[i] = pr.full
		relPaths[i] = pr.rel
	}
	return fullPaths, relPaths, nil
}

// ReconcileIncomingFolderTracks inspects a multi-file incoming folder book on disk,
// probes each track's duration and embedded tags, prunes stale SQLite overrides for
// removed files, and returns the reconciled ordered track list.
func (p *Pipeline) ReconcileIncomingFolderTracks(ctx context.Context, forgeID string) (store.Book, string, []FolderTrack, bool, error) {
	book, err := p.store.GetBook(ctx, forgeID)
	if err != nil {
		return store.Book{}, "", nil, false, err
	}
	if book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing {
		return book, "", nil, false, fmt.Errorf("%w: book is in library (%s)", ErrNotIncomingFolder, book.Disposition)
	}

	target, err := p.InspectBookDiskTarget(book)
	if err != nil {
		return book, "", nil, false, err
	}
	if !target.Exists {
		return book, "", nil, false, fmt.Errorf("book folder not found on disk: %w", os.ErrNotExist)
	}
	if !target.IsFolder {
		return book, "", nil, false, fmt.Errorf("%w: single-file audiobooks cannot edit track chapters", ErrNotIncomingFolder)
	}

	fullPaths, relPaths, err := ListFolderAudioFiles(target.Path)
	if err != nil {
		return book, target.Path, nil, false, fmt.Errorf("listing folder tracks: %w", err)
	}
	if len(fullPaths) == 0 {
		return book, target.Path, nil, false, fmt.Errorf("%w: folder contains no supported audio files", ErrNotIncomingFolder)
	}

	probed := make([]media.AudioInfo, len(fullPaths))
	for i, fp := range fullPaths {
		if info, pErr := media.Probe(ctx, fp); pErr == nil {
			probed[i] = info
		}
	}
	detectedTitles := media.ResolveChapterTitles(fullPaths, nil, probed)

	saved, err := p.store.ListIncomingTrackOverrides(ctx, forgeID)
	if err != nil {
		return book, target.Path, nil, false, err
	}

	onDisk := make(map[string]struct{}, len(relPaths))
	for _, rp := range relPaths {
		onDisk[rp] = struct{}{}
	}
	overrideByRel := make(map[string]store.IncomingTrackOverride, len(saved))
	var stale []string
	for _, ov := range saved {
		if _, exists := onDisk[ov.RelPath]; !exists {
			stale = append(stale, ov.RelPath)
			continue
		}
		overrideByRel[ov.RelPath] = ov
	}
	if len(stale) > 0 {
		_ = p.store.DeleteIncomingTrackOverridesByRelPaths(ctx, forgeID, stale)
	}

	type sortTrack struct {
		track   FolderTrack
		sortKey int
	}
	rows := make([]sortTrack, 0, len(fullPaths))
	hasAnyOverride := false
	for i, rp := range relPaths {
		natIdx := i + 1
		detected := detectedTitles[i]
		fnTitle := CleanTitleFromFilename(rp)
		if fnTitle == "" {
			fnTitle = fmt.Sprintf("Chapter %d", natIdx)
		}
		ft := FolderTrack{
			RelPath:       rp,
			FullPath:      fullPaths[i],
			NaturalIndex:  natIdx,
			TrackNumber:   natIdx,
			ChapterTitle:  detected,
			DetectedTitle: detected,
			FilenameTitle: fnTitle,
			DurationSec:   probed[i].DurationSec,
		}
		sortKey := natIdx
		if ov, ok := overrideByRel[rp]; ok {
			hasAnyOverride = true
			ft.HasOverride = true
			if ov.TrackNumber >= 1 {
				sortKey = ov.TrackNumber
			}
			if t := strings.TrimSpace(ov.ChapterTitle); t != "" {
				ft.ChapterTitle = t
			}
		}
		rows = append(rows, sortTrack{track: ft, sortKey: sortKey})
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].sortKey != rows[j].sortKey {
			return rows[i].sortKey < rows[j].sortKey
		}
		return rows[i].track.NaturalIndex < rows[j].track.NaturalIndex
	})

	tracks := make([]FolderTrack, len(rows))
	for i, r := range rows {
		r.track.TrackNumber = i + 1
		tracks[i] = r.track
	}

	return book, target.Path, tracks, hasAnyOverride, nil
}

// SaveIncomingFolderTracks validates and persists staged track numbers and chapter
// titles for an incoming folder book (or resets them back to detected defaults when reset=true).
func (p *Pipeline) SaveIncomingFolderTracks(ctx context.Context, forgeID string, updates []store.IncomingTrackOverride, reset bool) ([]FolderTrack, error) {
	book, err := p.store.GetBook(ctx, forgeID)
	if err != nil {
		return nil, err
	}
	if book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing {
		return nil, fmt.Errorf("%w: book is in library (%s)", ErrNotIncomingFolder, book.Disposition)
	}

	target, err := p.InspectBookDiskTarget(book)
	if err != nil {
		return nil, err
	}
	if !target.Exists || !target.IsFolder {
		return nil, fmt.Errorf("%w: book is not an incoming folder", ErrNotIncomingFolder)
	}

	if reset {
		if err := p.store.DeleteIncomingTrackOverrides(ctx, forgeID); err != nil {
			return nil, err
		}
		_, _, tracks, _, err := p.ReconcileIncomingFolderTracks(ctx, forgeID)
		return tracks, err
	}

	_, relPaths, err := ListFolderAudioFiles(target.Path)
	if err != nil {
		return nil, fmt.Errorf("listing folder tracks: %w", err)
	}
	if len(relPaths) == 0 {
		return nil, fmt.Errorf("%w: folder contains no supported audio files", ErrNotIncomingFolder)
	}

	if len(updates) == 0 {
		return nil, fmt.Errorf("%w: no track overrides provided", store.ErrInvalidInput)
	}

	naturalPos := make(map[string]int, len(relPaths))
	for i, rp := range relPaths {
		naturalPos[rp] = i + 1
	}

	seenRel := make(map[string]struct{}, len(updates))
	seenNum := make(map[int]string, len(updates))
	type stagedEntry struct {
		rel      string
		num      int
		title    string
		natIndex int
	}
	staged := make([]stagedEntry, 0, len(updates))

	for _, u := range updates {
		_, cleanRel, err := ResolveBookTrackFile(target.Path, u.RelPath)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", store.ErrInvalidInput, err)
		}
		if _, dup := seenRel[cleanRel]; dup {
			return nil, fmt.Errorf("%w: duplicate track entry %q", store.ErrInvalidInput, cleanRel)
		}
		seenRel[cleanRel] = struct{}{}

		if u.TrackNumber < 1 {
			return nil, fmt.Errorf("%w: track number for %q must be >= 1", store.ErrInvalidInput, cleanRel)
		}
		if prevRel, dup := seenNum[u.TrackNumber]; dup {
			return nil, fmt.Errorf("%w: track numbers must be unique (duplicate Track #%d on %q and %q)", store.ErrInvalidInput, u.TrackNumber, prevRel, cleanRel)
		}
		seenNum[u.TrackNumber] = cleanRel

		title := strings.TrimSpace(u.ChapterTitle)
		if title == "" {
			title = CleanTitleFromFilename(cleanRel)
		}
		staged = append(staged, stagedEntry{
			rel:      cleanRel,
			num:      u.TrackNumber,
			title:    title,
			natIndex: naturalPos[cleanRel],
		})
	}

	// Sort submitted tracks by requested track_number and normalize contiguous 1..N.
	sort.Slice(staged, func(i, j int) bool {
		if staged[i].num != staged[j].num {
			return staged[i].num < staged[j].num
		}
		return staged[i].natIndex < staged[j].natIndex
	})

	toSave := make([]store.IncomingTrackOverride, 0, len(relPaths))
	for i, s := range staged {
		toSave = append(toSave, store.IncomingTrackOverride{
			BookID:       forgeID,
			RelPath:      s.rel,
			TrackNumber:  i + 1,
			ChapterTitle: s.title,
		})
	}

	// If any new audio files appeared on disk after the modal loaded, append them cleanly in natural order.
	nextNum := len(toSave) + 1
	for _, rp := range relPaths {
		if _, included := seenRel[rp]; included {
			continue
		}
		toSave = append(toSave, store.IncomingTrackOverride{
			BookID:       forgeID,
			RelPath:      rp,
			TrackNumber:  nextNum,
			ChapterTitle: CleanTitleFromFilename(rp),
		})
		nextNum++
	}

	if err := p.store.ReplaceIncomingTrackOverrides(ctx, forgeID, toSave); err != nil {
		return nil, err
	}

	_, _, reconciled, _, err := p.ReconcileIncomingFolderTracks(ctx, forgeID)
	return reconciled, err
}

// reconcileIncomingTrackOverridesForConvert loads staged overrides for forgeID,
// prunes any rows whose rel_path is missing from candFiles on disk, and returns
// the remaining overrides for media.ConvertToM4B.
func (p *Pipeline) reconcileIncomingTrackOverridesForConvert(ctx context.Context, forgeID, bookDir string, candFiles []string) []media.TrackOverride {
	if forgeID == "" || bookDir == "" || len(candFiles) <= 1 {
		return nil
	}
	saved, err := p.store.ListIncomingTrackOverrides(ctx, forgeID)
	if err != nil || len(saved) == 0 {
		return nil
	}

	onDisk := make(map[string]struct{}, len(candFiles))
	for _, f := range candFiles {
		rel, relErr := filepath.Rel(bookDir, f)
		if relErr != nil {
			rel = filepath.Base(f)
		}
		onDisk[filepath.ToSlash(rel)] = struct{}{}
	}

	var (
		active []media.TrackOverride
		stale  []string
	)
	for _, ov := range saved {
		if _, ok := onDisk[ov.RelPath]; !ok {
			stale = append(stale, ov.RelPath)
			continue
		}
		active = append(active, media.TrackOverride{
			RelPath:      ov.RelPath,
			TrackNumber:  ov.TrackNumber,
			ChapterTitle: ov.ChapterTitle,
		})
	}
	if len(stale) > 0 {
		_ = p.store.DeleteIncomingTrackOverridesByRelPaths(ctx, forgeID, stale)
	}
	return active
}
