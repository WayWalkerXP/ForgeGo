package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// IncomingScanSummary reports the result of indexing incoming_dir into SQLite.
type IncomingScanSummary struct {
	Scanned   int      `json:"scanned"`
	Added     int      `json:"added"`
	Updated   int      `json:"updated"`
	Unchanged int      `json:"unchanged"`
	Removed   int      `json:"removed"`
	Archives  []string `json:"archives,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// ScanIncoming walks incoming_dir without modifying or moving any audio files,
// probes newly discovered candidates, and registers them in SQLite as incoming
// books so they can be inspected, enriched, and marked ready before conversion.
func (p *Pipeline) ScanIncoming(ctx context.Context, onProgress func(pct float64)) (IncomingScanSummary, error) {
	scanRes, err := p.Scan()
	if err != nil {
		return IncomingScanSummary{}, err
	}

	summary := IncomingScanSummary{
		Scanned:  len(scanRes.Candidates),
		Archives: scanRes.Archives,
		Warnings: append([]string(nil), scanRes.Errors...),
	}

	if onProgress != nil {
		onProgress(15)
	}

	existingIncoming, err := p.store.ListBooks(ctx, store.BookFilter{
		Dispositions: []store.Disposition{store.DispositionIncoming, store.DispositionPendingReview},
	})
	if err != nil {
		return summary, fmt.Errorf("loading existing incoming books: %w", err)
	}
	byRelPath := make(map[string]store.Book, len(existingIncoming))
	for _, b := range existingIncoming {
		byRelPath[b.RelativePath] = b
	}

	seenIDs := make(map[string]struct{}, len(scanRes.Candidates))

	for i, cand := range scanRes.Candidates {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		if len(cand.Files) == 0 {
			continue
		}

		primaryFile := cand.Files[0]
		statInfo, err := os.Stat(primaryFile)
		if err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("stat %s: %v", filepath.Base(primaryFile), err))
			continue
		}
		fileSize := statInfo.Size()
		fileMtime := statInfo.ModTime().Unix()
		relPath := p.relativePath(cand.Path)

		// Fast path: unchanged file already tracked in Incoming with probed audio stream info.
		if prev, ok := byRelPath[relPath]; ok &&
			prev.FileSize == fileSize &&
			prev.FileMtime == fileMtime &&
			prev.BitrateKbps > 0 &&
			prev.Channels > 0 {
			seenIDs[prev.ForgeID] = struct{}{}
			summary.Unchanged++
			reportStepProgress(onProgress, 15, 90, i+1, len(scanRes.Candidates))
			continue
		}

		var (
			totalDur    float64
			primaryInfo media.AudioInfo
			probeFailed bool
		)
		for idx, f := range cand.Files {
			info, err := media.Probe(ctx, f)
			if err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("probe %s: %v", filepath.Base(f), err))
				probeFailed = true
				break
			}
			if idx == 0 {
				primaryInfo = info
			}
			totalDur += info.DurationSec
		}
		if probeFailed {
			continue
		}

		meta, err := media.ReadTags(ctx, primaryFile)
		if err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("read tags %s: %v", filepath.Base(primaryFile), err))
			meta = media.Metadata{}
		}

		fp, err := identity.Fingerprint(primaryFile, totalDur)
		if err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("fingerprint %s: %v", filepath.Base(primaryFile), err))
			continue
		}

		forgeID, tagStamped, err := p.resolveIncomingForgeID(ctx, cand, fp, byRelPath[relPath])
		if err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("resolve forge_id %s: %v", filepath.Base(cand.Path), err))
			continue
		}

		existingBook, getErr := p.store.GetBook(ctx, forgeID)
		if getErr == nil {
			if existingBook.Disposition == store.DispositionShelved {
				// Already tracked in Library; leave it in Library and report warning.
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("incoming %s shares FORGE_ID with shelved book %s", filepath.Base(cand.Path), forgeID))
				continue
			}
			seenIDs[forgeID] = struct{}{}
			existingBook.Fingerprint = fp
			existingBook.RelativePath = relPath
			existingBook.DurationSec = totalDur
			existingBook.BitrateKbps = primaryInfo.BitrateKbps()
			existingBook.Channels = primaryInfo.Channels
			existingBook.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(primaryFile)), ".")
			existingBook.FileSize = fileSize
			existingBook.FileMtime = fileMtime
			existingBook.TagStamped = tagStamped
			// Only backfill blank fields from tags so manual edits are never clobbered.
			backfillBookMetadata(&existingBook, meta)
			if _, err := p.store.UpdateBook(ctx, existingBook); err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("update %s: %v", filepath.Base(cand.Path), err))
				continue
			}
			summary.Updated++
		} else if errors.Is(getErr, store.ErrNotFound) {
			book := store.Book{
				ForgeID:      forgeID,
				Fingerprint:  fp,
				RelativePath: relPath,
				Disposition:  store.DispositionIncoming,
				DurationSec:  totalDur,
				BitrateKbps:  primaryInfo.BitrateKbps(),
				Channels:     primaryInfo.Channels,
				Format:       strings.TrimPrefix(strings.ToLower(filepath.Ext(primaryFile)), "."),
				TagStamped:   tagStamped,
				FileSize:     fileSize,
				FileMtime:    fileMtime,
			}
			applyMetadataToBook(&book, meta)
			if _, err := p.store.CreateBook(ctx, book); err != nil {
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("create %s: %v", filepath.Base(cand.Path), err))
				continue
			}
			seenIDs[forgeID] = struct{}{}
			summary.Added++
		} else {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("lookup %s: %v", filepath.Base(cand.Path), getErr))
		}

		reportStepProgress(onProgress, 15, 90, i+1, len(scanRes.Candidates))
	}

	// Clean up stale incoming rows whose files were removed from incoming_dir.
	for _, old := range existingIncoming {
		if _, ok := seenIDs[old.ForgeID]; ok {
			continue
		}
		if old.Disposition != store.DispositionIncoming && old.Disposition != store.DispositionPendingReview {
			continue
		}
		fullPath := filepath.Join(p.cfg.Paths.IncomingDir, filepath.FromSlash(old.RelativePath))
		if _, err := os.Stat(fullPath); errors.Is(err, os.ErrNotExist) {
			if err := p.store.DeleteBook(ctx, old.ForgeID); err == nil {
				summary.Removed++
			}
		}
	}

	if onProgress != nil {
		onProgress(100)
	}
	return summary, nil
}

func (p *Pipeline) resolveIncomingForgeID(ctx context.Context, cand Candidate, fingerprint string, prevAtPath store.Book) (string, bool, error) {
	// 1. Embedded FORGE_ID tag.
	for _, f := range cand.Files {
		if id, err := identity.ReadForgeID(ctx, f); err == nil && identity.IsValidForgeID(id) {
			return id, true, nil
		}
	}
	// 2. Sidecar .forge_id in candidate folder.
	if cand.IsFolder {
		if id, err := identity.ReadSidecar(cand.Path); err == nil && identity.IsValidForgeID(id) {
			return id, false, nil
		}
	}
	// 3. Existing incoming book tracked at this exact relative path.
	if prevAtPath.ForgeID != "" {
		return prevAtPath.ForgeID, prevAtPath.TagStamped, nil
	}
	// 4. Fingerprint match against an existing incoming book.
	if matches, err := p.store.FindBooksByFingerprint(ctx, fingerprint); err == nil && len(matches) > 0 {
		return matches[0].ForgeID, matches[0].TagStamped, nil
	}
	// 5. Mint a fresh UUIDv7 (stored in SQLite; written to tags on run/edit).
	id, err := identity.NewForgeID()
	if err != nil {
		return "", false, err
	}
	return id, false, nil
}

func backfillBookMetadata(book *store.Book, meta media.Metadata) {
	if strings.TrimSpace(book.Author) == "" {
		book.Author = meta.EffectiveAuthor()
	}
	if strings.TrimSpace(book.Title) == "" {
		book.Title = meta.EffectiveTitle()
	}
	if strings.TrimSpace(book.Subtitle) == "" {
		book.Subtitle = meta.Subtitle
	}
	if strings.TrimSpace(book.Series) == "" {
		book.Series = meta.Series
	}
	if strings.TrimSpace(book.SeriesIndex) == "" {
		book.SeriesIndex = meta.SeriesIndex
	}
	if strings.TrimSpace(book.Narrator) == "" {
		book.Narrator = meta.Narrator
	}
	if book.Year == nil && meta.Year != nil {
		y := *meta.Year
		book.Year = &y
	}
	if strings.TrimSpace(book.Genre) == "" {
		book.Genre = meta.Genre
	}
	if strings.TrimSpace(book.Publisher) == "" {
		book.Publisher = meta.Publisher
	}
	if strings.TrimSpace(book.Language) == "" {
		book.Language = meta.Language
	}
	if strings.TrimSpace(book.AudibleASIN) == "" {
		book.AudibleASIN = meta.AudibleASIN
	}
	if strings.TrimSpace(book.Comment) == "" {
		book.Comment = meta.Comment
	}
}

func reportStepProgress(onProgress func(float64), startPct, endPct float64, done, total int) {
	if onProgress == nil || total <= 0 {
		return
	}
	pct := startPct + (endPct-startPct)*(float64(done)/float64(total))
	onProgress(min(100.0, max(0.0, pct)))
}
