package pipeline

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

// LibraryHealthSummary holds live read-only counts across shelved library books
// plus the exact ForgeID slices for DB-computed path drift and any-issue views.
type LibraryHealthSummary struct {
	TotalShelved    int      `json:"total_shelved"`
	UnprobedHealth  int      `json:"unprobed_health"`
	AnyIssue        int      `json:"any_issue"`
	MissingCover    int      `json:"missing_cover"`
	NonM4B          int      `json:"non_m4b"`
	UnchapteredM4B  int      `json:"unchaptered_m4b"`
	MissingNarrator int      `json:"missing_narrator"`
	MissingSeries   int      `json:"missing_series"`
	SparseMetadata  int      `json:"sparse_metadata"`
	PathDrift       int      `json:"path_drift"`
	DriftedIDs      []string `json:"-"`
	AnyIssueIDs     []string `json:"-"`
}

// inspectBookHealthFast inspects cover art presence, chapter count, and track count
// using pure-Go MP4 moov parsing when available (zero ffprobe subprocesses) and
// falling back to ffprobe for non-MP4 formats.
func inspectBookHealthFast(ctx context.Context, bookDir, primaryFile string, fileCount int) (hasCover *bool, chapterCount *int, trackCount *int) {
	tc := max(1, fileCount)
	trackCount = &tc

	if hc, cc, ok := media.InspectMP4ContainerHealth(primaryFile); ok {
		return &hc, &cc, trackCount
	}
	if info, err := media.Probe(ctx, primaryFile); err == nil {
		hc := info.Artwork != nil || media.HasFolderCover(bookDir)
		cc := info.ChapterCount
		return &hc, &cc, trackCount
	}
	hc := media.HasFolderCover(bookDir)
	return &hc, nil, trackCount
}

// StoredBookRelativePath normalizes a book's stored RelativePath to a clean
// forward-slash path relative to libraryDir using pure string math (no disk I/O).
func StoredBookRelativePath(storedPath, libraryDir string) string {
	trimmed := strings.TrimSpace(storedPath)
	if trimmed == "" {
		return ""
	}
	if filepath.IsAbs(trimmed) && strings.TrimSpace(libraryDir) != "" {
		if rel, err := filepath.Rel(filepath.Clean(libraryDir), filepath.Clean(trimmed)); err == nil &&
			rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return strings.TrimPrefix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.ReplaceAll(trimmed, `\`, "/")))), "./")
}

// CanonicalBookRelativePath computes the canonical relative shelf path for a book
// purely in memory using naming.go templates (zero filesystem calls).
func CanonicalBookRelativePath(b store.Book, shelfTmpl, filenameTmpl string) (string, bool) {
	meta := overlayBookMetadata(media.Metadata{}, b)
	if !HasValidCoreMetadata(meta.EffectiveAuthor(), meta.EffectiveTitle()) {
		return "", false
	}

	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(b.RelativePath)))
	if ext == "" {
		if f := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(b.Format)), "."); f != "" {
			ext = "." + f
		} else {
			ext = ".m4b"
		}
	}

	const virtualRoot = "forge-virtual-root"
	rendered, err := RenderShelfPathWithSuffix(virtualRoot, shelfTmpl, filenameTmpl, meta, b.ShelfSuffix, ext)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(virtualRoot, rendered)
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// BookHasPathDrift compares a book's stored SQLite path against its canonical
// naming.go path without touching the filesystem.
func (p *Pipeline) BookHasPathDrift(b store.Book) (storedRel string, canonicalRel string, drifted bool) {
	storedRel = StoredBookRelativePath(b.RelativePath, p.cfg.Paths.LibraryDir)
	canonicalRel, ok := CanonicalBookRelativePath(b, p.cfg.Naming.ShelfTemplate, p.cfg.Naming.FilenameTemplate)
	if !ok {
		return storedRel, "", true
	}
	return storedRel, canonicalRel, storedRel != canonicalRel
}

// InspectLibraryHealth computes all Stage 3A Health lens counts and Path Drift
// IDs strictly from SQLite + naming.go rules (zero library filesystem scans).
func (p *Pipeline) InspectLibraryHealth(ctx context.Context) (LibraryHealthSummary, error) {
	sqlCounts, err := p.store.CountShelvedHealthIssues(ctx)
	if err != nil {
		return LibraryHealthSummary{}, err
	}
	projs, err := p.store.ListShelvedHealthProjections(ctx)
	if err != nil {
		return LibraryHealthSummary{}, err
	}

	summary := LibraryHealthSummary{
		TotalShelved:    sqlCounts.TotalShelved,
		UnprobedHealth:  sqlCounts.UnprobedHealth,
		MissingCover:    sqlCounts.MissingCover,
		NonM4B:          sqlCounts.NonM4B,
		UnchapteredM4B:  sqlCounts.UnchapteredM4B,
		MissingNarrator: sqlCounts.MissingNarrator,
		MissingSeries:   sqlCounts.MissingSeries,
		SparseMetadata:  sqlCounts.SparseMetadata,
		DriftedIDs:      make([]string, 0),
		AnyIssueIDs:     make([]string, 0),
	}

	for _, pr := range projs {
		_, _, drifted := p.BookHasPathDrift(pr.Book)
		if drifted {
			summary.PathDrift++
			summary.DriftedIDs = append(summary.DriftedIDs, pr.Book.ForgeID)
		}
		if pr.HasSQLIssue || drifted {
			summary.AnyIssue++
			summary.AnyIssueIDs = append(summary.AnyIssueIDs, pr.Book.ForgeID)
		}
	}
	return summary, nil
}
