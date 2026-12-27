package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// LibrarySyncSummary reports outcomes of an on-demand library_dir import/sync.
type LibrarySyncSummary struct {
	Scanned   int      `json:"scanned"`
	Imported  int      `json:"imported"`
	Updated   int      `json:"updated"`
	Unchanged int      `json:"unchanged"`
	Missing   int      `json:"missing"`
	Warnings  []string `json:"warnings,omitempty"`
}

type libraryFolderCandidate struct {
	dir         string
	primaryFile string
	files       []string
}

// SyncLibrary performs an on-demand, idempotent import/sync of paths.library_dir.
//
// It never rewrites audio files: each book folder gets a hidden .forge_id sidecar
// file (resolved from embedded FORGE_ID tag -> .forge_id sidecar -> fingerprint ->
// newly minted UUIDv7). Unchanged files with an existing .forge_id, size, and
// mtime skip probing/tagging entirely so 13,000+ book libraries re-sync rapidly.
// Previously shelved books whose files vanished from disk are marked missing.
func (p *Pipeline) SyncLibrary(ctx context.Context, onProgress func(pct float64)) (LibrarySyncSummary, error) {
	if !p.cfg.CanShelve() {
		return LibrarySyncSummary{}, errors.New("paths.library_dir is not configured")
	}
	absLib, err := filepath.Abs(p.cfg.Paths.LibraryDir)
	if err != nil {
		return LibrarySyncSummary{}, fmt.Errorf("resolving library_dir: %w", err)
	}
	info, err := os.Stat(absLib)
	if err != nil {
		return LibrarySyncSummary{}, fmt.Errorf("accessing library_dir %q: %w", absLib, err)
	}
	if !info.IsDir() {
		return LibrarySyncSummary{}, fmt.Errorf("library_dir %q is not a directory", absLib)
	}

	if onProgress != nil {
		onProgress(2)
	}

	candidates, walkWarnings, err := scanLibraryFolders(absLib)
	if err != nil {
		return LibrarySyncSummary{}, fmt.Errorf("walking library_dir: %w", err)
	}

	summary := LibrarySyncSummary{
		Scanned:  len(candidates),
		Warnings: walkWarnings,
	}

	existingBooks, err := p.store.ListBooks(ctx, store.BookFilter{
		Dispositions: []store.Disposition{store.DispositionShelved, store.DispositionMissing},
	})
	if err != nil {
		return summary, fmt.Errorf("loading existing library books: %w", err)
	}
	byID := make(map[string]store.Book, len(existingBooks))
	for _, b := range existingBooks {
		byID[b.ForgeID] = b
	}

	if onProgress != nil {
		onProgress(5)
	}

	workers := max(1, p.cfg.Concurrency.IOWorkers)
	jobsCh := make(chan libraryFolderCandidate, min(len(candidates), workers*4))

	var (
		mu        sync.Mutex
		seenIDs   = make(map[string]struct{}, len(candidates))
		processed atomic.Int64
		total     = int64(len(candidates))
		lastPct   atomic.Int64
	)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cand := range jobsCh {
				if ctx.Err() != nil {
					return
				}
				res := p.syncOneLibraryFolder(ctx, absLib, cand, byID)
				mu.Lock()
				if res.forgeID != "" {
					seenIDs[res.forgeID] = struct{}{}
				}
				if res.warning != "" {
					summary.Warnings = append(summary.Warnings, res.warning)
				}
				switch res.outcome {
				case "imported":
					summary.Imported++
				case "updated":
					summary.Updated++
				case "unchanged":
					summary.Unchanged++
				}
				mu.Unlock()

				done := processed.Add(1)
				if onProgress != nil && total > 0 {
					pct := 5 + int64(90*float64(done)/float64(total))
					if pct > lastPct.Load() {
						lastPct.Store(pct)
						onProgress(float64(pct))
					}
				}
			}
		}()
	}

enqueueLoop:
	for _, cand := range candidates {
		select {
		case <-ctx.Done():
			break enqueueLoop
		case jobsCh <- cand:
		}
	}
	close(jobsCh)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return summary, err
	}

	// Mark any previously shelved books not found during this walk as missing.
	for _, existing := range existingBooks {
		if existing.Disposition != store.DispositionShelved {
			continue
		}
		if _, ok := seenIDs[existing.ForgeID]; ok {
			continue
		}
		if err := p.store.UpdateBookDisposition(ctx, existing.ForgeID, store.DispositionMissing); err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("marking missing %s: %v", existing.ForgeID, err))
			continue
		}
		summary.Missing++
	}

	if onProgress != nil {
		onProgress(100)
	}
	return summary, nil
}

type libraryFolderResult struct {
	forgeID string
	outcome string // "imported" | "updated" | "unchanged" | "skipped"
	warning string
}

func (p *Pipeline) syncOneLibraryFolder(
	ctx context.Context,
	absLib string,
	cand libraryFolderCandidate,
	existingByID map[string]store.Book,
) libraryFolderResult {
	st, err := os.Stat(cand.primaryFile)
	if err != nil {
		return libraryFolderResult{outcome: "skipped", warning: fmt.Sprintf("stat %s: %v", cand.primaryFile, err)}
	}
	fileSize := st.Size()
	fileMtime := st.ModTime().Unix()

	relPath := p.relativePath(cand.primaryFile)
	if rel, err := filepath.Rel(absLib, cand.primaryFile); err == nil {
		relPath = filepath.ToSlash(rel)
	}

	sidecarID, sidecarErr := identity.ReadSidecar(cand.dir)
	if sidecarErr != nil {
		// Corrupt sidecar -> treat as missing and re-resolve below.
		sidecarID = ""
	}

	// Fast path: .forge_id matches a known shelved book whose size + mtime are unchanged,
	// already has probed audio stream metadata, and has non-blank author/title (so books that
	// previously failed tag parsing automatically re-read on the next sync).
	if sidecarID != "" {
		if prev, ok := existingByID[sidecarID]; ok &&
			prev.FileSize == fileSize &&
			prev.FileMtime == fileMtime &&
			prev.BitrateKbps > 0 &&
			prev.Channels > 0 &&
			(strings.TrimSpace(prev.Author) != "" || strings.TrimSpace(prev.Title) != "") {
			needsUpdate := false
			if prev.RelativePath != relPath || prev.Disposition != store.DispositionShelved {
				prev.RelativePath = relPath
				prev.Disposition = store.DispositionShelved
				needsUpdate = true
			}
			if prev.HasCover == nil || prev.ChapterCount == nil || prev.TrackCount == nil {
				hc, cc, tc := inspectBookHealthFast(ctx, cand.dir, cand.primaryFile, len(cand.files))
				prev.HasCover = hc
				prev.ChapterCount = cc
				prev.TrackCount = tc
				needsUpdate = true
			}
			if needsUpdate {
				if _, err := p.store.UpdateBook(ctx, prev); err != nil {
					return libraryFolderResult{forgeID: sidecarID, outcome: "skipped", warning: fmt.Sprintf("updating moved book %s: %v", sidecarID, err)}
				}
				return libraryFolderResult{forgeID: sidecarID, outcome: "updated"}
			}
			return libraryFolderResult{forgeID: sidecarID, outcome: "unchanged"}
		}
	}

	// Slow path: new book or modified audio file. Read tags & duration (no audio writes!).
	meta, err := media.ReadTags(ctx, cand.primaryFile)
	if err != nil {
		meta = media.Metadata{}
	}

	var (
		totalDur    float64
		primaryInfo media.AudioInfo
	)
	for idx, f := range cand.files {
		info, probeErr := media.Probe(ctx, f)
		if probeErr != nil {
			continue
		}
		if idx == 0 {
			primaryInfo = info
		}
		totalDur += info.DurationSec
	}

	fp, _ := identity.Fingerprint(cand.primaryFile, totalDur)

	// Resolution priority: embedded FORGE_ID tag -> .forge_id sidecar -> fingerprint -> mint UUIDv7.
	var (
		forgeID    string
		tagStamped bool
	)
	if identity.IsValidForgeID(meta.ForgeID) {
		forgeID = meta.ForgeID
		tagStamped = true
	} else if identity.IsValidForgeID(sidecarID) {
		forgeID = sidecarID
	} else if fp != "" {
		if matches, err := p.store.FindBooksByFingerprint(ctx, fp); err == nil && len(matches) > 0 {
			forgeID = matches[0].ForgeID
			tagStamped = matches[0].TagStamped
		}
	}
	if forgeID == "" {
		minted, err := identity.NewForgeID()
		if err != nil {
			return libraryFolderResult{outcome: "skipped", warning: fmt.Sprintf("minting FORGE_ID for %s: %v", relPath, err)}
		}
		forgeID = minted
	}

	// Always ensure .forge_id sidecar is present and matches resolved forgeID.
	if sidecarID != forgeID {
		if err := identity.WriteSidecar(cand.dir, forgeID); err != nil {
			return libraryFolderResult{forgeID: forgeID, outcome: "skipped", warning: fmt.Sprintf("writing .forge_id for %s: %v", relPath, err)}
		}
	}

	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(cand.primaryFile)), ".")
	hasCoverVal := primaryInfo.Artwork != nil || media.HasFolderCover(cand.dir)
	chapterCountVal := primaryInfo.ChapterCount
	trackCountVal := max(1, len(cand.files))
	if primaryInfo.DurationSec <= 0 {
		// If ffprobe failed, fall back to pure-Go MP4 inspection when possible.
		if hc, cc, ok := media.InspectMP4ContainerHealth(cand.primaryFile); ok {
			hasCoverVal = hc
			chapterCountVal = cc
		}
	}

	if prev, err := p.store.GetBook(ctx, forgeID); err == nil {
		prev.Fingerprint = fp
		prev.RelativePath = relPath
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
		if _, err := p.store.UpdateBook(ctx, prev); err != nil {
			return libraryFolderResult{forgeID: forgeID, outcome: "skipped", warning: fmt.Sprintf("updating %s: %v", relPath, err)}
		}
		return libraryFolderResult{forgeID: forgeID, outcome: "updated"}
	}

	book := store.Book{
		ForgeID:      forgeID,
		Fingerprint:  fp,
		RelativePath: relPath,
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
	applyMetadataToBook(&book, meta)
	if _, err := p.store.CreateBook(ctx, book); err != nil {
		return libraryFolderResult{forgeID: forgeID, outcome: "skipped", warning: fmt.Sprintf("importing %s: %v", relPath, err)}
	}
	return libraryFolderResult{forgeID: forgeID, outcome: "imported"}
}

func scanLibraryFolders(absLib string) ([]libraryFolderCandidate, []string, error) {
	folderAudio := make(map[string][]string)
	var warnings []string

	err := filepath.WalkDir(absLib, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			warnings = append(warnings, walkErr.Error())
			return nil
		}
		if path == absLib {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || strings.EqualFold(name, "duplicates") {
				return filepath.SkipDir
			}
			return nil
		}
		if IsInProgress(path) || !IsAudioFile(path) {
			return nil
		}
		dir := filepath.Dir(path)
		folderAudio[dir] = append(folderAudio[dir], path)
		return nil
	})
	if err != nil {
		return nil, warnings, err
	}

	dirs := make([]string, 0, len(folderAudio))
	for dir := range folderAudio {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	candidates := make([]libraryFolderCandidate, 0, len(dirs))
	for _, dir := range dirs {
		files := folderAudio[dir]
		sort.Strings(files)

		// Guard: if a folder unexpectedly contains multiple M4B files, warn and skip
		// so we never silently merge two separate audiobooks under one .forge_id.
		m4bCount := 0
		for _, f := range files {
			if strings.EqualFold(filepath.Ext(f), ".m4b") {
				m4bCount++
			}
		}
		if m4bCount > 1 {
			relDir := dir
			if r, err := filepath.Rel(absLib, dir); err == nil {
				relDir = filepath.ToSlash(r)
			}
			warnings = append(warnings, fmt.Sprintf("skipped folder %q: found %d .m4b files (expected 1 book per folder)", relDir, m4bCount))
			continue
		}

		candidates = append(candidates, libraryFolderCandidate{
			dir:         dir,
			primaryFile: files[0],
			files:       files,
		})
	}

	return candidates, warnings, nil
}
