package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// HoldingBucket identifies which non-library holding directory is being managed.
type HoldingBucket string

const (
	HoldingBucketArchive    HoldingBucket = "archive"
	HoldingBucketDuplicates HoldingBucket = "duplicates"
)

// NormalizeHoldingBucket maps a raw lens/bucket parameter to a valid HoldingBucket.
func NormalizeHoldingBucket(raw string) HoldingBucket {
	if strings.EqualFold(strings.TrimSpace(raw), string(HoldingBucketDuplicates)) {
		return HoldingBucketDuplicates
	}
	return HoldingBucketArchive
}

type cachedArchiveMatch struct {
	modUnixNano int64
	totalBytes  int64
	forgeID     string
	matchSource string
}

type rawArchiveTarget struct {
	Bucket     HoldingBucket
	EntryID    string
	RelPath    string
	AbsPath    string
	IsFolder   bool
	TotalBytes int64
}

// ArchiveEntry represents one set-aside file, multi-track folder, or raw archive
// (.zip/.tar) sitting in archive_dir or duplicates_dir alongside its matched shelved copy.
type ArchiveEntry struct {
	Bucket        HoldingBucket
	EntryID       string
	RelPath       string
	AbsPath       string
	IsFolder      bool
	IsArchiveFile bool
	Files         []string
	Format        string
	TrackCount    int
	TotalBytes    int64
	ModTime       time.Time
	Reviewed      bool
	MatchedBook   *store.Book
	MatchSource   string
	ShelvedPath   string
	ShelvedExists bool
}

// ArchiveEntryID computes a deterministic opaque identifier for a slash-normalized
// relative path inside archive_dir so HTTP clients never pass raw filesystem paths.
func ArchiveEntryID(relPath string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(strings.TrimSpace(relPath))))
	return hex.EncodeToString(sum[:8])
}

// HoldingEntryID computes a deterministic opaque identifier scoped to bucket so
// identical filenames in archive_dir and duplicates_dir never collide in archive_reviews.
func HoldingEntryID(bucket HoldingBucket, relPath string) string {
	norm := filepath.ToSlash(strings.TrimSpace(relPath))
	if NormalizeHoldingBucket(string(bucket)) == HoldingBucketDuplicates {
		sum := sha256.Sum256([]byte("duplicates:" + norm))
		return hex.EncodeToString(sum[:8])
	}
	return ArchiveEntryID(norm)
}

// HoldingBucketDir returns the configured filesystem root for bucket and whether
// it is configured (even if the directory has not been created on disk yet).
func (p *Pipeline) HoldingBucketDir(bucket HoldingBucket) (string, bool) {
	switch NormalizeHoldingBucket(string(bucket)) {
	case HoldingBucketDuplicates:
		if d := strings.TrimSpace(p.cfg.Paths.DuplicatesDir); d != "" {
			return d, true
		}
		if in := strings.TrimSpace(p.cfg.Paths.IncomingDir); in != "" {
			return filepath.Join(in, "duplicates"), true
		}
		return "", false
	default:
		d := strings.TrimSpace(p.cfg.Paths.ArchiveDir)
		return d, d != ""
	}
}

// CountArchiveEntries returns a fast count of archived audiobooks and raw archives
// currently present in archive_dir (returns 0 if unconfigured or missing).
func (p *Pipeline) CountArchiveEntries() int {
	return p.CountHoldingEntries(HoldingBucketArchive)
}

// CountHoldingEntries returns a fast count of audiobooks and raw archives sitting
// inside the given holding bucket directory (returns 0 if unconfigured or missing).
func (p *Pipeline) CountHoldingEntries(bucket HoldingBucket) int {
	dir, ok := p.HoldingBucketDir(bucket)
	if !ok || dir == "" {
		return 0
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return 0
	}
	res, err := ScanDir(dir, false)
	if err != nil {
		return 0
	}
	return len(res.Candidates) + len(res.Archives)
}

// ListArchiveEntries scans archive_dir and correlates each archived item with its
// corresponding shelved book in SQLite and on disk.
func (p *Pipeline) ListArchiveEntries(ctx context.Context) ([]ArchiveEntry, error) {
	return p.ListHoldingEntries(ctx, HoldingBucketArchive)
}

// ListHoldingEntries scans either archive_dir or duplicates_dir and correlates each
// item with its corresponding shelved book in SQLite and on disk.
func (p *Pipeline) ListHoldingEntries(ctx context.Context, bucket HoldingBucket) ([]ArchiveEntry, error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	rootDir, ok := p.HoldingBucketDir(bucket)
	if !ok || rootDir == "" {
		return nil, nil
	}
	absRootDir, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolving %s dir: %w", bucket, err)
	}
	absRootDir = filepath.Clean(absRootDir)

	info, err := os.Stat(absRootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s dir %q: %w", bucket, absRootDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s dir %q is not a directory", bucket, absRootDir)
	}

	scanRes, err := ScanDir(absRootDir, false)
	if err != nil {
		return nil, fmt.Errorf("scanning %s dir: %w", bucket, err)
	}
	if len(scanRes.Candidates) == 0 && len(scanRes.Archives) == 0 {
		return nil, nil
	}

	// Load books, review flags, and linkage records once for fast O(1) in-memory matching.
	reviewedSet, _ := p.store.ListReviewedArchiveIDs(ctx)
	allBooks, err := p.store.ListBooks(ctx, store.BookFilter{Limit: 0})
	if err != nil {
		return nil, fmt.Errorf("listing books for %s matching: %w", bucket, err)
	}
	booksByID := make(map[string]store.Book, len(allBooks))
	shelvedByASIN := make(map[string]store.Book)
	shelvedByAuthorTitle := make(map[string]store.Book)
	for _, b := range allBooks {
		booksByID[b.ForgeID] = b
		if b.Disposition == store.DispositionShelved {
			if asin := strings.ToUpper(strings.TrimSpace(b.AudibleASIN)); asin != "" {
				shelvedByASIN[asin] = b
			}
			if key := normalizeAuthorTitleKey(b.Author, b.Title); key != "" {
				shelvedByAuthorTitle[key] = b
			}
		}
	}

	linkedByAbs := make(map[string]string)
	linkedByRel := make(map[string]string)
	linkedSource := "convert_op"

	if bucket == HoldingBucketArchive {
		if convOps, opErr := p.store.ListActiveOperationsByType(ctx, store.OperationConvert); opErr == nil {
			for _, op := range convOps {
				var snap ConvertSnapshot
				if err := json.Unmarshal([]byte(op.AfterJSON), &snap); err != nil || strings.TrimSpace(snap.ArchivePath) == "" {
					continue
				}
				cleanArch := filepath.Clean(snap.ArchivePath)
				if _, exists := linkedByAbs[cleanArch]; !exists {
					linkedByAbs[cleanArch] = op.ForgeID
				}
				if rel, relErr := filepath.Rel(absRootDir, cleanArch); relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					relSlash := filepath.ToSlash(rel)
					if _, exists := linkedByRel[relSlash]; !exists {
						linkedByRel[relSlash] = op.ForgeID
					}
				}
			}
		}
	} else {
		linkedSource = "duplicate_conflict"
		if conflicts, cErr := p.store.ListDuplicateConflicts(ctx, false); cErr == nil {
			for _, c := range conflicts {
				for _, rawPath := range []string{c.PathB, c.PathA} {
					if strings.TrimSpace(rawPath) == "" {
						continue
					}
					cleanPath := filepath.Clean(rawPath)
					if _, exists := linkedByAbs[cleanPath]; !exists {
						linkedByAbs[cleanPath] = c.ForgeID
					}
					if rel, relErr := filepath.Rel(absRootDir, cleanPath); relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						relSlash := filepath.ToSlash(rel)
						if _, exists := linkedByRel[relSlash]; !exists {
							linkedByRel[relSlash] = c.ForgeID
						}
					}
				}
			}
		}
	}

	entries := make([]ArchiveEntry, 0, len(scanRes.Candidates)+len(scanRes.Archives))

	for _, cand := range scanRes.Candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		absPath := filepath.Clean(cand.Path)
		rel, err := filepath.Rel(absRootDir, absPath)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		totalBytes, modTime := measureArchiveTarget(absPath, cand.IsFolder)

		format := ""
		if len(cand.Files) > 0 {
			format = strings.TrimPrefix(strings.ToLower(filepath.Ext(cand.Files[0])), ".")
		}

		entryID := HoldingEntryID(bucket, relSlash)
		entry := ArchiveEntry{
			Bucket:     bucket,
			EntryID:    entryID,
			RelPath:    relSlash,
			AbsPath:    absPath,
			IsFolder:   cand.IsFolder,
			Files:      cand.Files,
			Format:     format,
			TrackCount: len(cand.Files),
			TotalBytes: totalBytes,
			ModTime:    modTime,
			Reviewed:   reviewedSet[entryID],
		}

		matched, source := p.matchArchiveEntry(ctx, entry, booksByID, shelvedByASIN, shelvedByAuthorTitle, linkedByAbs, linkedByRel, linkedSource)
		if matched != nil {
			bCopy := *matched
			entry.MatchedBook = &bCopy
			entry.MatchSource = source
			if livePath, ok := p.resolveBookPathFromModel(bCopy); ok {
				entry.ShelvedPath = livePath
				entry.ShelvedExists = bCopy.Disposition == store.DispositionShelved
			}
		}
		entries = append(entries, entry)
	}

	for _, arcPath := range scanRes.Archives {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		absPath := filepath.Clean(arcPath)
		rel, err := filepath.Rel(absRootDir, absPath)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		totalBytes, modTime := measureArchiveTarget(absPath, false)
		format := strings.TrimPrefix(strings.ToLower(filepath.Ext(absPath)), ".")
		if strings.HasSuffix(strings.ToLower(absPath), ".tar.gz") {
			format = "tar.gz"
		}

		entryID := HoldingEntryID(bucket, relSlash)
		entries = append(entries, ArchiveEntry{
			Bucket:        bucket,
			EntryID:       entryID,
			RelPath:       relSlash,
			AbsPath:       absPath,
			IsFolder:      false,
			IsArchiveFile: true,
			Files:         []string{absPath},
			Format:        format,
			TrackCount:    1,
			TotalBytes:    totalBytes,
			ModTime:       modTime,
			Reviewed:      reviewedSet[entryID],
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].ModTime.Equal(entries[j].ModTime) {
			return entries[i].ModTime.After(entries[j].ModTime)
		}
		return NaturalLess(entries[i].RelPath, entries[j].RelPath)
	})

	return entries, nil
}

// GetArchiveEntry resolves one archive_dir item by opaque EntryID.
func (p *Pipeline) GetArchiveEntry(ctx context.Context, entryID string) (ArchiveEntry, error) {
	return p.GetHoldingEntry(ctx, HoldingBucketArchive, entryID)
}

// GetHoldingEntry resolves one item in bucket by opaque EntryID.
func (p *Pipeline) GetHoldingEntry(ctx context.Context, bucket HoldingBucket, entryID string) (ArchiveEntry, error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return ArchiveEntry{}, store.ErrNotFound
	}
	entries, err := p.ListHoldingEntries(ctx, bucket)
	if err != nil {
		return ArchiveEntry{}, err
	}
	for _, e := range entries {
		if e.EntryID == entryID {
			return e, nil
		}
	}
	return ArchiveEntry{}, fmt.Errorf("%s entry %q: %w", bucket, entryID, store.ErrNotFound)
}

// DeleteArchiveEntry permanently removes only the archived file or multi-track
// folder inside archive_dir, pruning empty parent subdirectories up to archive_dir
// without touching library_dir or SQLite book records.
func (p *Pipeline) DeleteArchiveEntry(ctx context.Context, entryID string) (ArchiveEntry, error) {
	return p.DeleteHoldingEntry(ctx, HoldingBucketArchive, entryID)
}

// DeleteHoldingEntry permanently removes one item strictly inside the bucket's
// directory (archive_dir or duplicates_dir), pruning empty parent subdirectories
// without touching library_dir or SQLite book records.
func (p *Pipeline) DeleteHoldingEntry(ctx context.Context, bucket HoldingBucket, entryID string) (ArchiveEntry, error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	rootDir, ok := p.HoldingBucketDir(bucket)
	if !ok || rootDir == "" {
		return ArchiveEntry{}, fmt.Errorf("%w: %s directory is not configured", ErrPathOutsideRoots, bucket)
	}
	absRootDir, err := filepath.Abs(rootDir)
	if err != nil {
		return ArchiveEntry{}, fmt.Errorf("resolving %s dir: %w", bucket, err)
	}
	absRootDir = filepath.Clean(absRootDir)

	entry, err := p.GetHoldingEntry(ctx, bucket, entryID)
	if err != nil {
		return ArchiveEntry{}, err
	}

	if !isStrictlyWithinDir(entry.AbsPath, absRootDir) {
		return ArchiveEntry{}, fmt.Errorf("%w: %q", ErrPathOutsideRoots, entry.AbsPath)
	}
	if err := verifyParentWithinRoot(entry.AbsPath, absRootDir); err != nil {
		return ArchiveEntry{}, err
	}

	if entry.IsFolder {
		if err := os.RemoveAll(entry.AbsPath); err != nil {
			return ArchiveEntry{}, fmt.Errorf("deleting %s folder %q: %w", bucket, entry.AbsPath, err)
		}
	} else {
		if err := os.Remove(entry.AbsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ArchiveEntry{}, fmt.Errorf("deleting %s file %q: %w", bucket, entry.AbsPath, err)
		}
	}
	removeEmptyParents(filepath.Dir(entry.AbsPath), absRootDir)
	_ = p.store.SetArchiveReviewed(ctx, entry.EntryID, entry.RelPath, false)

	if p.logger != nil {
		p.logger.Info("deleted holding entry",
			"bucket", string(bucket),
			"entry_id", entry.EntryID,
			"rel_path", entry.RelPath,
			"size_bytes", entry.TotalBytes,
		)
	}
	return entry, nil
}

// ToggleArchiveEntryReviewed toggles (or explicitly sets) the reviewed flag on one
// archive_dir entry in SQLite so it can be included in batch deletion.
func (p *Pipeline) ToggleArchiveEntryReviewed(ctx context.Context, entryID string, explicit *bool) (ArchiveEntry, error) {
	return p.ToggleHoldingEntryReviewed(ctx, HoldingBucketArchive, entryID, explicit)
}

// ToggleHoldingEntryReviewed toggles (or explicitly sets) the reviewed flag on one
// entry in archive_dir or duplicates_dir using a lightweight scan for sub-5ms response.
func (p *Pipeline) ToggleHoldingEntryReviewed(ctx context.Context, bucket HoldingBucket, entryID string, explicit *bool) (ArchiveEntry, error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return ArchiveEntry{}, store.ErrNotFound
	}
	targets, err := p.scanRawHoldingTargets(bucket)
	if err != nil {
		return ArchiveEntry{}, err
	}
	var found *rawArchiveTarget
	for i := range targets {
		if targets[i].EntryID == entryID {
			found = &targets[i]
			break
		}
	}
	if found == nil {
		return ArchiveEntry{}, fmt.Errorf("%s entry %q: %w", bucket, entryID, store.ErrNotFound)
	}
	cur, err := p.store.IsArchiveReviewed(ctx, entryID)
	if err != nil {
		return ArchiveEntry{}, err
	}
	next := !cur
	if explicit != nil {
		next = *explicit
	}
	if err := p.store.SetArchiveReviewed(ctx, found.EntryID, found.RelPath, next); err != nil {
		return ArchiveEntry{}, err
	}
	return ArchiveEntry{
		Bucket:     bucket,
		EntryID:    found.EntryID,
		RelPath:    found.RelPath,
		AbsPath:    found.AbsPath,
		IsFolder:   found.IsFolder,
		TotalBytes: found.TotalBytes,
		Reviewed:   next,
	}, nil
}

func (p *Pipeline) scanRawHoldingTargets(bucket HoldingBucket) ([]rawArchiveTarget, error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	rootDir, ok := p.HoldingBucketDir(bucket)
	if !ok || rootDir == "" {
		return nil, nil
	}
	absRootDir, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolving %s dir: %w", bucket, err)
	}
	absRootDir = filepath.Clean(absRootDir)

	info, err := os.Stat(absRootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s dir %q: %w", bucket, absRootDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s dir %q is not a directory", bucket, absRootDir)
	}

	scanRes, err := ScanDir(absRootDir, false)
	if err != nil {
		return nil, fmt.Errorf("scanning %s dir: %w", bucket, err)
	}
	out := make([]rawArchiveTarget, 0, len(scanRes.Candidates)+len(scanRes.Archives))
	for _, cand := range scanRes.Candidates {
		absPath := filepath.Clean(cand.Path)
		rel, relErr := filepath.Rel(absRootDir, absPath)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		totalBytes, _ := measureArchiveTarget(absPath, cand.IsFolder)
		out = append(out, rawArchiveTarget{
			Bucket:     bucket,
			EntryID:    HoldingEntryID(bucket, relSlash),
			RelPath:    relSlash,
			AbsPath:    absPath,
			IsFolder:   cand.IsFolder,
			TotalBytes: totalBytes,
		})
	}
	for _, arcPath := range scanRes.Archives {
		absPath := filepath.Clean(arcPath)
		rel, relErr := filepath.Rel(absRootDir, absPath)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		totalBytes, _ := measureArchiveTarget(absPath, false)
		out = append(out, rawArchiveTarget{
			Bucket:     bucket,
			EntryID:    HoldingEntryID(bucket, relSlash),
			RelPath:    relSlash,
			AbsPath:    absPath,
			IsFolder:   false,
			TotalBytes: totalBytes,
		})
	}
	return out, nil
}

// DeleteReviewedArchiveEntries permanently deletes every item in archive_dir
// currently marked reviewed.
func (p *Pipeline) DeleteReviewedArchiveEntries(ctx context.Context) (deletedCount int, freedBytes int64, err error) {
	return p.DeleteReviewedHoldingEntries(ctx, HoldingBucketArchive)
}

// DeleteReviewedHoldingEntries permanently deletes every item in bucket
// (archive_dir or duplicates_dir) currently marked reviewed, pruning empty parent
// subdirectories and leaving the other holding bucket and library_dir untouched.
func (p *Pipeline) DeleteReviewedHoldingEntries(ctx context.Context, bucket HoldingBucket) (deletedCount int, freedBytes int64, err error) {
	bucket = NormalizeHoldingBucket(string(bucket))
	rootDir, ok := p.HoldingBucketDir(bucket)
	if !ok || rootDir == "" {
		return 0, 0, fmt.Errorf("%w: %s directory is not configured", ErrPathOutsideRoots, bucket)
	}
	absRootDir, err := filepath.Abs(rootDir)
	if err != nil {
		return 0, 0, fmt.Errorf("resolving %s dir: %w", bucket, err)
	}
	absRootDir = filepath.Clean(absRootDir)

	entries, err := p.ListHoldingEntries(ctx, bucket)
	if err != nil {
		return 0, 0, err
	}
	presentIDs := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		presentIDs[entry.EntryID] = struct{}{}
		if !entry.Reviewed {
			continue
		}
		if !isStrictlyWithinDir(entry.AbsPath, absRootDir) {
			return deletedCount, freedBytes, fmt.Errorf("%w: %q", ErrPathOutsideRoots, entry.AbsPath)
		}
		if err := verifyParentWithinRoot(entry.AbsPath, absRootDir); err != nil {
			return deletedCount, freedBytes, err
		}
		if entry.IsFolder {
			if err := os.RemoveAll(entry.AbsPath); err != nil {
				return deletedCount, freedBytes, fmt.Errorf("deleting %s folder %q: %w", bucket, entry.AbsPath, err)
			}
		} else {
			if err := os.Remove(entry.AbsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return deletedCount, freedBytes, fmt.Errorf("deleting %s file %q: %w", bucket, entry.AbsPath, err)
			}
		}
		removeEmptyParents(filepath.Dir(entry.AbsPath), absRootDir)
		_ = p.store.SetArchiveReviewed(ctx, entry.EntryID, entry.RelPath, false)
		deletedCount++
		freedBytes += entry.TotalBytes
	}

	// Preserve reviewed flags belonging to the other holding bucket before pruning orphaned rows.
	otherBucket := HoldingBucketDuplicates
	if bucket == HoldingBucketDuplicates {
		otherBucket = HoldingBucketArchive
	}
	if otherTargets, oErr := p.scanRawHoldingTargets(otherBucket); oErr == nil {
		for _, t := range otherTargets {
			presentIDs[t.EntryID] = struct{}{}
		}
	}

	// Prune any orphaned archive_reviews rows for files removed outside ForgeGo.
	if reviewedIDs, rErr := p.store.ListReviewedArchiveIDs(ctx); rErr == nil {
		for id := range reviewedIDs {
			if _, ok := presentIDs[id]; !ok {
				_ = p.store.SetArchiveReviewed(ctx, id, "", false)
			}
		}
	}

	if p.logger != nil && deletedCount > 0 {
		p.logger.Info("deleted reviewed holding entries",
			"bucket", string(bucket),
			"deleted_count", deletedCount,
			"freed_bytes", freedBytes,
		)
	}
	return deletedCount, freedBytes, nil
}

func (p *Pipeline) matchArchiveEntry(
	ctx context.Context,
	entry ArchiveEntry,
	booksByID map[string]store.Book,
	shelvedByASIN map[string]store.Book,
	shelvedByAuthorTitle map[string]store.Book,
	linkedByAbs map[string]string,
	linkedByRel map[string]string,
	linkedSource string,
) (*store.Book, string) {
	// 1. Exact operation / conflict path match (fast, zero disk reads).
	if fid, ok := linkedByAbs[entry.AbsPath]; ok {
		if b, found := booksByID[fid]; found {
			return &b, linkedSource
		}
	}
	if fid, ok := linkedByRel[entry.RelPath]; ok {
		if b, found := booksByID[fid]; found {
			return &b, linkedSource
		}
	}

	if entry.IsArchiveFile || len(entry.Files) == 0 {
		return nil, ""
	}

	// Check cached fallback match result (keyed by EntryID + mtime + size) so we
	// never re-run ffprobe / PartialFileHash / ReadTags on unchanged files.
	modNano := entry.ModTime.UnixNano()
	p.archMu.Lock()
	if p.archMatchCache != nil {
		if cached, ok := p.archMatchCache[entry.EntryID]; ok && cached.modUnixNano == modNano && cached.totalBytes == entry.TotalBytes {
			p.archMu.Unlock()
			if cached.forgeID == "" {
				return nil, ""
			}
			if b, found := booksByID[cached.forgeID]; found {
				return &b, cached.matchSource
			}
			return nil, ""
		}
	}
	p.archMu.Unlock()

	cacheResult := func(b *store.Book, src string) (*store.Book, string) {
		fid := ""
		if b != nil {
			fid = b.ForgeID
		}
		p.archMu.Lock()
		if p.archMatchCache == nil {
			p.archMatchCache = make(map[string]cachedArchiveMatch)
		}
		p.archMatchCache[entry.EntryID] = cachedArchiveMatch{
			modUnixNano: modNano,
			totalBytes:  entry.TotalBytes,
			forgeID:     fid,
			matchSource: src,
		}
		p.archMu.Unlock()
		return b, src
	}

	// 2. Sidecar or embedded FORGE_ID tag.
	if entry.IsFolder {
		if fid, err := identity.ReadSidecar(entry.AbsPath); err == nil && identity.IsValidForgeID(fid) {
			if b, found := booksByID[fid]; found {
				return cacheResult(&b, "forge_id")
			}
		}
	}
	if fid, err := identity.ReadForgeID(ctx, entry.Files[0]); err == nil && identity.IsValidForgeID(fid) {
		if b, found := booksByID[fid]; found {
			return cacheResult(&b, "forge_id")
		}
	}

	// 3. Partial SHA-256 source artifact hash match.
	if hash, _, err := identity.PartialFileHash(entry.Files[0]); err == nil && hash != "" {
		if fid, err := p.store.FindBookIDByArtifactHash(ctx, hash); err == nil {
			if b, found := booksByID[fid]; found {
				return cacheResult(&b, "artifact_hash")
			}
		}
	}

	// 4. Embedded metadata match (ASIN or Author+Title) against shelved library books.
	if meta, err := media.ReadTags(ctx, entry.Files[0]); err == nil {
		if asin := strings.ToUpper(strings.TrimSpace(meta.AudibleASIN)); asin != "" {
			if b, found := shelvedByASIN[asin]; found {
				return cacheResult(&b, "metadata")
			}
		}
		if key := normalizeAuthorTitleKey(meta.EffectiveAuthor(), meta.EffectiveTitle()); key != "" {
			if b, found := shelvedByAuthorTitle[key]; found {
				return cacheResult(&b, "metadata")
			}
		}
	}

	return cacheResult(nil, "")
}

func normalizeAuthorTitleKey(author, title string) string {
	a := strings.ToLower(strings.TrimSpace(author))
	t := strings.ToLower(strings.TrimSpace(title))
	if a == "" || t == "" {
		return ""
	}
	return a + "\x00" + t
}

func measureArchiveTarget(path string, isFolder bool) (int64, time.Time) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, time.Time{}
	}
	if !isFolder {
		return info.Size(), info.ModTime().UTC()
	}
	var sum int64
	latest := info.ModTime().UTC()
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if fi, fiErr := d.Info(); fiErr == nil && fi.Mode().IsRegular() {
			sum += fi.Size()
			if mt := fi.ModTime().UTC(); mt.After(latest) {
				latest = mt
			}
		}
		return nil
	})
	return sum, latest
}
