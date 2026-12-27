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
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

type holdingRowsVM struct {
	Bucket string
	Rows   []archiveRowVM
}

type archiveRowVM struct {
	Bucket         string
	EntryID        string
	RelPath        string
	Reviewed       bool
	ArchiveSummary string
	ArchiveSize    string
	ArchiveBytes   int64
	ModDisplay     string
	ModUnix        int64

	HasMatchedBook bool
	ForgeID        string
	ShortID        string
	BookTitle      string
	BookAuthor     string
	BookSeries     string
	AudibleASIN    string

	ShelvedExists  bool
	ShelvedLabel   string
	ShelvedClass   string
	ShelvedTooltip string

	HasM4BCheck bool
	M4BValid    bool
	M4BLabel    string
	M4BClass    string
	M4BTooltip  string

	ShelvedSummary string
	CanPlay        bool
	CanPlayHolding bool
	DeleteConfirm  string
}

type archiveComparePaneVM struct {
	Heading         string
	BadgeLabel      string
	BadgeClass      string
	HasM4BCheck     bool
	M4BValid        bool
	M4BLabel        string
	M4BClass        string
	M4BTooltip      string
	CoverURL        string
	Title           string
	Author          string
	FormatCodec     string
	AudioDisplay    string
	DurationDisplay string
	SizeDisplay     string
	TrackSummary    string
	ChapterSummary  string
	ShortID         string
	ForgeID         string
}

type archiveCompareRowVM struct {
	Label   string
	Left    string
	Right   string
	Changed bool
}

type archiveReviewedActionVM struct {
	Bucket      string
	Count       int
	SizeDisplay string
	ConfirmMsg  string
}

type archiveCompareModalVM struct {
	Bucket         string
	EntryID        string
	RelPath        string
	Reviewed       bool
	CanPlay        bool
	CanPlayHolding bool
	ForgeID        string
	ModalTitle     string
	SourceLabel    string
	RightColHeader string
	DeleteBtnLabel string
	Shelved        archiveComparePaneVM
	Archived       archiveComparePaneVM
	Rows           []archiveCompareRowVM
	DeleteConfirm  string
	WarnUnverified bool
}

type archiveAPIItem struct {
	Bucket        string               `json:"bucket"`
	EntryID       string               `json:"entry_id"`
	RelPath       string               `json:"rel_path"`
	Reviewed      bool                 `json:"reviewed"`
	IsFolder      bool                 `json:"is_folder"`
	IsArchiveFile bool                 `json:"is_archive_file"`
	Format        string               `json:"format"`
	TrackCount    int                  `json:"track_count"`
	TotalBytes    int64                `json:"total_bytes"`
	ModTime       time.Time            `json:"mod_time"`
	MatchSource   string               `json:"match_source,omitempty"`
	ForgeID       string               `json:"forge_id,omitempty"`
	BookTitle     string               `json:"book_title,omitempty"`
	BookAuthor    string               `json:"book_author,omitempty"`
	ShelvedExists bool                 `json:"shelved_exists"`
	ShelvedPath   string               `json:"shelved_path,omitempty"`
	M4BCheck      *media.M4BValidation `json:"m4b_check,omitempty"`
}

func holdingBucketFromRequest(r *http.Request) pipeline.HoldingBucket {
	if v := strings.TrimSpace(r.URL.Query().Get("lens")); v != "" {
		return pipeline.NormalizeHoldingBucket(v)
	}
	if v := strings.TrimSpace(r.URL.Query().Get("bucket")); v != "" {
		return pipeline.NormalizeHoldingBucket(v)
	}
	return pipeline.HoldingBucketArchive
}

func holdingBucketCopy(bucket pipeline.HoldingBucket) (dirLabel, itemNoun, itemPlural string) {
	if bucket == pipeline.HoldingBucketDuplicates {
		return "duplicates_dir", "duplicate item", "duplicate items"
	}
	return "archive_dir", "archived item", "archived items"
}

func (s *Server) validateM4BCached(path string) media.M4BValidation {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return media.M4BValidation{Valid: false, Reason: fmt.Sprintf("cannot access file: %v", err)}
	}
	size := info.Size()
	mtime := info.ModTime().UnixNano()

	s.m4bMu.Lock()
	if s.m4bCache != nil {
		if cached, ok := s.m4bCache[clean]; ok && cached.size == size && cached.mtimeNano == mtime {
			s.m4bMu.Unlock()
			return cached.result
		}
	}
	s.m4bMu.Unlock()

	res := media.ValidateM4B(clean)

	s.m4bMu.Lock()
	if s.m4bCache == nil {
		s.m4bCache = make(map[string]cachedM4BCheck)
	}
	s.m4bCache[clean] = cachedM4BCheck{
		size:      size,
		mtimeNano: mtime,
		result:    res,
	}
	s.m4bMu.Unlock()
	return res
}

func (s *Server) buildHoldingPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	bucket := holdingBucketFromRequest(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)

	rows, totalAll, pager, reviewedVM := s.queryArchiveRows(ctx, bucket, q, statusFilter, sortBy, sortDir, page)
	counts := s.loadNavCounts(ctx)
	if bucket == pipeline.HoldingBucketArchive {
		counts.ArchivedItems = totalAll
	} else {
		counts.DuplicateItems = totalAll
	}
	counts.HoldingItems = counts.ArchivedItems + counts.DuplicateItems

	dirPath, configured := s.pipeline.HoldingBucketDir(bucket)

	return pageVM{
		Title:                "Holding",
		ActiveTab:            "archive",
		Counts:               counts,
		Search:               q,
		StatusFilter:         statusFilter,
		SortBy:               sortBy,
		SortDir:              sortDir,
		HoldingLens:          string(bucket),
		HoldingRows:          holdingRowsVM{Bucket: string(bucket), Rows: rows},
		Pager:                pager,
		ArchiveRows:          rows,
		ArchiveReviewed:      reviewedVM,
		ShownCount:           len(rows),
		TotalTabCount:        totalAll,
		CountSummary:         pager.SummaryText,
		ArchiveDirConfigured: configured,
		ArchiveDirPath:       dirPath,
	}
}

func (s *Server) handleArchivePage(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout", s.buildHoldingPageVM(r))
}

func (s *Server) handleHoldingLensUI(w http.ResponseWriter, r *http.Request) {
	vm := s.buildHoldingPageVM(r)
	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "holding_lens_content", vm); err != nil {
		s.logger.Error("template render failed", "template", "holding_lens_content", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	writeNavPillsOOB(&out, vm.Counts)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleArchiveTableUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)

	rows, _, pager, reviewedVM := s.queryArchiveRows(r.Context(), bucket, q, statusFilter, sortBy, sortDir, page)
	counts := s.loadNavCounts(r.Context())

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "archive_rows", holdingRowsVM{Bucket: string(bucket), Rows: rows}); err != nil {
		s.logger.Error("template render failed", "template", "archive_rows", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeArchiveReviewedButtonOOB(&out, reviewedVM)
	s.writeTablePagerOOB(&out, pager)
	writeHoldingLensPillsOOB(&out, counts)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleArchiveCompareModalUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	entry, err := s.pipeline.GetHoldingEntry(r.Context(), bucket, entryID)
	if err != nil {
		s.renderNotice(w, true, "Holding item not found: "+err.Error())
		return
	}

	vm := s.buildArchiveCompareModalVM(r.Context(), entry)
	s.renderTemplate(w, "archive_compare_modal", vm)
}

func (s *Server) handleHoldingPlayerUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	entry, err := s.pipeline.GetHoldingEntry(r.Context(), bucket, entryID)
	if err != nil || entry.IsArchiveFile || len(entry.Files) == 0 {
		http.NotFound(w, r)
		return
	}

	title := filepath.Base(entry.RelPath)
	author := ""
	if meta, metaErr := media.ReadTags(r.Context(), entry.Files[0]); metaErr == nil {
		if t := meta.EffectiveTitle(); t != "" {
			title = t
		}
		author = strings.TrimSpace(meta.EffectiveAuthor())
	} else if entry.MatchedBook != nil {
		title = bookDisplayName(*entry.MatchedBook)
		author = strings.TrimSpace(entry.MatchedBook.Author)
	}

	labelPrefix := "Archive"
	if bucket == pipeline.HoldingBucketDuplicates {
		labelPrefix = "Duplicate"
	}

	audioSrc := fmt.Sprintf("/api/archive/%s/audio?lens=%s", url.PathEscape(entry.EntryID), url.QueryEscape(string(bucket)))
	s.renderTemplate(w, "player", playerVM{
		ID:       entry.EntryID,
		Title:    fmt.Sprintf("[%s] %s", labelPrefix, title),
		Author:   author,
		Filename: filepath.Base(entry.Files[0]),
		AudioSrc: audioSrc,
	})
}

func (s *Server) handleHoldingAudioStream(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	entry, err := s.pipeline.GetHoldingEntry(r.Context(), bucket, entryID)
	if err != nil || entry.IsArchiveFile || len(entry.Files) == 0 {
		http.NotFound(w, r)
		return
	}
	audioFile := entry.Files[0]
	info, err := os.Stat(audioFile)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(audioFile))
	if ext == ".m4b" || ext == ".m4a" {
		w.Header().Set("Content-Type", "audio/mp4")
	}
	http.ServeFile(w, r, audioFile)
}

func (s *Server) handleDeleteArchiveEntryUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	deleted, err := s.pipeline.DeleteHoldingEntry(r.Context(), bucket, entryID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderNotice(w, true, "Holding item no longer exists")
			return
		}
		s.renderNotice(w, true, "Failed deleting holding copy: "+err.Error())
		return
	}

	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	counts := s.loadNavCounts(r.Context())

	if trig, err := json.Marshal(map[string]any{
		"forgeArchiveUpdated": map[string]string{"entryId": deleted.EntryID, "bucket": string(bucket)},
	}); err == nil {
		w.Header().Set("HX-Trigger", string(trig))
	}

	copyKind := "archived copy"
	if bucket == pipeline.HoldingBucketDuplicates {
		copyKind = "duplicate copy"
	}
	msg := fmt.Sprintf("Deleted %s %q (freed %s)", copyKind, deleted.RelPath, formatBytes(deleted.TotalBytes))
	var out bytes.Buffer
	fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`, template.HTMLEscapeString(msg))
	_, _, _, reviewedVM := s.queryArchiveRows(r.Context(), bucket, "", "", "", "", 1)
	s.writeArchiveReviewedButtonOOB(&out, reviewedVM)
	writeNavPillsOOB(&out, counts)
	writeHoldingLensPillsOOB(&out, counts)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleToggleArchiveReviewedUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	updated, err := s.pipeline.ToggleHoldingEntryReviewed(r.Context(), bucket, entryID, nil)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderNotice(w, true, "Holding item not found")
			return
		}
		s.renderNotice(w, true, "Failed updating reviewed status: "+err.Error())
		return
	}

	reviewedVM := s.fastArchiveReviewedActionVM(r.Context(), bucket)
	toggleVM := archiveRowVM{
		Bucket:   string(bucket),
		EntryID:  updated.EntryID,
		Reviewed: updated.Reviewed,
	}

	var out bytes.Buffer
	if r.URL.Query().Get("from") == "modal" {
		btnClass := "btn"
		btnLabel := "○ Mark Reviewed"
		if updated.Reviewed {
			btnClass = "btn btn-ok"
			btnLabel = "✓ Reviewed (Unmark)"
		}
		fmt.Fprintf(&out,
			`<button type="button" class="%s" hx-post="/ui/archive/%s/reviewed?lens=%s&amp;from=modal" hx-target="this" hx-swap="outerHTML">%s</button>`,
			btnClass,
			template.HTMLEscapeString(updated.EntryID),
			template.HTMLEscapeString(string(bucket)),
			btnLabel,
		)
		var rowBtn bytes.Buffer
		_ = s.templates.ExecuteTemplate(&rowBtn, "archive_review_toggle", toggleVM)
		out.WriteString(strings.Replace(rowBtn.String(), "<button ", `<button hx-swap-oob="outerHTML" `, 1))
	} else {
		if err := s.templates.ExecuteTemplate(&out, "archive_review_toggle", toggleVM); err != nil {
			s.logger.Error("template render failed", "template", "archive_review_toggle", "err", err)
			http.Error(w, "template error", http.StatusInternalServerError)
			return
		}
	}
	s.writeArchiveReviewedButtonOOB(&out, reviewedVM)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) fastArchiveReviewedActionVM(ctx context.Context, bucket pipeline.HoldingBucket) archiveReviewedActionVM {
	reviewedIDs, err := s.store.ListReviewedArchiveIDs(ctx)
	if err != nil || len(reviewedIDs) == 0 {
		return archiveReviewedActionVM{Bucket: string(bucket)}
	}

	s.archMetaMu.Lock()
	loaded := s.archMetaLoaded[bucket]
	var (
		count      int
		totalBytes int64
		unverified int
	)
	if loaded {
		for id := range reviewedIDs {
			meta, ok := s.archMetaCache[id]
			if !ok || meta.bucket != bucket {
				continue
			}
			count++
			totalBytes += meta.bytes
			if !meta.verified {
				unverified++
			}
		}
	}
	s.archMetaMu.Unlock()

	if loaded {
		return buildArchiveReviewedActionVM(bucket, count, totalBytes, unverified)
	}

	// Cold cache fallback (populates archMetaCache for subsequent instant clicks).
	_, _, _, vm := s.queryArchiveRows(ctx, bucket, "", "", "", "", 1)
	return vm
}

func (s *Server) handleDeleteReviewedArchiveUI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	deletedCount, freedBytes, err := s.pipeline.DeleteReviewedHoldingEntries(r.Context(), bucket)
	if err != nil {
		s.renderNotice(w, true, "Failed deleting reviewed holding items: "+err.Error())
		return
	}

	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	counts := s.loadNavCounts(r.Context())

	if trig, err := json.Marshal(map[string]any{
		"forgeArchiveUpdated": map[string]any{"bulk": true, "bucket": string(bucket), "deleted": deletedCount},
	}); err == nil {
		w.Header().Set("HX-Trigger", string(trig))
	}

	_, itemNoun, itemPlural := holdingBucketCopy(bucket)
	msg := fmt.Sprintf("No reviewed %s to delete", itemPlural)
	if deletedCount == 1 {
		msg = fmt.Sprintf("Deleted 1 reviewed %s (freed %s)", itemNoun, formatBytes(freedBytes))
	} else if deletedCount > 1 {
		msg = fmt.Sprintf("Deleted %d reviewed %s (freed %s)", deletedCount, itemPlural, formatBytes(freedBytes))
	}

	_, _, _, reviewedVM := s.queryArchiveRows(r.Context(), bucket, "", "", "", "", 1)
	var out bytes.Buffer
	fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`, template.HTMLEscapeString(msg))
	s.writeArchiveReviewedButtonOOB(&out, reviewedVM)
	writeNavPillsOOB(&out, counts)
	writeHoldingLensPillsOOB(&out, counts)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) writeArchiveReviewedButtonOOB(out *bytes.Buffer, vm archiveReviewedActionVM) {
	out.WriteString(`<div id="archive-reviewed-actions" class="toolbar-group" hx-swap-oob="innerHTML">`)
	_ = s.templates.ExecuteTemplate(out, "archive_reviewed_button", vm)
	out.WriteString(`</div>`)
}

func writeHoldingLensPillsOOB(out *bytes.Buffer, counts navCounts) {
	fmt.Fprintf(out, `<span id="holding-lens-pill-archive" class="pill" hx-swap-oob="outerHTML">%d</span>`, counts.ArchivedItems)
	fmt.Fprintf(out, `<span id="holding-lens-pill-duplicates" class="pill" hx-swap-oob="outerHTML">%d</span>`, counts.DuplicateItems)
}

func (s *Server) handleListArchiveAPI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entries, err := s.pipeline.ListHoldingEntries(r.Context(), bucket)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]archiveAPIItem, 0, len(entries))
	for _, e := range entries {
		item := archiveAPIItem{
			Bucket:        string(bucket),
			EntryID:       e.EntryID,
			RelPath:       e.RelPath,
			Reviewed:      e.Reviewed,
			IsFolder:      e.IsFolder,
			IsArchiveFile: e.IsArchiveFile,
			Format:        e.Format,
			TrackCount:    e.TrackCount,
			TotalBytes:    e.TotalBytes,
			ModTime:       e.ModTime,
			MatchSource:   e.MatchSource,
			ShelvedExists: e.ShelvedExists,
			ShelvedPath:   e.ShelvedPath,
		}
		if e.MatchedBook != nil {
			item.ForgeID = e.MatchedBook.ForgeID
			item.BookTitle = e.MatchedBook.Title
			item.BookAuthor = e.MatchedBook.Author
		}
		if e.ShelvedExists && e.ShelvedPath != "" {
			v := s.validateM4BCached(e.ShelvedPath)
			item.M4BCheck = &v
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"bucket": string(bucket), "entries": items, "count": len(items)})
}

func (s *Server) handleArchiveCover(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	entry, err := s.pipeline.GetHoldingEntry(r.Context(), bucket, entryID)
	if err != nil || entry.IsArchiveFile || len(entry.Files) == 0 {
		http.NotFound(w, r)
		return
	}
	data, mime, err := media.ExtractCoverOrFolder(r.Context(), entry.Files[0])
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleDeleteArchiveEntryAPI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	deleted, err := s.pipeline.DeleteHoldingEntry(r.Context(), bucket, entryID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeAPIError(w, http.StatusNotFound, "holding entry not found")
		case errors.Is(err, pipeline.ErrPathOutsideRoots):
			writeAPIError(w, http.StatusBadRequest, err.Error())
		default:
			writeAPIError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{
		"bucket":      string(bucket),
		"deleted":     deleted.EntryID,
		"rel_path":    deleted.RelPath,
		"freed_bytes": deleted.TotalBytes,
	})
}

func (s *Server) handleToggleArchiveReviewedAPI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	entryID := strings.TrimSpace(r.PathValue("id"))
	var payload struct {
		Reviewed *bool `json:"reviewed"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	updated, err := s.pipeline.ToggleHoldingEntryReviewed(r.Context(), bucket, entryID, payload.Reviewed)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "holding entry not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bucket":   string(bucket),
		"entry_id": updated.EntryID,
		"rel_path": updated.RelPath,
		"reviewed": updated.Reviewed,
	})
}

func (s *Server) handleDeleteReviewedArchiveAPI(w http.ResponseWriter, r *http.Request) {
	bucket := holdingBucketFromRequest(r)
	deletedCount, freedBytes, err := s.pipeline.DeleteReviewedHoldingEntries(r.Context(), bucket)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{
		"bucket":        string(bucket),
		"deleted_count": deletedCount,
		"freed_bytes":   freedBytes,
	})
}

func (s *Server) queryArchiveRows(ctx context.Context, bucket pipeline.HoldingBucket, search, statusFilter, sortBy, sortDir string, requestedPage int) ([]archiveRowVM, int, pagerVM, archiveReviewedActionVM) {
	_, itemNoun, itemPlural := holdingBucketCopy(bucket)
	entries, err := s.pipeline.ListHoldingEntries(ctx, bucket)
	if err != nil {
		s.logger.Warn("failed listing holding entries", "bucket", string(bucket), "err", err)
		pager, _ := buildPagerVM(requestedPage, defaultTablePageSize, 0, 0, false, itemNoun, itemPlural, "")
		return nil, 0, pager, archiveReviewedActionVM{Bucket: string(bucket)}
	}

	totalAll := len(entries)
	var (
		totalBytes        int64
		reviewedCount     int
		reviewedBytes     int64
		reviewedUnverifed int
	)
	q := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(search), "~"))
	sf := strings.ToLower(strings.TrimSpace(statusFilter))

	rows := make([]archiveRowVM, 0, len(entries))
	freshMeta := make(map[string]cachedArchiveRowMeta, len(entries))
	for _, e := range entries {
		totalBytes += e.TotalBytes
		vm := s.buildArchiveRowVM(e)
		verified := vm.ShelvedExists && vm.M4BValid
		freshMeta[e.EntryID] = cachedArchiveRowMeta{
			bucket:   bucket,
			bytes:    e.TotalBytes,
			verified: verified,
		}

		if vm.Reviewed {
			reviewedCount++
			reviewedBytes += e.TotalBytes
			if !verified {
				reviewedUnverifed++
			}
		}

		if sf == "reviewed" && !vm.Reviewed {
			continue
		}
		if sf == "verified" && !(vm.ShelvedExists && vm.M4BValid) {
			continue
		}
		if sf == "attention" && (vm.ShelvedExists && vm.M4BValid) {
			continue
		}

		if q != "" {
			haystack := strings.ToLower(strings.Join([]string{
				vm.RelPath,
				vm.BookAuthor,
				vm.BookTitle,
				vm.AudibleASIN,
				vm.ForgeID,
				vm.ShortID,
				vm.ArchiveSummary,
			}, " "))
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		rows = append(rows, vm)
	}

	s.archMetaMu.Lock()
	for id, m := range s.archMetaCache {
		if m.bucket == bucket {
			delete(s.archMetaCache, id)
		}
	}
	for id, m := range freshMeta {
		s.archMetaCache[id] = m
	}
	s.archMetaLoaded[bucket] = true
	s.archMetaMu.Unlock()

	sortArchiveRows(rows, sortBy, sortDir)

	filtered := strings.TrimSpace(search) != "" || strings.TrimSpace(statusFilter) != ""
	sizeNote := ""
	if totalAll > 0 {
		sizeNote = formatBytes(totalBytes)
	}
	pager, offset := buildPagerVM(requestedPage, defaultTablePageSize, len(rows), totalAll, filtered, itemNoun, itemPlural, sizeNote)
	start := min(offset, len(rows))
	end := min(offset+defaultTablePageSize, len(rows))
	return rows[start:end], totalAll, pager, buildArchiveReviewedActionVM(bucket, reviewedCount, reviewedBytes, reviewedUnverifed)
}

func buildArchiveReviewedActionVM(bucket pipeline.HoldingBucket, count int, totalBytes int64, unverified int) archiveReviewedActionVM {
	if count <= 0 {
		return archiveReviewedActionVM{Bucket: string(bucket)}
	}
	dirLabel, _, itemPlural := holdingBucketCopy(bucket)
	sizeStr := formatBytes(totalBytes)
	var confirmMsg string
	if unverified == 0 {
		confirmMsg = fmt.Sprintf("Permanently delete %d reviewed %s (%s) from %s? All shelved Library M4Bs will be kept.", count, itemPlural, sizeStr, dirLabel)
	} else {
		confirmMsg = fmt.Sprintf("WARNING: %d of %d reviewed item(s) does NOT have a confirmed valid shelved M4B! Permanently delete all %d reviewed %s (%s) from %s anyway?", unverified, count, count, itemPlural, sizeStr, dirLabel)
	}
	return archiveReviewedActionVM{
		Bucket:      string(bucket),
		Count:       count,
		SizeDisplay: sizeStr,
		ConfirmMsg:  confirmMsg,
	}
}

func (s *Server) buildArchiveRowVM(e pipeline.ArchiveEntry) archiveRowVM {
	bucket := pipeline.NormalizeHoldingBucket(string(e.Bucket))
	fmtUpper := strings.ToUpper(e.Format)
	if fmtUpper == "" {
		fmtUpper = "FILE"
	}
	var archSummary string
	switch {
	case e.IsArchiveFile:
		archSummary = fmtUpper + " archive"
	case e.IsFolder:
		if e.TrackCount == 1 {
			archSummary = "1 × " + fmtUpper + " (folder)"
		} else {
			archSummary = fmt.Sprintf("%d × %s", e.TrackCount, fmtUpper)
		}
	default:
		archSummary = fmtUpper
	}

	modDisp := "—"
	if !e.ModTime.IsZero() {
		modDisp = e.ModTime.UTC().Format("2006-01-02 15:04")
	}

	vm := archiveRowVM{
		Bucket:         string(bucket),
		EntryID:        e.EntryID,
		RelPath:        e.RelPath,
		Reviewed:       e.Reviewed,
		ArchiveSummary: archSummary,
		ArchiveSize:    formatBytes(e.TotalBytes),
		ArchiveBytes:   e.TotalBytes,
		ModDisplay:     modDisp,
		ModUnix:        e.ModTime.Unix(),
		ShelvedLabel:   "Not Shelved",
		ShelvedClass:   "badge-pending",
		ShelvedTooltip: "No matching shelved book found in Library",
		CanPlayHolding: !e.IsArchiveFile && len(e.Files) > 0,
	}

	if e.MatchedBook != nil {
		b := *e.MatchedBook
		vm.HasMatchedBook = true
		vm.ForgeID = b.ForgeID
		vm.ShortID = shortID(b.ForgeID)
		vm.BookTitle = bookDisplayName(b)
		vm.BookAuthor = b.Author
		vm.BookSeries = b.Series
		vm.AudibleASIN = b.AudibleASIN

		if e.ShelvedExists {
			vm.ShelvedExists = true
			vm.ShelvedLabel = "✓ Shelved"
			vm.ShelvedClass = "badge-shelved"
			vm.ShelvedTooltip = fmt.Sprintf("Confirmed on disk: %s (%s)", b.RelativePath, vm.ShortID)
			vm.CanPlay = true

			sizeBytes := b.FileSize
			if sizeBytes <= 0 && e.ShelvedPath != "" {
				if st, err := os.Stat(e.ShelvedPath); err == nil {
					sizeBytes = st.Size()
				}
			}
			parts := make([]string, 0, 4)
			if b.Format != "" {
				parts = append(parts, strings.ToUpper(b.Format))
			}
			if audio := formatAudioStream(b.BitrateKbps, b.Channels); audio != "—" {
				parts = append(parts, audio)
			}
			if dur := formatDuration(b.DurationSec); dur != "—" {
				parts = append(parts, dur)
			}
			if sz := formatBytes(sizeBytes); sz != "—" {
				parts = append(parts, sz)
			}
			vm.ShelvedSummary = strings.Join(parts, " · ")

			if e.ShelvedPath != "" {
				check := s.validateM4BCached(e.ShelvedPath)
				vm.HasM4BCheck = true
				vm.M4BValid = check.Valid
				if check.Valid {
					vm.M4BLabel = "✓ Valid M4B"
					vm.M4BClass = "badge-done"
					vm.M4BTooltip = formatM4BValidTooltip(check)
				} else {
					vm.M4BLabel = "✕ Invalid M4B"
					vm.M4BClass = "badge-failed"
					vm.M4BTooltip = "Invalid M4B: " + check.Reason
				}
			}
		} else if b.Disposition == store.DispositionShelved || b.Disposition == store.DispositionMissing {
			vm.ShelvedLabel = "Missing on Disk"
			vm.ShelvedClass = "badge-failed"
			vm.ShelvedTooltip = fmt.Sprintf("Library record exists (%s), but file is missing at %s", vm.ShortID, b.RelativePath)
		} else {
			vm.ShelvedLabel = "Not Shelved"
			vm.ShelvedClass = "badge-pending"
			vm.ShelvedTooltip = fmt.Sprintf("Matched book %s has disposition %q", vm.ShortID, b.Disposition)
		}
	}

	vm.DeleteConfirm = buildArchiveDeleteConfirm(bucket, e.RelPath, vm.ArchiveSize, vm.ShelvedExists && vm.M4BValid)
	return vm
}

func (s *Server) buildArchiveCompareModalVM(ctx context.Context, e pipeline.ArchiveEntry) archiveCompareModalVM {
	bucket := pipeline.NormalizeHoldingBucket(string(e.Bucket))
	row := s.buildArchiveRowVM(e)

	// Inspect Shelved Library copy (live tags + ffprobe + M4B validation).
	shelvedPane := archiveComparePaneVM{
		Heading:     "SHELVED LIBRARY COPY",
		BadgeLabel:  row.ShelvedLabel,
		BadgeClass:  row.ShelvedClass,
		HasM4BCheck: row.HasM4BCheck,
		M4BValid:    row.M4BValid,
		M4BLabel:    row.M4BLabel,
		M4BClass:    row.M4BClass,
		M4BTooltip:  row.M4BTooltip,
	}
	var (
		shelvedMeta     media.Metadata
		shelvedInfo     media.AudioInfo
		hasShelvedInfo  bool
		shelvedSize     int64
		shelvedChapters string
		shelvedPath     string
		shelvedFormat   string
	)
	if e.MatchedBook != nil {
		b := *e.MatchedBook
		shelvedPane.ForgeID = b.ForgeID
		shelvedPane.ShortID = shortID(b.ForgeID)
		shelvedPane.Title = bookDisplayName(b)
		shelvedPane.Author = b.Author
		shelvedPane.CoverURL = "/api/books/" + b.ForgeID + "/cover"
		shelvedPath = b.RelativePath
		shelvedFormat = strings.ToUpper(b.Format)
		shelvedSize = b.FileSize
		shelvedPane.AudioDisplay = formatAudioStream(b.BitrateKbps, b.Channels)
		shelvedPane.DurationDisplay = formatDuration(b.DurationSec)
		shelvedMeta = metadataFromBook(b)

		if e.ShelvedExists && e.ShelvedPath != "" {
			shelvedPath = e.ShelvedPath
			if fi, err := os.Stat(e.ShelvedPath); err == nil {
				shelvedSize = fi.Size()
			}
			if liveMeta, err := media.ReadTags(ctx, e.ShelvedPath); err == nil {
				shelvedMeta = liveMeta
				if t := liveMeta.EffectiveTitle(); t != "" {
					shelvedPane.Title = t
				}
				if a := liveMeta.EffectiveAuthor(); a != "" {
					shelvedPane.Author = a
				}
			}
			if info, err := media.Probe(ctx, e.ShelvedPath); err == nil {
				shelvedInfo = info
				hasShelvedInfo = true
				shelvedPane.AudioDisplay = formatAudioStream(info.BitrateKbps(), info.Channels)
				shelvedPane.DurationDisplay = formatDuration(info.DurationSec)
				shelvedFormat = strings.ToUpper(strings.TrimPrefix(filepath.Ext(e.ShelvedPath), "."))
				if info.Codec != "" {
					shelvedFormat += " (" + info.Codec + ")"
				}
				if info.ChapterCount > 0 {
					shelvedChapters = strconv.Itoa(info.ChapterCount)
				} else {
					shelvedChapters = "0"
				}
			}
		}
		shelvedPane.FormatCodec = shelvedFormat
		shelvedPane.SizeDisplay = formatBytes(shelvedSize)
		shelvedPane.TrackSummary = "1 file"
		shelvedPane.ChapterSummary = shelvedChapters
	} else {
		shelvedPane.Title = "(No matching shelved book)"
		shelvedPane.SizeDisplay = "—"
		shelvedPane.AudioDisplay = "—"
		shelvedPane.DurationDisplay = "—"
		shelvedPane.TrackSummary = "—"
	}

	// Inspect Holding copy (live tags + ffprobe from archive_dir or duplicates_dir).
	rightHeading := "ARCHIVED ORIGINAL (archive_dir)"
	rightBadge := "Archived"
	rightBadgeClass := "badge-incoming"
	modalTitle := "Archive vs. Shelved Metadata"
	sourceLabel := "Archived"
	rightColHeader := "Archived Original"
	deleteBtnLabel := "Delete Copy in archive_dir"
	if bucket == pipeline.HoldingBucketDuplicates {
		rightHeading = "SET-ASIDE DUPLICATE (duplicates_dir)"
		rightBadge = "Duplicate"
		rightBadgeClass = "badge-duplicate"
		modalTitle = "Duplicate vs. Shelved Metadata"
		sourceLabel = "Duplicate"
		rightColHeader = "Set-Aside Duplicate"
		deleteBtnLabel = "Delete Copy in duplicates_dir"
	}

	archPane := archiveComparePaneVM{
		Heading:         rightHeading,
		BadgeLabel:      rightBadge,
		BadgeClass:      rightBadgeClass,
		Title:           filepath.Base(e.RelPath),
		SizeDisplay:     formatBytes(e.TotalBytes),
		AudioDisplay:    "—",
		DurationDisplay: "—",
		FormatCodec:     strings.ToUpper(e.Format),
		TrackSummary:    row.ArchiveSummary,
	}
	var (
		archMeta     media.Metadata
		archChapters string
	)
	if !e.IsArchiveFile && len(e.Files) > 0 {
		archPane.CoverURL = fmt.Sprintf("/api/archive/%s/cover?lens=%s", e.EntryID, string(bucket))
		if liveMeta, err := media.ReadTags(ctx, e.Files[0]); err == nil {
			archMeta = liveMeta
			if t := liveMeta.EffectiveTitle(); t != "" {
				archPane.Title = t
			}
			if a := liveMeta.EffectiveAuthor(); a != "" {
				archPane.Author = a
			}
		}
		if info, err := media.Probe(ctx, e.Files[0]); err == nil {
			archPane.AudioDisplay = formatAudioStream(info.BitrateKbps(), info.Channels)
			totalDur := info.DurationSec
			if len(e.Files) > 1 && len(e.Files) <= 200 {
				for _, f := range e.Files[1:] {
					if ti, tErr := media.Probe(ctx, f); tErr == nil {
						totalDur += ti.DurationSec
					}
				}
			}
			archPane.DurationDisplay = formatDuration(totalDur)
			archPane.FormatCodec = strings.ToUpper(e.Format)
			if info.Codec != "" {
				archPane.FormatCodec += " (" + info.Codec + ")"
			}
			if info.ChapterCount > 0 {
				archChapters = strconv.Itoa(info.ChapterCount)
			} else if len(e.Files) > 1 {
				archChapters = fmt.Sprintf("%d tracks", len(e.Files))
			} else {
				archChapters = "0"
			}
			archPane.ChapterSummary = archChapters
		}
	}

	fmtYear := func(y *int) string {
		if y == nil || *y <= 0 {
			return ""
		}
		return strconv.Itoa(*y)
	}
	fmtSeries := func(series, idx string) string {
		if series != "" && idx != "" {
			return fmt.Sprintf("%s #%s", series, idx)
		}
		return series
	}

	addRow := func(label, left, right string) archiveCompareRowVM {
		return archiveCompareRowVM{
			Label:   label,
			Left:    left,
			Right:   right,
			Changed: strings.TrimSpace(left) != strings.TrimSpace(right),
		}
	}

	shelvedCodec := shelvedPane.FormatCodec
	if hasShelvedInfo && shelvedInfo.SampleRate > 0 {
		shelvedCodec = fmt.Sprintf("%s · %d Hz", shelvedCodec, shelvedInfo.SampleRate)
	}

	rows := []archiveCompareRowVM{
		addRow("Author", shelvedMeta.EffectiveAuthor(), archMeta.EffectiveAuthor()),
		addRow("Title", shelvedMeta.Title, archMeta.Title),
		addRow("Album", shelvedMeta.Album, archMeta.Album),
		addRow("Subtitle", shelvedMeta.Subtitle, archMeta.Subtitle),
		addRow("Series", fmtSeries(shelvedMeta.Series, shelvedMeta.SeriesIndex), fmtSeries(archMeta.Series, archMeta.SeriesIndex)),
		addRow("Narrator", shelvedMeta.Narrator, archMeta.Narrator),
		addRow("Year", fmtYear(shelvedMeta.Year), fmtYear(archMeta.Year)),
		addRow("Audible ASIN", shelvedMeta.AudibleASIN, archMeta.AudibleASIN),
		addRow("Genre", shelvedMeta.Genre, archMeta.Genre),
		addRow("Publisher", shelvedMeta.Publisher, archMeta.Publisher),
		addRow("Language", shelvedMeta.Language, archMeta.Language),
		addRow("FORGE_ID", shelvedMeta.ForgeID, archMeta.ForgeID),
		addRow("Format / Codec", shelvedCodec, archPane.FormatCodec),
		addRow("Bitrate / Ch", shelvedPane.AudioDisplay, archPane.AudioDisplay),
		addRow("Chapters", shelvedPane.ChapterSummary, archPane.ChapterSummary),
		addRow("Duration", shelvedPane.DurationDisplay, archPane.DurationDisplay),
		addRow("Total Size", shelvedPane.SizeDisplay, archPane.SizeDisplay),
		addRow("Tracks", shelvedPane.TrackSummary, archPane.TrackSummary),
		addRow("Description", shelvedMeta.Comment, archMeta.Comment),
		addRow("Disk Path", shelvedPath, e.AbsPath),
	}

	return archiveCompareModalVM{
		Bucket:         string(bucket),
		EntryID:        e.EntryID,
		RelPath:        e.RelPath,
		Reviewed:       e.Reviewed,
		CanPlay:        row.CanPlay,
		CanPlayHolding: row.CanPlayHolding,
		ForgeID:        row.ForgeID,
		ModalTitle:     modalTitle,
		SourceLabel:    sourceLabel,
		RightColHeader: rightColHeader,
		DeleteBtnLabel: deleteBtnLabel,
		Shelved:        shelvedPane,
		Archived:       archPane,
		Rows:           rows,
		DeleteConfirm:  row.DeleteConfirm,
		WarnUnverified: !(row.ShelvedExists && row.M4BValid),
	}
}

func metadataFromBook(b store.Book) media.Metadata {
	return media.Metadata{
		ForgeID:     b.ForgeID,
		Author:      b.Author,
		AlbumArtist: b.Author,
		Title:       b.Title,
		Album:       b.Title,
		Subtitle:    b.Subtitle,
		Series:      b.Series,
		SeriesIndex: b.SeriesIndex,
		Narrator:    b.Narrator,
		Year:        b.Year,
		Genre:       b.Genre,
		Publisher:   b.Publisher,
		Language:    b.Language,
		AudibleASIN: b.AudibleASIN,
		Comment:     b.Comment,
	}
}

func formatM4BValidTooltip(v media.M4BValidation) string {
	parts := []string{"Valid ISO-BMFF M4B container"}
	if v.Codec != "" {
		parts = append(parts, "codec="+v.Codec)
	}
	if v.DurationSec > 0 {
		parts = append(parts, "duration="+formatDuration(v.DurationSec))
	}
	return strings.Join(parts, " · ")
}

func buildArchiveDeleteConfirm(bucket pipeline.HoldingBucket, relPath, size string, verified bool) string {
	dirLabel, _, _ := holdingBucketCopy(bucket)
	kindLabel := "archived copy"
	if bucket == pipeline.HoldingBucketDuplicates {
		kindLabel = "duplicate copy"
	}
	if verified {
		return fmt.Sprintf("Delete %s %q (%s) from %s? Your verified shelved Library M4B will NOT be touched.", kindLabel, relPath, size, dirLabel)
	}
	return fmt.Sprintf("WARNING: No valid shelved M4B was confirmed for %q (%s). Permanently delete this %s from %s anyway?", relPath, size, kindLabel, dirLabel)
}

func sortArchiveRows(rows []archiveRowVM, sortBy, sortDir string) {
	if sortBy == "" {
		return
	}
	desc := sortDir == "desc"
	lessStr := func(a, b string) bool {
		al, bl := strings.ToLower(a), strings.ToLower(b)
		if desc {
			return al > bl
		}
		return al < bl
	}
	sort.SliceStable(rows, func(i, j int) bool {
		switch sortBy {
		case "reviewed":
			if rows[i].Reviewed != rows[j].Reviewed {
				if desc {
					return !rows[i].Reviewed && rows[j].Reviewed
				}
				return rows[i].Reviewed && !rows[j].Reviewed
			}
			return lessStr(rows[i].RelPath, rows[j].RelPath)
		case "archive":
			return lessStr(rows[i].RelPath, rows[j].RelPath)
		case "size":
			if desc {
				return rows[i].ArchiveBytes > rows[j].ArchiveBytes
			}
			return rows[i].ArchiveBytes < rows[j].ArchiveBytes
		case "book", "title":
			if cmp := store.CompareIgnoreArticleBlanksLast(rows[i].BookTitle, rows[j].BookTitle, desc); cmp != 0 {
				return cmp < 0
			}
			ai := strings.ToLower(strings.TrimSpace(rows[i].BookAuthor))
			aj := strings.ToLower(strings.TrimSpace(rows[j].BookAuthor))
			if ai != aj {
				return ai < aj
			}
			return strings.ToLower(rows[i].RelPath) < strings.ToLower(rows[j].RelPath)
		case "series":
			if cmp := store.CompareIgnoreArticleBlanksLast(rows[i].BookSeries, rows[j].BookSeries, desc); cmp != 0 {
				return cmp < 0
			}
			if cmp := store.CompareIgnoreArticleBlanksLast(rows[i].BookTitle, rows[j].BookTitle, false); cmp != 0 {
				return cmp < 0
			}
			return strings.ToLower(rows[i].RelPath) < strings.ToLower(rows[j].RelPath)
		case "shelved":
			return lessStr(rows[i].ShelvedLabel, rows[j].ShelvedLabel)
		case "m4b":
			return lessStr(rows[i].M4BLabel, rows[j].M4BLabel)
		default:
			if desc {
				return rows[i].ModUnix < rows[j].ModUnix
			}
			return rows[i].ModUnix > rows[j].ModUnix
		}
	})
}
