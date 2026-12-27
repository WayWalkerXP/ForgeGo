package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"strings"

	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

type healthChipVM struct {
	Key     string
	Label   string
	Count   int
	Tooltip string
	Active  bool
}

type libraryHealthVM struct {
	SubView            string // "issues" | "normalize"
	ActiveIssue        string // "any" | "missing_cover" | "non_m4b" | "unchaptered_m4b" | "missing_narrator" | "sparse_metadata" | "path_drift"
	Summary            pipeline.LibraryHealthSummary
	Chips              []healthChipVM
	EntityKind         store.EntityKind
	EntitySearch       string
	EntityDupOnly      bool
	Entities           pipeline.EntityListResult
	LibraryConfigured  bool
	PathDriftCanonHint map[string]string
}

type normalizePreviewVM struct {
	Kind      store.EntityKind
	Target    string
	HasInput  bool
	ErrorMsg  string
	Preview   pipeline.BatchNormalizePreview
}

func normalizeHealthSubView(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "normalize") {
		return "normalize"
	}
	return "issues"
}

func normalizeHealthIssue(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case store.HealthIssueMissingCover:
		return store.HealthIssueMissingCover
	case store.HealthIssueNonM4B:
		return store.HealthIssueNonM4B
	case store.HealthIssueUnchapteredM4B:
		return store.HealthIssueUnchapteredM4B
	case store.HealthIssueMissingNarrator:
		return store.HealthIssueMissingNarrator
	case store.HealthIssueMissingSeries:
		return store.HealthIssueMissingSeries
	case store.HealthIssueSparseMetadata:
		return store.HealthIssueSparseMetadata
	case store.HealthIssuePathDrift:
		return store.HealthIssuePathDrift
	default:
		return store.HealthIssueAny
	}
}

func normalizeEntityKind(raw string) store.EntityKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(store.EntitySeries):
		return store.EntitySeries
	case string(store.EntityNarrator):
		return store.EntityNarrator
	default:
		return store.EntityAuthor
	}
}

func buildHealthChips(summary pipeline.LibraryHealthSummary, activeIssue string) []healthChipVM {
	return []healthChipVM{
		{
			Key:     store.HealthIssueAny,
			Label:   "All Issues",
			Count:   summary.AnyIssue,
			Tooltip: "Shelved books matching at least one health check",
			Active:  activeIssue == store.HealthIssueAny,
		},
		{
			Key:     store.HealthIssueMissingCover,
			Label:   "Missing Cover",
			Count:   summary.MissingCover,
			Tooltip: "Shelved books verified to have no embedded or folder cover art",
			Active:  activeIssue == store.HealthIssueMissingCover,
		},
		{
			Key:     store.HealthIssueNonM4B,
			Label:   "Non-M4B / Multi-file",
			Count:   summary.NonM4B,
			Tooltip: "Shelved books in non-M4B format or split across multiple audio files",
			Active:  activeIssue == store.HealthIssueNonM4B,
		},
		{
			Key:     store.HealthIssueUnchapteredM4B,
			Label:   "Unchaptered M4B",
			Count:   summary.UnchapteredM4B,
			Tooltip: "Shelved M4B books verified to have 0 chapters",
			Active:  activeIssue == store.HealthIssueUnchapteredM4B,
		},
		{
			Key:     store.HealthIssueMissingNarrator,
			Label:   "Missing Narrator",
			Count:   summary.MissingNarrator,
			Tooltip: "Shelved books with a blank narrator tag",
			Active:  activeIssue == store.HealthIssueMissingNarrator,
		},
		{
			Key:     store.HealthIssueMissingSeries,
			Label:   "Missing Series",
			Count:   summary.MissingSeries,
			Tooltip: "Shelved books with no series tag (standalone or untagged) or missing series #",
			Active:  activeIssue == store.HealthIssueMissingSeries,
		},
		{
			Key:     store.HealthIssueSparseMetadata,
			Label:   "Sparse Metadata",
			Count:   summary.SparseMetadata,
			Tooltip: "Shelved books missing ASIN, release year, author, title, or series # (when series is set)",
			Active:  activeIssue == store.HealthIssueSparseMetadata,
		},
		{
			Key:     store.HealthIssuePathDrift,
			Label:   "Path Drift",
			Count:   summary.PathDrift,
			Tooltip: "Stored DB path differs from canonical naming.go shelf/filename path",
			Active:  activeIssue == store.HealthIssuePathDrift,
		},
	}
}

func (s *Server) queryHealthRows(
	ctx context.Context,
	summary pipeline.LibraryHealthSummary,
	issue, search, searchField, sortBy, sortDir string,
	requestedPage int,
) ([]bookRowVM, pagerVM) {
	filter := store.BookFilter{
		Disposition: store.DispositionShelved,
		Search:      search,
		SearchField: searchField,
		SortBy:      sortBy,
		SortDir:     sortDir,
	}

	switch issue {
	case store.HealthIssuePathDrift:
		filter.ForgeIDs = summary.DriftedIDs
	case store.HealthIssueAny:
		filter.ForgeIDs = summary.AnyIssueIDs
	default:
		filter.HealthIssue = issue
	}

	matchedCount, _ := s.store.CountBooks(ctx, filter)
	filtered := strings.TrimSpace(search) != "" || issue != store.HealthIssueAny || matchedCount != summary.TotalShelved
	pager, offset := buildPagerVM(requestedPage, defaultTablePageSize, matchedCount, summary.TotalShelved, filtered, "book", "books", "")

	filter.Limit = defaultTablePageSize
	filter.Offset = offset
	books, err := s.store.ListBooks(ctx, filter)
	if err != nil {
		return nil, pager
	}

	pendingMap, _ := s.store.PendingProposalBookIDs(ctx)
	rows := make([]bookRowVM, 0, len(books))
	for _, b := range books {
		_, hasPending := pendingMap[b.ForgeID]
		row := buildBookRowVM(b, string(b.Disposition), hasPending, true)
		stored, canon, drifted := s.pipeline.BookHasPathDrift(b)
		if drifted && canon != "" {
			row.DriftHint = fmt.Sprintf("Stored: %s -> Canonical: %s", stored, canon)
		}
		row.HealthBadges = buildHealthRowBadges(b, stored, canon, drifted)
		rows = append(rows, row)
	}
	return rows, pager
}

func buildHealthRowBadges(b store.Book, storedRel, canonRel string, drifted bool) []healthBadgeVM {
	badges := make([]healthBadgeVM, 0, 4)
	if strings.TrimSpace(b.Author) == "" {
		badges = append(badges, healthBadgeVM{Label: "no author", Class: "badge-failed", Tooltip: "Author tag is blank"})
	}
	if strings.TrimSpace(b.Title) == "" {
		badges = append(badges, healthBadgeVM{Label: "no title", Class: "badge-failed", Tooltip: "Title tag is blank"})
	}
	if b.HasCover != nil && !*b.HasCover {
		badges = append(badges, healthBadgeVM{Label: "no cover", Class: "badge-warn", Tooltip: "No embedded or folder cover art"})
	}
	fmtLower := strings.ToLower(strings.TrimSpace(b.Format))
	if fmtLower != "m4b" {
		badges = append(badges, healthBadgeVM{Label: "non-m4b", Class: "badge-warn", Tooltip: "Audio format is not M4B"})
	} else if b.TrackCount != nil && *b.TrackCount > 1 {
		badges = append(badges, healthBadgeVM{Label: "multi-file", Class: "badge-warn", Tooltip: fmt.Sprintf("Folder contains %d audio files", *b.TrackCount)})
	}
	if fmtLower == "m4b" && b.ChapterCount != nil && *b.ChapterCount == 0 {
		badges = append(badges, healthBadgeVM{Label: "0 ch", Class: "badge-pending", Tooltip: "M4B container has 0 chapters"})
	}
	if strings.TrimSpace(b.Narrator) == "" {
		badges = append(badges, healthBadgeVM{Label: "no narrator", Class: "badge-pending", Tooltip: "Narrator tag is blank"})
	}
	if strings.TrimSpace(b.Series) == "" {
		badges = append(badges, healthBadgeVM{Label: "no series", Class: "badge-subtle", Tooltip: "No series tag (standalone or untagged series)"})
	} else if strings.TrimSpace(b.SeriesIndex) == "" {
		badges = append(badges, healthBadgeVM{Label: "no series #", Class: "badge-pending", Tooltip: "Series is set without a series number"})
	}
	if strings.TrimSpace(b.AudibleASIN) == "" {
		badges = append(badges, healthBadgeVM{Label: "no asin", Class: "badge-pending", Tooltip: "Audible ASIN is blank"})
	}
	if b.Year == nil || *b.Year <= 0 {
		badges = append(badges, healthBadgeVM{Label: "no year", Class: "badge-subtle", Tooltip: "Release year is blank"})
	}
	if drifted {
		tip := fmt.Sprintf("Stored: %s", storedRel)
		if canonRel != "" {
			tip = fmt.Sprintf("Stored: %s -> Canonical: %s", storedRel, canonRel)
		}
		badges = append(badges, healthBadgeVM{Label: "drift", Class: "badge-pending", Tooltip: tip})
	}
	return badges
}

func (s *Server) buildLibraryHealthPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	subView := normalizeHealthSubView(r.URL.Query().Get("view"))
	issue := normalizeHealthIssue(r.URL.Query().Get("issue"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)

	counts := s.loadNavCounts(ctx)
	summary, _ := s.pipeline.InspectLibraryHealth(ctx)

	healthVM := &libraryHealthVM{
		SubView:           subView,
		ActiveIssue:       issue,
		Summary:           summary,
		Chips:             buildHealthChips(summary, issue),
		EntityKind:        normalizeEntityKind(r.URL.Query().Get("kind")),
		EntitySearch:      strings.TrimSpace(r.URL.Query().Get("eq")),
		EntityDupOnly:     r.URL.Query().Get("dups") == "true",
		LibraryConfigured: s.cfg.CanShelve(),
	}

	var (
		rows  []bookRowVM
		pager pagerVM
	)
	if subView == "normalize" {
		entRes, _ := s.pipeline.ListLibraryEntities(ctx, healthVM.EntityKind, healthVM.EntitySearch, healthVM.EntityDupOnly)
		healthVM.Entities = entRes
		pager, _ = buildPagerVM(1, defaultTablePageSize, len(entRes.Items), entRes.TotalDistinct, healthVM.EntitySearch != "" || healthVM.EntityDupOnly, "entity", "entities", "")
	} else {
		rows, pager = s.queryHealthRows(ctx, summary, issue, q, field, sortBy, sortDir, page)
	}

	return pageVM{
		Title:         "Library",
		ActiveTab:     "library",
		Counts:        counts,
		Search:        q,
		SearchField:   field,
		SortBy:        sortBy,
		SortDir:       sortDir,
		LibraryLens:   "health",
		LibraryLenses: buildLibraryLenses("health"),
		Pager:         pager,
		Books:         rows,
		ShownCount:    len(rows),
		TotalTabCount: counts.LibraryBooks,
		CountSummary:  pager.SummaryText,
		Health:        healthVM,
	}
}

// --- REST JSON API handlers for Stage 3A & 3B ---

func (s *Server) handleLibraryHealthAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	summary, err := s.pipeline.InspectLibraryHealth(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to inspect library health: "+err.Error())
		return
	}

	issueRaw := strings.TrimSpace(r.URL.Query().Get("issue"))
	resp := map[string]any{
		"summary": summary,
	}
	if issueRaw != "" {
		issue := normalizeHealthIssue(issueRaw)
		filter := store.BookFilter{
			Disposition: store.DispositionShelved,
			Search:      r.URL.Query().Get("q"),
			SearchField: r.URL.Query().Get("field"),
			SortBy:      r.URL.Query().Get("sort"),
			SortDir:     r.URL.Query().Get("dir"),
			Limit:       parseIntQuery(r, "limit", 250),
			Offset:      parseIntQuery(r, "offset", 0),
		}
		switch issue {
		case store.HealthIssuePathDrift:
			filter.ForgeIDs = summary.DriftedIDs
		case store.HealthIssueAny:
			filter.ForgeIDs = summary.AnyIssueIDs
		default:
			filter.HealthIssue = issue
		}
		books, listErr := s.store.ListBooks(ctx, filter)
		if listErr != nil {
			writeAPIError(w, http.StatusBadRequest, listErr.Error())
			return
		}
		if books == nil {
			books = []store.Book{}
		}
		resp["issue"] = issue
		resp["books"] = books
		resp["count"] = len(books)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListLibraryEntitiesAPI(w http.ResponseWriter, r *http.Request) {
	kind := normalizeEntityKind(r.URL.Query().Get("kind"))
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	dupOnly := r.URL.Query().Get("duplicates") == "true" || r.URL.Query().Get("dups") == "true"

	res, err := s.pipeline.ListLibraryEntities(r.Context(), kind, search, dupOnly)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePreviewBatchNormalizeAPI(w http.ResponseWriter, r *http.Request) {
	var req pipeline.BatchNormalizeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	preview, err := s.pipeline.PreviewBatchNormalize(r.Context(), req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleEnqueueBatchNormalizeAPI(w http.ResponseWriter, r *http.Request) {
	var req pipeline.BatchNormalizeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	job, preview, err := s.enqueueBatchNormalize(r.Context(), req)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job":            job,
		"affected_count": preview.AffectedCount,
		"will_move":      preview.WillMoveCount,
	})
}

func (s *Server) enqueueBatchNormalize(ctx context.Context, req pipeline.BatchNormalizeRequest) (store.Job, pipeline.BatchNormalizePreview, error) {
	if !s.cfg.CanShelve() {
		return store.Job{}, pipeline.BatchNormalizePreview{}, errors.New("paths.library_dir is not configured")
	}
	preview, err := s.pipeline.PreviewBatchNormalize(ctx, req)
	if err != nil {
		return store.Job{}, pipeline.BatchNormalizePreview{}, err
	}
	if preview.AffectedCount == 0 {
		return store.Job{}, preview, errors.New("no shelved books require updates for the selected sources and target")
	}

	normalizedReq := pipeline.BatchNormalizeRequest{
		Kind:    preview.Kind,
		Sources: preview.Sources,
		Target:  preview.Target,
	}

	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeLibraryBatchNormalize,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(1)
			summary, runErr := s.pipeline.BatchNormalizeEntities(runCtx, normalizedReq, func(bp pipeline.BookProgress) {
				jobs.ReportItemProgress(runCtx, jobs.ItemProgress{
					BookIndex: bp.BookIndex,
					BookTotal: bp.BookTotal,
					ForgeID:   bp.ForgeID,
					BookTitle: bp.Title,
					Percent:   bp.BookPercent,
				})
				report(bp.JobPercent)
			})
			// Always notify UI/SSE subscribers of any completed mutations even if individual books failed.
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
			s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded})
			if runErr != nil {
				return runErr
			}
			report(100)
			if summary.Failed > 0 {
				return fmt.Errorf("normalized %d/%d books (%d failed; first: %s)", summary.Updated, summary.Total, summary.Failed, summary.Failures[0])
			}
			return nil
		},
	})
	return job, preview, err
}

// --- HTMX UI handlers for Stage 3A & 3B ---

func (s *Server) handleLibraryHealthTableUI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	issue := normalizeHealthIssue(r.URL.Query().Get("issue"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)

	summary, _ := s.pipeline.InspectLibraryHealth(ctx)
	rows, pager := s.queryHealthRows(ctx, summary, issue, q, field, sortBy, sortDir, page)
	chips := buildHealthChips(summary, issue)

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "books_rows", rows); err != nil {
		s.logger.Error("template render failed", "template", "books_rows", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeTablePagerOOB(&out, pager)
	out.WriteString(`<div id="health-filter-chips" class="health-chips-bar" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "health_filter_chips_inner", chips)
	out.WriteString(`</div>`)
	out.WriteString(`<div id="health-unprobed-banner" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "health_unprobed_banner_inner", summary.UnprobedHealth)
	out.WriteString(`</div>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleLibraryEntitiesListUI(w http.ResponseWriter, r *http.Request) {
	kind := normalizeEntityKind(r.URL.Query().Get("kind"))
	search := strings.TrimSpace(r.URL.Query().Get("eq"))
	dupOnly := r.URL.Query().Get("dups") == "true"

	entRes, _ := s.pipeline.ListLibraryEntities(r.Context(), kind, search, dupOnly)
	s.renderTemplate(w, "normalize_entity_rows", entRes)
}

func (s *Server) handleNormalizePreviewUI(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderTemplate(w, "normalize_preview", normalizePreviewVM{ErrorMsg: "Invalid form payload"})
		return
	}
	kind := normalizeEntityKind(r.FormValue("kind"))
	sources := r.Form["sources"]
	target := strings.TrimSpace(r.FormValue("target"))

	if len(sources) == 0 || target == "" {
		s.renderTemplate(w, "normalize_preview", normalizePreviewVM{
			Kind:     kind,
			Target:   target,
			HasInput: false,
		})
		return
	}

	preview, err := s.pipeline.PreviewBatchNormalize(r.Context(), pipeline.BatchNormalizeRequest{
		Kind:    kind,
		Sources: sources,
		Target:  target,
	})
	if err != nil {
		s.renderTemplate(w, "normalize_preview", normalizePreviewVM{
			Kind:     kind,
			Target:   target,
			HasInput: true,
			ErrorMsg: err.Error(),
		})
		return
	}

	s.renderTemplate(w, "normalize_preview", normalizePreviewVM{
		Kind:     kind,
		Target:   target,
		HasInput: true,
		Preview:  preview,
	})
}

func (s *Server) handleEnqueueNormalizeUI(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderNotice(w, true, "Invalid batch normalize submission")
		return
	}
	req := pipeline.BatchNormalizeRequest{
		Kind:    normalizeEntityKind(r.FormValue("kind")),
		Sources: r.Form["sources"],
		Target:  strings.TrimSpace(r.FormValue("target")),
	}
	job, preview, err := s.enqueueBatchNormalize(r.Context(), req)
	if err != nil {
		s.renderNotice(w, true, "Batch normalize failed: "+err.Error())
		return
	}

	msg := fmt.Sprintf("Queued batch normalize job #%d (%s -> %q, %d books)", job.ID, preview.Kind, preview.Target, preview.AffectedCount)
	var out bytes.Buffer
	fmt.Fprintf(&out, `<div class="notice notice-ok">%s</div>`, template.HTMLEscapeString(msg))
	writeNavPillsOOB(&out, s.loadNavCounts(r.Context()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}
