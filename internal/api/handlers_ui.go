package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/internal/version"
)

type navCounts struct {
	IncomingBooks    int
	LibraryBooks     int
	TotalBooks       int
	PendingProposals int
	RunningJobs      int
	QueuedJobs       int
	ActiveJobs       int
	ArchivedItems    int
	DuplicateItems   int
	HoldingItems     int
}

type libraryLensItemVM struct {
	ID     string
	Label  string
	Href   string
	HXGet  string
	Active bool
}

type healthBadgeVM struct {
	Label   string
	Class   string
	Tooltip string
}

type bookRowVM struct {
	ForgeID         string
	ShortID         string
	Disposition     string
	IncomingStatus  string
	StatusLabel     string
	StatusClass     string
	Author          string
	Title           string
	FilenameHint    string
	SeriesDisplay   string
	Format          string
	AudioDisplay    string
	DurationDisplay string
	AudibleASIN     string
	IncludeInRun    bool
	CanMarkReady    bool
	ReadyTooltip    string
	HasPendingProp  bool
	RuntimeWarning  string
	ConfidenceText  string
	TagStamped      bool
	IsLibrary       bool
	DuplicateOf        string
	IsDuplicate        bool
	PreserveBitrate    bool
	ShelfSuffix        string
	TrackCount         int
	IsMultiTrackFolder bool
	HasTrackOverrides  bool
	DriftHint          string
	HealthBadges       []healthBadgeVM
}

type duplicatePaneVM struct {
	Book            store.Book
	ShortID         string
	ExistsOnDisk    bool
	SizeDisplay     string
	TrackSummary    string
	CodecDisplay    string
	ChapterDisplay  string
	FolderDisplay   string
	AudioDisplay    string
	DurationDisplay string
	SeriesDisplay   string
	YearStr         string
}

type duplicateCompareRowVM struct {
	Label   string
	LibVal  string
	IncVal  string
	Changed bool
}

type duplicateModalVM struct {
	Incoming               duplicatePaneVM
	Library                duplicatePaneVM
	MatchReason            string
	Rows                   []duplicateCompareRowVM
	MaxBitrateKbps         int
	DefaultCopyLibraryTags bool
	DefaultPreserveBitrate bool
	DefaultShelfSuffix     string
	SuffixChips            []string
}

type bookModalVM struct {
	Book            store.Book
	ShortID         string
	Tab             string // "incoming" | "library"
	Mode            string // "edit" | "audible"
	IsLibrary       bool
	DurationDisplay string
	Filename        string
	YearStr         string
	DefaultRegion   string
	CanMarkReady    bool
	AudibleEnabled  bool
	MaxBitrateKbps  int
}

type playerVM struct {
	ID       string
	Title    string
	Author   string
	Filename string
	AudioSrc string
}

type deleteConfirmModalVM struct {
	Book            store.Book
	ShortID         string
	Tab             string
	From            string
	DupGroupID      int64
	DupWinnerID     string
	IsLibrary       bool
	DisplayTitle    string
	DurationDisplay string
	AudioDisplay    string
	ExistsOnDisk    bool
	IsFolder        bool
	TargetSummary   string
	SizeDisplay     string
	DisplayPath     string
}

type audibleCandidateVM struct {
	Index           int
	Product         audible.Product
	ProductJSON     string
	ConfidencePct   float64
	ConfidenceClass string
	RuntimeDisplay  string
	LocalRuntime    string
	RuntimeWarning  string
	MissingCoreMeta bool
	SeriesDisplay   string
	YearStr         string
}

type audibleResultsVM struct {
	ForgeID        string
	Tab            string
	QueryMode      string
	Region         string
	LocalRuntime   string
	ErrorMsg       string
	Candidates     []audibleCandidateVM
	SearchTitle    string
	SearchAuthor   string
	SearchASIN     string
}

type compareFieldVM struct {
	Key      string
	Label    string
	Current  string
	Proposed string
	Changed  bool
}

type audibleCompareVM struct {
	Book            store.Book
	ShortID         string
	Tab             string
	IsLibrary       bool
	LocalRuntime    string
	AudibleRuntime  string
	ConfidenceRaw   float64
	ConfidencePct   float64
	ConfidenceClass string
	RuntimeWarning  string
	MissingCoreMeta bool
	AudibleCoverURL string
	Fields          []compareFieldVM
	CandidateASIN   string
	SearchTitle     string
	SearchAuthor    string
	SearchASIN      string
	SearchRegion    string
}

type proposalItemVM struct {
	ID              int64
	ForgeID         string
	BookTitle       string
	Status          string
	Provider        string
	Model           string
	ConfidencePct   float64
	ConfidenceClass string
	DiffSummary     string
	Active          bool
}

type proposalFieldVM struct {
	Key      string
	Label    string
	Current  string
	Proposed string
	Changed  bool
}

type proposalDetailVM struct {
	ID              int64
	ForgeID         string
	ShortForgeID    string
	BookTitle       string
	Status          string
	Provider        string
	Model           string
	PromptVersion   string
	Reasoning       string
	ConfidencePct   float64
	ConfidenceClass string
	Fields          []proposalFieldVM
	CanRevert       bool
	OperationID     int64
}

type jobRowVM struct {
	ID              int64
	Type            string
	Status          string
	ForgeID         string
	ShortForgeID    string
	ProgressPct     float64
	JobProgressNote string
	HasBookProgress bool
	BookProgressPct float64
	BookLabel       string
	ErrorText       string
	StartedDisplay  string
	EndedDisplay    string
	DurationDisplay string
}

type operationRowVM struct {
	ID             int64
	CreatedDisplay string
	ForgeID        string
	ShortForgeID   string
	Operation      string
	Source         string
	ModelDisplay   string
	Reverted       bool
	Failed         bool
	CanRevert      bool
	ErrorText      string
}

const defaultTablePageSize = 250

type pagerVM struct {
	Page        int
	PageSize    int
	TotalPages  int
	StartItem   int
	EndItem     int
	Matched     int
	TotalAll    int
	Filtered    bool
	HasPrev     bool
	HasNext     bool
	PrevPage    int
	NextPage    int
	SummaryText string
}

type pageVM struct {
	Title            string
	VersionShort     string
	VersionFull      string
	ActiveTab        string
	Counts           navCounts
	Search           string
	SearchField      string
	Disposition      string
	StatusFilter     string
	SortBy           string
	SortDir          string
	LibraryLens      string
	LibraryLenses    []libraryLensItemVM
	Series           *librarySeriesVM
	Health           *libraryHealthVM
	Duplicates       *libraryDuplicatesVM
	Pager            pagerVM
	Books            []bookRowVM
	ShownCount       int
	TotalTabCount    int
	CountSummary     string
	Proposals         []proposalItemVM
	ResolvedProposals int
	SelectedProposal  *proposalDetailVM
	Jobs                 []jobRowVM
	Operations           []operationRowVM
	HoldingLens          string
	HoldingRows          holdingRowsVM
	ArchiveRows          []archiveRowVM
	ArchiveReviewed      archiveReviewedActionVM
	ArchiveDirConfigured bool
	ArchiveDirPath       string
	Settings             SettingsResponse
	Prompt           store.PromptRevision
	PromptHistory    []store.PromptRevision
}

func (s *Server) renderTemplate(w http.ResponseWriter, name string, data any) {
	if vm, ok := data.(pageVM); ok {
		if vm.VersionShort == "" {
			vm.VersionShort = version.Short()
		}
		if vm.VersionFull == "" {
			vm.VersionFull = version.Full()
		}
		data = vm
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, name, data); err != nil {
		s.logger.Error("template render failed", "template", name, "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

func (s *Server) renderNotice(w http.ResponseWriter, isError bool, msg string) {
	s.renderTemplate(w, "notice", map[string]any{
		"IsError": isError,
		"Message": msg,
	})
}

func (s *Server) loadNavCounts(ctx context.Context) navCounts {
	byDisp, _ := s.store.CountBooksByDisposition(ctx)
	incoming := byDisp[store.DispositionIncoming] + byDisp[store.DispositionPendingReview] + byDisp[store.DispositionQuarantined]
	library := byDisp[store.DispositionShelved] + byDisp[store.DispositionMissing]
	total := incoming + library + byDisp[store.DispositionTrashed]

	pending, _ := s.store.ListProposals(ctx, store.ProposalFilter{Status: store.ProposalPending})
	running, _ := s.store.ListJobs(ctx, store.JobFilter{Status: store.JobStatusRunning})
	queued, _ := s.store.ListJobs(ctx, store.JobFilter{Status: store.JobStatusQueued})
	archived := s.pipeline.CountHoldingEntries(pipeline.HoldingBucketArchive)
	duplicates := s.pipeline.CountHoldingEntries(pipeline.HoldingBucketDuplicates)
	return navCounts{
		IncomingBooks:    incoming,
		LibraryBooks:     library,
		TotalBooks:       total,
		PendingProposals: len(pending),
		RunningJobs:      len(running),
		QueuedJobs:       len(queued),
		ActiveJobs:       len(running) + len(queued),
		ArchivedItems:    archived,
		DuplicateItems:   duplicates,
		HoldingItems:     archived + duplicates,
	}
}

func (s *Server) handleIncomingPage(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)
	counts := s.loadNavCounts(r.Context())
	rows, pager := s.queryIncomingRows(r.Context(), q, field, statusFilter, sortBy, sortDir, page, counts.IncomingBooks)
	s.renderTemplate(w, "layout", pageVM{
		Title:         "Incoming",
		ActiveTab:     "incoming",
		Counts:        counts,
		Search:        q,
		SearchField:   field,
		StatusFilter:  statusFilter,
		SortBy:        sortBy,
		SortDir:       sortDir,
		Pager:         pager,
		Books:         rows,
		ShownCount:    len(rows),
		TotalTabCount: counts.IncomingBooks,
		CountSummary:  pager.SummaryText,
	})
}

func (s *Server) handleIncomingTableUI(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)
	counts := s.loadNavCounts(r.Context())
	rows, pager := s.queryIncomingRows(r.Context(), q, field, statusFilter, sortBy, sortDir, page, counts.IncomingBooks)

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "incoming_rows", rows); err != nil {
		s.logger.Error("template render failed", "template", "incoming_rows", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeTablePagerOOB(&out, pager)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func normalizeLibraryLens(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "series":
		return "series"
	case "duplicates":
		return "duplicates"
	case "health":
		return "health"
	case "", "all":
		return "all"
	default:
		return "all"
	}
}

func buildLibraryLenses(activeLens string) []libraryLensItemVM {
	return []libraryLensItemVM{
		{
			ID:     "all",
			Label:  "All Books",
			Href:   "/library?lens=all",
			HXGet:  "/ui/library/lens?lens=all",
			Active: activeLens == "all",
		},
		{
			ID:     "series",
			Label:  "Series",
			Href:   "/library?lens=series",
			HXGet:  "/ui/library/lens?lens=series",
			Active: activeLens == "series",
		},
		{
			ID:     "duplicates",
			Label:  "Duplicates",
			Href:   "/library?lens=duplicates",
			HXGet:  "/ui/library/lens?lens=duplicates",
			Active: activeLens == "duplicates",
		},
		{
			ID:     "health",
			Label:  "Health",
			Href:   "/library?lens=health",
			HXGet:  "/ui/library/lens?lens=health",
			Active: activeLens == "health",
		},
	}
}

func (s *Server) buildLibraryPageVM(r *http.Request) pageVM {
	lens := normalizeLibraryLens(r.URL.Query().Get("lens"))
	if lens == "series" {
		return s.buildLibrarySeriesPageVM(r)
	}
	if lens == "health" {
		return s.buildLibraryHealthPageVM(r)
	}
	if lens == "duplicates" {
		return s.buildLibraryDuplicatesPageVM(r)
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	disp := strings.TrimSpace(r.URL.Query().Get("disposition"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)
	counts := s.loadNavCounts(r.Context())
	rows, pager := s.queryLibraryRows(r.Context(), q, field, disp, sortBy, sortDir, page, counts.LibraryBooks)
	return pageVM{
		Title:         "Library",
		ActiveTab:     "library",
		Counts:        counts,
		Search:        q,
		SearchField:   field,
		Disposition:   disp,
		SortBy:        sortBy,
		SortDir:       sortDir,
		LibraryLens:   lens,
		LibraryLenses: buildLibraryLenses(lens),
		Pager:         pager,
		Books:         rows,
		ShownCount:    len(rows),
		TotalTabCount: counts.LibraryBooks,
		CountSummary:  pager.SummaryText,
	}
}

func (s *Server) handleLibraryPage(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout", s.buildLibraryPageVM(r))
}

func (s *Server) handleLibraryLensUI(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "library_lens_content", s.buildLibraryPageVM(r))
}

func (s *Server) handleBooksTableUI(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	field := normalizeSearchField(r.URL.Query().Get("field"))
	disp := strings.TrimSpace(r.URL.Query().Get("disposition"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	sortDir := normalizeSortDir(r.URL.Query().Get("dir"))
	page := parsePageParam(r)
	counts := s.loadNavCounts(r.Context())
	rows, pager := s.queryLibraryRows(r.Context(), q, field, disp, sortBy, sortDir, page, counts.LibraryBooks)

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "books_rows", rows); err != nil {
		s.logger.Error("template render failed", "template", "books_rows", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeTablePagerOOB(&out, pager)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handlePlayerUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	audioSrc := "/api/audio/" + url.PathEscape(book.ForgeID)
	filename := filepath.Base(book.RelativePath)

	trackRel := strings.TrimSpace(r.URL.Query().Get("track"))
	if trackRel == "" {
		trackRel = strings.TrimSpace(r.URL.Query().Get("rel_path"))
	}
	if trackRel != "" {
		bookPath, resolveErr := s.resolveBookFilePath(book)
		if resolveErr != nil {
			http.NotFound(w, r)
			return
		}
		_, cleanRel, trackErr := pipeline.ResolveBookTrackFile(bookPath, trackRel)
		if trackErr != nil {
			if errors.Is(trackErr, pipeline.ErrInvalidTrackPath) {
				http.Error(w, "invalid track path", http.StatusBadRequest)
				return
			}
			http.NotFound(w, r)
			return
		}
		filename = cleanRel
		audioSrc = audioSrc + "?track=" + strings.ReplaceAll(url.QueryEscape(cleanRel), "+", "%20")
	} else if audioPath, audioErr := s.resolveBookAudioFile(book); audioErr == nil {
		filename = filepath.Base(audioPath)
	}

	s.renderTemplate(w, "player", playerVM{
		ID:       book.ForgeID,
		Title:    bookDisplayName(book),
		Author:   strings.TrimSpace(book.Author),
		Filename: filename,
		AudioSrc: audioSrc,
	})
}

func (s *Server) handleBookModalUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "audible" {
		mode = "edit"
	}

	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		s.renderNotice(w, true, "Book not found: "+err.Error())
		return
	}
	isLib := book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing
	if tab == "" {
		if isLib {
			tab = "library"
		} else {
			tab = "incoming"
		}
	}

	yearStr := ""
	if book.Year != nil && *book.Year > 0 {
		yearStr = strconv.Itoa(*book.Year)
	}

	s.renderTemplate(w, "book_modal", bookModalVM{
		Book:            book,
		ShortID:         shortID(book.ForgeID),
		Tab:             tab,
		Mode:            mode,
		IsLibrary:       isLib,
		DurationDisplay: formatDuration(book.DurationSec),
		Filename:        filepath.Base(book.RelativePath),
		YearStr:         yearStr,
		DefaultRegion:   s.cfg.Audible.Region,
		CanMarkReady:    pipeline.HasValidCoreMetadata(book.Author, book.Title) && strings.TrimSpace(book.DuplicateOf) == "",
		AudibleEnabled:  s.audible != nil,
		MaxBitrateKbps:  max(32, s.effectiveConfig(r.Context()).Encoding.MaxBitrateKbps),
	})
}

func (s *Server) handleSaveBookMetadataUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	if err := r.ParseForm(); err != nil {
		s.renderModalError(w, "Invalid form submission")
		return
	}

	tab := strings.ToLower(strings.TrimSpace(r.FormValue("tab")))
	yearPtr, err := parseOptionalYear(r.FormValue("year"))
	if err != nil {
		s.renderModalError(w, err.Error())
		return
	}

	var includePtr *bool
	if r.FormValue("mark_ready") == "true" {
		v := true
		includePtr = &v
	}

	var confPtr *float64
	if rawConf := strings.TrimSpace(r.FormValue("match_confidence")); rawConf != "" {
		if c, err := strconv.ParseFloat(rawConf, 64); err == nil && c >= 0 && c <= 1 {
			confPtr = &c
		}
	}

	var (
		preservePtr *bool
		suffixPtr   *string
	)
	if r.FormValue("has_upgrade_opts") == "true" {
		pv := r.FormValue("preserve_bitrate") == "true"
		preservePtr = &pv
		sv := r.FormValue("shelf_suffix")
		suffixPtr = &sv
	}

	updated, op, err := s.saveBookMetadata(r.Context(), forgeID, BookMetadataUpdateRequest{
		Author:          r.FormValue("author"),
		Title:           r.FormValue("title"),
		Subtitle:        r.FormValue("subtitle"),
		Series:          r.FormValue("series"),
		SeriesIndex:     r.FormValue("series_index"),
		Narrator:        r.FormValue("narrator"),
		Year:            yearPtr,
		Genre:           r.FormValue("genre"),
		Publisher:       r.FormValue("publisher"),
		Language:        r.FormValue("language"),
		AudibleASIN:     r.FormValue("audible_asin"),
		Comment:         r.FormValue("comment"),
		CoverURL:        r.FormValue("cover_url"),
		UseAudibleCover: r.FormValue("use_audible_cover") == "true",
		IncludeInRun:    includePtr,
		MatchConfidence: confPtr,
		RuntimeWarning:  r.FormValue("runtime_warning"),
		PreserveBitrate: preservePtr,
		ShelfSuffix:     suffixPtr,
	})
	if err != nil {
		s.renderModalError(w, err.Error())
		return
	}

	name := bookDisplayName(updated)
	noticeClass := "notice-ok"
	msg := fmt.Sprintf("Saved staged metadata for %q", name)
	if op != nil {
		msg = fmt.Sprintf("Saved & wrote tags for %q (op #%d)", name, op.ID)
	} else if strings.TrimSpace(updated.DuplicateOf) != "" {
		noticeClass = "notice-warn"
		msg = fmt.Sprintf("Saved metadata for %q - matches an existing Library book (click Duplicate to compare or replace)", name)
	} else if updated.IncludeInRun {
		msg = fmt.Sprintf("Saved metadata & marked %q ready for next run", name)
	}

	trigPayload, _ := json.Marshal(map[string]any{
		"forgeBookSaved": map[string]string{
			"forgeId": updated.ForgeID,
			"tab":     tab,
		},
	})
	w.Header().Set("HX-Trigger", string(trigPayload))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Clear modal-root and emit an out-of-band toast notice.
	_, _ = fmt.Fprintf(w,
		`<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice %s">%s</div></div>`,
		noticeClass,
		template.HTMLEscapeString(msg),
	)
}

func (s *Server) renderModalError(w http.ResponseWriter, msg string) {
	w.Header().Set("HX-Retarget", "#modal-error")
	w.Header().Set("HX-Reswap", "innerHTML")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<div class="notice notice-err">%s</div>`, template.HTMLEscapeString(msg))
}

func (s *Server) handleToggleBookReadyUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	updated, err := s.toggleBookReady(r.Context(), forgeID, nil)
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	name := bookDisplayName(updated)
	if updated.IncludeInRun {
		s.renderNotice(w, false, fmt.Sprintf("Marked %q ready for next run", name))
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Removed %q from next run", name))
}

func (s *Server) handleAudibleSearchUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	_ = r.ParseForm()
	tab := strings.ToLower(strings.TrimSpace(r.FormValue("tab")))
	title := strings.TrimSpace(r.FormValue("search_title"))
	author := strings.TrimSpace(r.FormValue("search_author"))
	asin := strings.TrimSpace(r.FormValue("search_asin"))
	region := strings.TrimSpace(r.FormValue("search_region"))

	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		s.renderTemplate(w, "audible_results", audibleResultsVM{
			ForgeID:  forgeID,
			Tab:      tab,
			ErrorMsg: "Book not found: " + err.Error(),
		})
		return
	}

	res, err := s.searchAudibleForBook(r.Context(), forgeID, AudibleSearchRequest{
		Title:  title,
		Author: author,
		ASIN:   asin,
		Region: region,
	})
	if err != nil {
		s.renderTemplate(w, "audible_results", audibleResultsVM{
			ForgeID:      forgeID,
			Tab:          tab,
			LocalRuntime: formatDuration(book.DurationSec),
			ErrorMsg:     err.Error(),
			SearchTitle:  title,
			SearchAuthor: author,
			SearchASIN:   asin,
		})
		return
	}

	vms := make([]audibleCandidateVM, 0, len(res.Candidates))
	for i, cand := range res.Candidates {
		rawJSON, _ := json.Marshal(cand)
		seriesDisp := cand.Product.Series
		if seriesDisp != "" && cand.Product.SeriesIndex != "" {
			seriesDisp = fmt.Sprintf("%s #%s", seriesDisp, cand.Product.SeriesIndex)
		}
		yearStr := ""
		if cand.Product.Year != nil && *cand.Product.Year > 0 {
			yearStr = strconv.Itoa(*cand.Product.Year)
		}
		vms = append(vms, audibleCandidateVM{
			Index:           i,
			Product:         cand.Product,
			ProductJSON:     string(rawJSON),
			ConfidencePct:   cand.Confidence * 100.0,
			ConfidenceClass: confidenceClass(cand.Confidence),
			RuntimeDisplay:  formatDuration(cand.Product.DurationSec),
			LocalRuntime:    formatDuration(book.DurationSec),
			RuntimeWarning:  cand.RuntimeWarning,
			MissingCoreMeta: cand.MissingCoreMeta,
			SeriesDisplay:   seriesDisp,
			YearStr:         yearStr,
		})
	}

	s.renderTemplate(w, "audible_results", audibleResultsVM{
		ForgeID:      forgeID,
		Tab:          tab,
		QueryMode:    res.QueryMode,
		Region:       res.Region,
		LocalRuntime: formatDuration(book.DurationSec),
		Candidates:   vms,
		SearchTitle:  title,
		SearchAuthor: author,
		SearchASIN:   asin,
	})
}

func (s *Server) handleAudibleCompareUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	if err := r.ParseForm(); err != nil {
		s.renderModalError(w, "Invalid selection payload")
		return
	}
	tab := strings.ToLower(strings.TrimSpace(r.FormValue("tab")))
	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		s.renderModalError(w, "Book not found: "+err.Error())
		return
	}

	var cand audible.RankedCandidate
	if err := json.Unmarshal([]byte(r.FormValue("candidate_json")), &cand); err != nil {
		s.renderModalError(w, "Failed decoding Audible candidate: "+err.Error())
		return
	}

	isLib := book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing

	curYear := ""
	if book.Year != nil && *book.Year > 0 {
		curYear = strconv.Itoa(*book.Year)
	}
	propYear := curYear
	if cand.Product.Year != nil && *cand.Product.Year > 0 {
		propYear = strconv.Itoa(*cand.Product.Year)
	}

	// Prefer Audible value when non-empty, otherwise keep current value so blank Audible fields
	// never wipe existing data unintentionally.
	pick := func(cur, aud string) (string, bool) {
		a := strings.TrimSpace(aud)
		c := strings.TrimSpace(cur)
		if a == "" {
			return c, false
		}
		return a, a != c
	}

	addField := func(key, label, cur, aud string) compareFieldVM {
		next, changed := pick(cur, aud)
		return compareFieldVM{Key: key, Label: label, Current: cur, Proposed: next, Changed: changed}
	}

	audGenre := strings.Join(cand.Product.Genres, ", ")
	fields := []compareFieldVM{
		addField("author", "Author (Artist)", book.Author, cand.Product.Author),
		addField("title", "Title (Album)", book.Title, cand.Product.Title),
		addField("subtitle", "Subtitle", book.Subtitle, cand.Product.Subtitle),
		addField("series", "Series", book.Series, cand.Product.Series),
		addField("series_index", "Series #", book.SeriesIndex, cand.Product.SeriesIndex),
		addField("narrator", "Narrator", book.Narrator, cand.Product.Narrator),
		{Key: "year", Label: "Year", Current: curYear, Proposed: propYear, Changed: propYear != curYear},
		addField("audible_asin", "Audible ASIN", book.AudibleASIN, cand.Product.ASIN),
		addField("genre", "Genre", book.Genre, audGenre),
		addField("publisher", "Publisher", book.Publisher, cand.Product.Publisher),
		addField("language", "Language", book.Language, cand.Product.Language),
		addField("comment", "Description / Comment", book.Comment, cand.Product.Description),
	}

	s.renderTemplate(w, "audible_compare", audibleCompareVM{
		Book:            book,
		ShortID:         shortID(book.ForgeID),
		Tab:             tab,
		IsLibrary:       isLib,
		LocalRuntime:    formatDuration(book.DurationSec),
		AudibleRuntime:  formatDuration(cand.Product.DurationSec),
		ConfidenceRaw:   cand.Confidence,
		ConfidencePct:   cand.Confidence * 100.0,
		ConfidenceClass: confidenceClass(cand.Confidence),
		RuntimeWarning:  cand.RuntimeWarning,
		MissingCoreMeta: cand.MissingCoreMeta,
		AudibleCoverURL: cand.Product.CoverURL,
		Fields:          fields,
		CandidateASIN:   cand.Product.ASIN,
		SearchTitle:     r.FormValue("search_title"),
		SearchAuthor:    r.FormValue("search_author"),
		SearchASIN:      r.FormValue("search_asin"),
		SearchRegion:    r.FormValue("search_region"),
	})
}

func (s *Server) handleCleanBookUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	job, err := s.enqueueCleanBook(r.Context(), forgeID, false)
	if err != nil {
		s.renderNotice(w, true, "AI clean failed: "+err.Error())
		return
	}
	label := shortID(forgeID)
	if b, getErr := s.store.GetBook(r.Context(), forgeID); getErr == nil {
		label = fmt.Sprintf("%q", bookDisplayName(b))
	}
	s.renderNotice(w, false, fmt.Sprintf("Queued AI cleanup job #%d for %s", job.ID, label))
}

func (s *Server) handleDeleteBookUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	label := shortID(forgeID)
	if b, getErr := s.store.GetBook(r.Context(), forgeID); getErr == nil {
		label = fmt.Sprintf("%q", bookDisplayName(b))
	}
	_ = s.store.ClearDuplicateLinks(r.Context(), forgeID)
	if err := s.store.DeleteBook(r.Context(), forgeID); err != nil {
		s.renderNotice(w, true, "Delete failed: "+err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
	s.renderNotice(w, false, fmt.Sprintf("Removed %s from database", label))
}

func (s *Server) handleBookDeleteConfirmUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))

	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		s.renderModalError(w, "Book not found: "+err.Error())
		return
	}

	target, err := s.pipeline.InspectBookDiskTarget(book)
	if err != nil {
		s.renderModalError(w, err.Error())
		return
	}

	isLib := book.Disposition == store.DispositionShelved || book.Disposition == store.DispositionMissing
	if tab == "" {
		if isLib {
			tab = "library"
		} else {
			tab = "incoming"
		}
	}

	targetSummary := "Missing on disk (database record only)"
	displayPath := book.RelativePath
	if target.Exists {
		displayPath = target.Path
		if target.IsFolder {
			targetSummary = fmt.Sprintf("Folder (%d audio tracks)", target.AudioFiles)
		} else {
			targetSummary = "Single file"
		}
	}

	from := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("from")))
	dupGroupID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("group_id")), 10, 64)
	dupWinnerID := strings.TrimSpace(r.URL.Query().Get("winner_id"))

	s.renderTemplate(w, "delete_confirm_modal", deleteConfirmModalVM{
		Book:            book,
		ShortID:         shortID(book.ForgeID),
		Tab:             tab,
		From:            from,
		DupGroupID:      dupGroupID,
		DupWinnerID:     dupWinnerID,
		IsLibrary:       isLib,
		DisplayTitle:    bookDisplayName(book),
		DurationDisplay: formatDuration(book.DurationSec),
		AudioDisplay:    formatAudioStream(book.BitrateKbps, book.Channels),
		ExistsOnDisk:    target.Exists,
		IsFolder:        target.IsFolder,
		TargetSummary:   targetSummary,
		SizeDisplay:     formatBytes(target.TotalBytes),
		DisplayPath:     displayPath,
	})
}

func (s *Server) handleDeleteBookFileUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	_ = r.ParseForm()
	tab := strings.ToLower(strings.TrimSpace(r.FormValue("tab")))
	from := strings.ToLower(strings.TrimSpace(r.FormValue("from")))
	dupGroupID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("dup_group_id")), 10, 64)
	dupWinnerID := strings.TrimSpace(r.FormValue("dup_winner_id"))

	s.cancelActiveBookJobs(r.Context(), forgeID)
	var (
		res pipeline.DeleteBookResult
		err error
	)
	if from == "duplicates" {
		res, err = s.pipeline.DeleteDuplicateLoser(r.Context(), dupGroupID, dupWinnerID, forgeID)
	} else {
		res, err = s.pipeline.DeleteBookPermanently(r.Context(), forgeID)
	}
	if err != nil {
		w.Header().Set("HX-Retarget", "#delete-modal-error")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<div class="notice notice-err">Delete failed: %s</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	if tab == "" {
		if res.Book.Disposition == store.DispositionShelved || res.Book.Disposition == store.DispositionMissing {
			tab = "library"
		} else {
			tab = "incoming"
		}
	}

	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
	counts := s.loadNavCounts(r.Context())

	trigPayload, _ := json.Marshal(map[string]any{
		"forgeBookDeleted": map[string]string{
			"forgeId": forgeID,
			"tab":     tab,
		},
	})
	w.Header().Set("HX-Trigger", string(trigPayload))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	name := bookDisplayName(res.Book)
	msg := fmt.Sprintf("Permanently deleted file for %q", name)
	if res.WasMissing {
		msg = fmt.Sprintf("Removed %q from database (file was already missing on disk)", name)
	} else if res.WasFolder {
		msg = fmt.Sprintf("Permanently deleted folder for %q", name)
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`, template.HTMLEscapeString(msg))
	writeNavPillsOOB(&out, counts)
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleDuplicateModalUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	inc, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		s.renderNotice(w, true, "Incoming book not found: "+err.Error())
		return
	}
	if inc.DuplicateOf == "" {
		s.renderNotice(w, true, "This book is no longer flagged as a duplicate")
		return
	}
	lib, err := s.store.GetBook(r.Context(), inc.DuplicateOf)
	if err != nil {
		// Stale link -> clear it cleanly.
		inc.DuplicateOf = ""
		_, _ = s.store.UpdateBook(r.Context(), inc)
		s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: inc.ForgeID})
		s.renderNotice(w, false, "Linked library book no longer exists — cleared duplicate flag")
		return
	}

	incPane := s.buildDuplicatePaneVM(r.Context(), inc, false)
	libPane := s.buildDuplicatePaneVM(r.Context(), lib, true)

	reason := "Matching book in Library"
	switch {
	case inc.Fingerprint != "" && inc.Fingerprint == lib.Fingerprint:
		reason = "Exact audio fingerprint match"
	case inc.AudibleASIN != "" && strings.EqualFold(inc.AudibleASIN, lib.AudibleASIN):
		reason = "Matching Audible ASIN (" + strings.ToUpper(inc.AudibleASIN) + ")"
	case inc.Author != "" && inc.Title != "" && strings.EqualFold(inc.Author, lib.Author) && strings.EqualFold(inc.Title, lib.Title):
		reason = "Matching Author & Title"
	case libPane.FolderDisplay != "" && strings.EqualFold(libPane.FolderDisplay, incPane.FolderDisplay):
		reason = "Target library folder collision"
	}

	incDurDisplay := incPane.DurationDisplay
	if delta := formatDurationDelta(inc.DurationSec, lib.DurationSec); delta != "" {
		incDurDisplay = incDurDisplay + " " + delta
	}

	addRow := func(label, lv, iv string) duplicateCompareRowVM {
		return duplicateCompareRowVM{
			Label:   label,
			LibVal:  lv,
			IncVal:  iv,
			Changed: strings.TrimSpace(lv) != strings.TrimSpace(iv),
		}
	}
	rows := []duplicateCompareRowVM{
		addRow("Author", lib.Author, inc.Author),
		addRow("Title", lib.Title, inc.Title),
		addRow("Series", libPane.SeriesDisplay, incPane.SeriesDisplay),
		addRow("Narrator", lib.Narrator, inc.Narrator),
		addRow("Year", libPane.YearStr, incPane.YearStr),
		addRow("ASIN", lib.AudibleASIN, inc.AudibleASIN),
		addRow("Codec", libPane.CodecDisplay, incPane.CodecDisplay),
		addRow("Bitrate / Ch", libPane.AudioDisplay, incPane.AudioDisplay),
		addRow("Chapters", libPane.ChapterDisplay, incPane.ChapterDisplay),
		addRow("Duration", libPane.DurationDisplay, incDurDisplay),
		addRow("Total Size", libPane.SizeDisplay, incPane.SizeDisplay),
		addRow("Tracks", libPane.TrackSummary, incPane.TrackSummary),
		addRow("Shelf Folder", libPane.FolderDisplay, incPane.FolderDisplay),
		addRow("Path", lib.RelativePath, inc.RelativePath),
	}

	maxBitrate := max(32, s.effectiveConfig(r.Context()).Encoding.MaxBitrateKbps)
	defaultCopyTags := pipeline.HasValidCoreMetadata(lib.Author, lib.Title)
	defaultPreserve := inc.PreserveBitrate || (inc.BitrateKbps > 0 && inc.BitrateKbps > max(maxBitrate+8, lib.BitrateKbps+8))

	chips := buildShelfSuffixChips(inc, incPane.YearStr)

	s.renderTemplate(w, "duplicate_modal", duplicateModalVM{
		Incoming:               incPane,
		Library:                libPane,
		MatchReason:            reason,
		Rows:                   rows,
		MaxBitrateKbps:         maxBitrate,
		DefaultCopyLibraryTags: defaultCopyTags,
		DefaultPreserveBitrate: defaultPreserve,
		DefaultShelfSuffix:     inc.ShelfSuffix,
		SuffixChips:            chips,
	})
}

func (s *Server) handleResolveDuplicateUI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	if err := r.ParseForm(); err != nil {
		s.renderModalError(w, "Invalid duplicate resolution payload")
		return
	}
	preserve := r.FormValue("preserve_bitrate") == "true"
	msg, err := s.resolveDuplicate(r.Context(), forgeID, DuplicateResolveRequest{
		Action:          r.FormValue("action"),
		CopyLibraryTags: r.FormValue("copy_library_tags") == "true",
		PreserveBitrate: &preserve,
		ShelfSuffix:     r.FormValue("shelf_suffix"),
	})
	if err != nil {
		s.renderModalError(w, err.Error())
		return
	}
	trigPayload, _ := json.Marshal(map[string]any{
		"forgeBookSaved": map[string]string{
			"forgeId": forgeID,
			"tab":     "incoming",
		},
	})
	w.Header().Set("HX-Trigger", string(trigPayload))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w,
		`<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`,
		template.HTMLEscapeString(msg),
	)
}

func (s *Server) buildDuplicatePaneVM(ctx context.Context, b store.Book, isLibrary bool) duplicatePaneVM {
	series := b.Series
	if series != "" && b.SeriesIndex != "" {
		series = fmt.Sprintf("%s #%s", series, b.SeriesIndex)
	}
	yearStr := ""
	if b.Year != nil && *b.Year > 0 {
		yearStr = strconv.Itoa(*b.Year)
	}

	folderDisplay := ""
	if isLibrary {
		if dir := filepath.ToSlash(filepath.Dir(b.RelativePath)); dir != "." && dir != "" {
			folderDisplay = dir
		}
	} else if dir, ok := s.pipeline.RenderedBookShelfDir(b); ok {
		if rel, err := filepath.Rel(s.cfg.Paths.LibraryDir, dir); err == nil {
			folderDisplay = filepath.ToSlash(rel)
		} else {
			folderDisplay = dir
		}
	}

	exists := false
	totalBytes := b.FileSize
	trackSummary := "1 file"
	codecDisplay := strings.ToUpper(strings.TrimSpace(b.Format))
	chapterDisplay := "—"

	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if fullPath, err := s.resolveBookFilePath(b); err == nil {
		if info, statErr := os.Stat(fullPath); statErr == nil {
			exists = true
			if info.IsDir() {
				var sum int64
				var audioFiles []string
				if entries, rdErr := os.ReadDir(fullPath); rdErr == nil {
					for _, e := range entries {
						if e.IsDir() {
							continue
						}
						fullEntry := filepath.Join(fullPath, e.Name())
						if !pipeline.IsInProgress(fullEntry) && pipeline.IsAudioFile(fullEntry) {
							audioFiles = append(audioFiles, fullEntry)
						}
						if fi, fiErr := e.Info(); fiErr == nil {
							sum += fi.Size()
						}
					}
				}
				sort.Slice(audioFiles, func(i, j int) bool {
					return pipeline.NaturalLess(audioFiles[i], audioFiles[j])
				})
				if sum > 0 {
					totalBytes = sum
				}
				trackSummary = fmt.Sprintf("Folder (%d audio tracks)", len(audioFiles))
				if len(audioFiles) > 0 {
					if probed, pErr := media.Probe(probeCtx, audioFiles[0]); pErr == nil {
						if c := strings.TrimSpace(probed.Codec); c != "" {
							codecDisplay = strings.ToUpper(c)
						}
						if len(audioFiles) == 1 {
							chapterDisplay = formatChapterCount(probed.ChapterCount)
						}
					}
					if len(audioFiles) > 1 {
						chapterDisplay = fmt.Sprintf("%d chapters (from %d tracks)", len(audioFiles), len(audioFiles))
					}
				}
			} else {
				totalBytes = info.Size()
				trackSummary = "Single file"
				if probed, pErr := media.Probe(probeCtx, fullPath); pErr == nil {
					if c := strings.TrimSpace(probed.Codec); c != "" {
						codecDisplay = strings.ToUpper(c)
					}
					chapterDisplay = formatChapterCount(probed.ChapterCount)
				}
			}
		}
	} else {
		trackSummary = "Missing on disk"
	}

	return duplicatePaneVM{
		Book:            b,
		ShortID:         shortID(b.ForgeID),
		ExistsOnDisk:    exists,
		SizeDisplay:     formatBytes(totalBytes),
		TrackSummary:    trackSummary,
		CodecDisplay:    codecDisplay,
		ChapterDisplay:  chapterDisplay,
		FolderDisplay:   folderDisplay,
		AudioDisplay:    formatAudioStream(b.BitrateKbps, b.Channels),
		DurationDisplay: formatDuration(b.DurationSec),
		SeriesDisplay:   series,
		YearStr:         yearStr,
	}
}

func formatChapterCount(n int) string {
	switch n {
	case 0:
		return "0 chapters"
	case 1:
		return "1 chapter"
	default:
		return fmt.Sprintf("%d chapters", n)
	}
}

func formatDurationDelta(incSec, libSec float64) string {
	if incSec <= 0 || libSec <= 0 {
		return ""
	}
	diff := incSec - libSec
	if math.Abs(diff) < 30 {
		return ""
	}
	sign := "+"
	if diff < 0 {
		sign = "-"
		diff = -diff
	}
	return fmt.Sprintf("(%s%s)", sign, formatDuration(diff))
}

func buildShelfSuffixChips(inc store.Book, yearStr string) []string {
	var chips []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		formatted := pipeline.FormatShelfSuffix(raw)
		if formatted == "" {
			return
		}
		key := strings.ToLower(formatted)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		chips = append(chips, formatted)
	}
	if strings.TrimSpace(inc.Narrator) != "" {
		add(inc.Narrator)
	}
	if strings.TrimSpace(inc.Subtitle) != "" {
		add(inc.Subtitle)
	}
	if asin := strings.ToUpper(strings.TrimSpace(inc.AudibleASIN)); asin != "" {
		add("[" + asin + "]")
	}
	if yearStr != "" {
		add(yearStr)
	}
	add("Unabridged")
	add("GraphicAudio")
	return chips
}

func (s *Server) handleReviewPage(w http.ResponseWriter, r *http.Request) {
	items := s.queryProposalItems(r.Context(), 0)
	var selected *proposalDetailVM
	if len(items) > 0 {
		items[0].Active = true
		if det, err := s.loadProposalDetail(r.Context(), items[0].ID); err == nil {
			selected = &det
		}
	}
	s.renderTemplate(w, "layout", pageVM{
		Title:             "Review Inbox",
		ActiveTab:         "review",
		Counts:            s.loadNavCounts(r.Context()),
		Proposals:         items,
		ResolvedProposals: countResolvedProposalItems(items),
		SelectedProposal:  selected,
	})
}

func (s *Server) handleProposalListUI(w http.ResponseWriter, r *http.Request) {
	activeID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("active_id")), 10, 64)
	s.renderTemplate(w, "proposal_list", s.queryProposalItems(r.Context(), activeID))
}

func (s *Server) handleProposalDetailUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	det, err := s.loadProposalDetail(r.Context(), id)
	if err != nil {
		s.renderNotice(w, true, "Failed loading proposal: "+err.Error())
		return
	}
	s.renderTemplate(w, "proposal_detail", det)
}

func (s *Server) handleApproveProposalUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderNotice(w, true, "Invalid form submission")
		return
	}

	override := proposedMetadataFromForm(r)
	if _, err := s.approveProposalWithOverride(r.Context(), id, override); err != nil {
		s.renderNotice(w, true, "Approve failed: "+err.Error())
		return
	}
	items := s.queryProposalItems(r.Context(), id)
	var selected *proposalDetailVM
	if det, err := s.loadProposalDetail(r.Context(), id); err == nil {
		selected = &det
	}
	s.renderReviewWorkspaceUpdate(w, items, selected, s.loadNavCounts(r.Context()), fmt.Sprintf("Approved and applied proposal #%d", id))
}

func (s *Server) handleRejectProposalUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	svc := s.buildAIService(r.Context())
	if err := svc.RejectProposal(r.Context(), id); err != nil {
		s.renderNotice(w, true, "Reject failed: "+err.Error())
		return
	}
	items := s.queryProposalItems(r.Context(), id)
	var selected *proposalDetailVM
	if det, err := s.loadProposalDetail(r.Context(), id); err == nil {
		selected = &det
	}
	s.renderReviewWorkspaceUpdate(w, items, selected, s.loadNavCounts(r.Context()), fmt.Sprintf("Rejected proposal #%d", id))
}

func (s *Server) handleRevertProposalUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	opID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("op_id")), 10, 64)
	if err != nil || opID <= 0 {
		s.renderNotice(w, true, "Missing operation ID to revert")
		return
	}
	svc := s.buildAIService(r.Context())
	if _, err := svc.RevertProposal(r.Context(), id, opID); err != nil {
		s.renderNotice(w, true, "Revert failed: "+err.Error())
		return
	}
	items := s.queryProposalItems(r.Context(), id)
	var selected *proposalDetailVM
	if det, err := s.loadProposalDetail(r.Context(), id); err == nil {
		selected = &det
	}
	s.renderReviewWorkspaceUpdate(w, items, selected, s.loadNavCounts(r.Context()), fmt.Sprintf("Reverted proposal #%d", id))
}

func (s *Server) handleAcknowledgeProposalUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	_ = r.ParseForm()
	activeID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("active_id")), 10, 64)

	beforeItems := s.queryProposalItems(r.Context(), 0)
	prevIdx := -1
	for i, it := range beforeItems {
		if it.ID == id {
			prevIdx = i
			break
		}
	}

	if _, err := s.acknowledgeProposal(r.Context(), id); err != nil {
		s.renderNotice(w, true, "Acknowledge failed: "+err.Error())
		return
	}

	afterItems := s.queryProposalItems(r.Context(), 0)
	var nextActiveID int64
	if activeID > 0 && activeID != id {
		for _, it := range afterItems {
			if it.ID == activeID {
				nextActiveID = activeID
				break
			}
		}
	}
	if nextActiveID == 0 && len(afterItems) > 0 {
		idx := prevIdx
		if idx < 0 {
			idx = 0
		}
		if idx >= len(afterItems) {
			idx = len(afterItems) - 1
		}
		nextActiveID = afterItems[idx].ID
	}

	var selected *proposalDetailVM
	if nextActiveID > 0 {
		for i := range afterItems {
			if afterItems[i].ID == nextActiveID {
				afterItems[i].Active = true
				break
			}
		}
		if det, detErr := s.loadProposalDetail(r.Context(), nextActiveID); detErr == nil {
			selected = &det
		}
	}

	s.renderReviewWorkspaceUpdate(w, afterItems, selected, s.loadNavCounts(r.Context()), fmt.Sprintf("Acknowledged proposal #%d", id))
}

func (s *Server) handleAcknowledgeResolvedProposalsUI(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	activeID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("active_id")), 10, 64)

	cleared, err := s.acknowledgeResolvedProposals(r.Context())
	if err != nil {
		s.renderNotice(w, true, "Clear resolved failed: "+err.Error())
		return
	}

	afterItems := s.queryProposalItems(r.Context(), 0)
	var nextActiveID int64
	if activeID > 0 {
		for _, it := range afterItems {
			if it.ID == activeID {
				nextActiveID = activeID
				break
			}
		}
	}
	if nextActiveID == 0 && len(afterItems) > 0 {
		nextActiveID = afterItems[0].ID
	}

	var selected *proposalDetailVM
	if nextActiveID > 0 {
		for i := range afterItems {
			if afterItems[i].ID == nextActiveID {
				afterItems[i].Active = true
				break
			}
		}
		if det, detErr := s.loadProposalDetail(r.Context(), nextActiveID); detErr == nil {
			selected = &det
		}
	}

	msg := "No resolved proposals to clear"
	if cleared == 1 {
		msg = "Cleared 1 resolved proposal from inbox"
	} else if cleared > 1 {
		msg = fmt.Sprintf("Cleared %d resolved proposals from inbox", cleared)
	}
	s.renderReviewWorkspaceUpdate(w, afterItems, selected, s.loadNavCounts(r.Context()), msg)
}

func (s *Server) renderReviewWorkspaceUpdate(w http.ResponseWriter, items []proposalItemVM, selected *proposalDetailVM, counts navCounts, toastMsg string) {
	var out bytes.Buffer
	if selected != nil {
		if err := s.templates.ExecuteTemplate(&out, "proposal_detail", selected); err != nil {
			s.logger.Error("template render failed", "template", "proposal_detail", "err", err)
			http.Error(w, "template error", http.StatusInternalServerError)
			return
		}
	} else {
		out.WriteString(`<input type="hidden" id="active-proposal-id" name="active_id" value="">`)
		out.WriteString(`<div class="empty-state">Select a proposal on the left to inspect its diff and approve, edit, reject, or revert.</div>`)
	}

	out.WriteString(`<aside id="proposal-list" hx-swap-oob="innerHTML">`)
	if err := s.templates.ExecuteTemplate(&out, "proposal_list", items); err != nil {
		s.logger.Error("template render failed", "template", "proposal_list", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	out.WriteString(`</aside>`)

	out.WriteString(`<div id="review-toolbar-actions" class="toolbar-group" hx-swap-oob="innerHTML">`)
	if err := s.templates.ExecuteTemplate(&out, "review_toolbar_actions", countResolvedProposalItems(items)); err != nil {
		s.logger.Error("template render failed", "template", "review_toolbar_actions", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	out.WriteString(`</div>`)

	writeNavPillsOOB(&out, counts)

	if toastMsg != "" {
		fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice notice-ok">%s</div></div>`, template.HTMLEscapeString(toastMsg))
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleNavCountsUI(w http.ResponseWriter, r *http.Request) {
	var out bytes.Buffer
	writeNavPillsOOB(&out, s.loadNavCounts(r.Context()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func writeNavPillsOOB(out *bytes.Buffer, counts navCounts) {
	fmt.Fprintf(out, `<span id="nav-pill-incoming" class="pill" hx-swap-oob="outerHTML">%d</span>`, counts.IncomingBooks)
	fmt.Fprintf(out, `<span id="nav-pill-library" class="pill" hx-swap-oob="outerHTML">%d</span>`, counts.LibraryBooks)
	if counts.PendingProposals > 0 {
		fmt.Fprintf(out, `<span id="nav-pill-review" class="pill pill-warn" hx-swap-oob="outerHTML">%d</span>`, counts.PendingProposals)
	} else {
		out.WriteString(`<span id="nav-pill-review" class="pill" hx-swap-oob="outerHTML">0</span>`)
	}
	if counts.ActiveJobs > 0 {
		tip := fmt.Sprintf("%d active (%d running, %d queued) - click for Jobs & History", counts.ActiveJobs, counts.RunningJobs, counts.QueuedJobs)
		fmt.Fprintf(out,
			`<span id="nav-pill-jobs" class="jobs-pill is-active" title="%s" hx-swap-oob="outerHTML"><span class="jobs-dot is-pulsing" aria-hidden="true"></span><span class="jobs-label">Jobs</span><span class="pill pill-ok">%d active</span></span>`,
			template.HTMLEscapeString(tip),
			counts.ActiveJobs,
		)
	} else {
		out.WriteString(`<span id="nav-pill-jobs" class="jobs-pill is-idle" title="Job queue idle - click for Jobs &amp; History" hx-swap-oob="outerHTML"><span class="jobs-dot" aria-hidden="true"></span><span class="jobs-label">Jobs</span><span class="jobs-idle-tag">Idle</span></span>`)
	}
	fmt.Fprintf(out, `<span id="nav-pill-archive" class="pill" hx-swap-oob="outerHTML">%d</span>`, counts.HoldingItems)
}

func countResolvedProposalItems(items []proposalItemVM) int {
	n := 0
	for _, it := range items {
		if it.Status != string(store.ProposalPending) {
			n++
		}
	}
	return n
}

func (s *Server) handleJobsPage(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "layout", pageVM{
		Title:      "Jobs & History",
		ActiveTab:  "jobs",
		Counts:     s.loadNavCounts(r.Context()),
		Jobs:       s.queryJobRows(r.Context()),
		Operations: s.queryOperationRows(r.Context()),
	})
}

func (s *Server) handleJobsTableUI(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "jobs_rows", s.queryJobRows(r.Context()))
}

func (s *Server) handleCancelJobUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	if s.runner.Cancel(id) {
		s.renderNotice(w, false, fmt.Sprintf("Cancellation requested for job #%d", id))
		return
	}
	s.renderNotice(w, true, fmt.Sprintf("Job #%d is not currently active", id))
}

func (s *Server) handleOperationsTableUI(w http.ResponseWriter, r *http.Request) {
	s.renderTemplate(w, "operations_rows", s.queryOperationRows(r.Context()))
}

func (s *Server) handleRevertOperationUI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		s.renderNotice(w, true, err.Error())
		return
	}
	if _, err := s.revertOperationAndPublish(r.Context(), id); err != nil {
		s.renderNotice(w, true, "Revert failed: "+err.Error())
		return
	}
	s.renderTemplate(w, "operations_rows", s.queryOperationRows(r.Context()))
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	svc := s.buildAIService(r.Context())
	activePrompt, _ := svc.ActivePrompt(r.Context())
	history, _ := s.store.ListPromptRevisions(r.Context(), ai.PromptPurposeMetadataCleanup)
	s.renderTemplate(w, "layout", pageVM{
		Title:         "Settings",
		ActiveTab:     "settings",
		Counts:        s.loadNavCounts(r.Context()),
		Settings:      s.currentSettingsResponse(r.Context()),
		Prompt:        activePrompt,
		PromptHistory: history,
	})
}

func (s *Server) handleSaveSettingsUI(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderNotice(w, true, "Invalid form payload")
		return
	}
	threshold, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue("auto_apply_threshold")), 64)
	if err != nil {
		threshold = 0.90
	}
	updated, err := s.saveSettings(r.Context(), SettingsUpdateRequest{
		Enabled:            r.FormValue("enabled") == "true",
		ActiveProvider:     r.FormValue("active_provider"),
		FallbackProvider:   r.FormValue("fallback_provider"),
		AutoApplyThreshold: threshold,
		LocalBaseURL:       r.FormValue("local_base_url"),
		LocalModel:         r.FormValue("local_model"),
		LocalAPIKey:        r.FormValue("local_api_key"),
		GeminiBaseURL:      r.FormValue("gemini_base_url"),
		GeminiModel:        r.FormValue("gemini_model"),
		GeminiAPIKey:       r.FormValue("gemini_api_key"),
	})
	if err != nil {
		s.renderNotice(w, true, "Failed to save settings: "+err.Error())
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("AI settings saved (provider=%s, threshold=%.2f, secrets=%s)", updated.ActiveProvider, updated.AutoApplyThreshold, updated.SecretBackend))
}

func (s *Server) handleClearKeyUI(w http.ResponseWriter, r *http.Request) {
	prov := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("provider")))
	var keyName string
	switch prov {
	case config.ProviderLocal:
		keyName = secrets.KeyLocalAI
	case config.ProviderGemini:
		keyName = secrets.KeyGeminiAI
	default:
		s.renderNotice(w, true, "Unknown provider")
		return
	}
	if err := s.secrets.Delete(keyName); err != nil {
		s.renderNotice(w, true, "Failed clearing key: "+err.Error())
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Cleared saved %s API key", prov))
}

func (s *Server) handleFetchModelsUI(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	prov := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("provider")))
	var baseURL, apiKey, currentModel string
	if prov == config.ProviderLocal {
		baseURL = r.FormValue("local_base_url")
		apiKey = r.FormValue("local_api_key")
		currentModel = r.FormValue("local_model")
	} else {
		baseURL = r.FormValue("gemini_base_url")
		apiKey = r.FormValue("gemini_api_key")
		currentModel = r.FormValue("gemini_model")
	}

	models, err := s.listProviderModels(r.Context(), prov, baseURL, apiKey)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		_, _ = fmt.Fprintf(w, `<option value="%s">%s (fetch error: %s)</option>`,
			template.HTMLEscapeString(currentModel),
			template.HTMLEscapeString(currentModel),
			template.HTMLEscapeString(err.Error()),
		)
		return
	}
	if len(models) == 0 {
		_, _ = fmt.Fprint(w, `<option value="">(no models returned)</option>`)
		return
	}
	for _, m := range models {
		selected := ""
		if m.ID == currentModel {
			selected = " selected"
		}
		_, _ = fmt.Fprintf(w, `<option value="%s"%s>%s</option>`,
			template.HTMLEscapeString(m.ID),
			selected,
			template.HTMLEscapeString(m.DisplayName),
		)
	}
}

func (s *Server) handleSavePromptUI(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderNotice(w, true, "Invalid prompt form")
		return
	}
	svc := s.buildAIService(r.Context())
	rev, created, err := svc.SavePrompt(r.Context(), r.FormValue("prompt_text"))
	if err != nil {
		s.renderNotice(w, true, "Prompt save failed: "+err.Error())
		return
	}
	if !created {
		s.renderNotice(w, false, fmt.Sprintf("Prompt unchanged (active: %s)", rev.Label()))
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Saved new prompt revision %s", rev.Label()))
}

func (s *Server) handleScanActionUI(w http.ResponseWriter, r *http.Request) {
	job, err := s.enqueueScan(r.Context())
	if err != nil {
		s.renderNotice(w, true, "Scan enqueue failed: "+err.Error())
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Queued incoming scan job #%d", job.ID))
}

func (s *Server) handleRunActionUI(w http.ResponseWriter, r *http.Request) {
	job, err := s.enqueuePipelineRun(r.Context(), false, true)
	if err != nil {
		s.renderNotice(w, true, "Pipeline run failed: "+err.Error())
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Queued pipeline run job #%d (ready incoming books)", job.ID))
}

func (s *Server) handleLibrarySyncActionUI(w http.ResponseWriter, r *http.Request) {
	job, err := s.enqueueLibrarySync(r.Context())
	if err != nil {
		s.renderNotice(w, true, "Library sync failed: "+err.Error())
		return
	}
	s.renderNotice(w, false, fmt.Sprintf("Queued library import/sync job #%d", job.ID))
}

// --- ViewModel builders ---

func normalizeSearchField(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "author":
		return "author"
	case "title":
		return "title"
	case "subtitle":
		return "subtitle"
	case "series":
		return "series"
	case "narrator":
		return "narrator"
	case "asin", "audible_asin":
		return "asin"
	case "path", "relative_path", "filename":
		return "path"
	case "id", "forge_id":
		return "id"
	default:
		return ""
	}
}

func parsePageParam(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("page"))
	if raw == "" {
		return 1
	}
	p, err := strconv.Atoi(raw)
	if err != nil || p < 1 {
		return 1
	}
	return p
}

func buildPagerVM(requestedPage, pageSize, matched, totalAll int, filtered bool, unitSingular, unitPlural, extraNote string) (pagerVM, int) {
	if pageSize <= 0 {
		pageSize = defaultTablePageSize
	}
	totalPages := max(1, (matched+pageSize-1)/pageSize)
	page := min(max(1, requestedPage), totalPages)
	offset := (page - 1) * pageSize

	var startItem, endItem int
	if matched > 0 {
		startItem = offset + 1
		endItem = min(matched, offset+pageSize)
	}

	note := ""
	if strings.TrimSpace(extraNote) != "" {
		note = " (" + strings.TrimSpace(extraNote) + ")"
	}

	var summary string
	switch {
	case totalAll == 0:
		summary = fmt.Sprintf("0 %s", unitPlural)
	case matched == 0:
		summary = fmt.Sprintf("0 of %d %s match%s", totalAll, unitPlural, note)
	case totalPages > 1:
		if filtered {
			summary = fmt.Sprintf("Showing %d-%d of %d matches (%d total)%s", startItem, endItem, matched, totalAll, note)
		} else {
			summary = fmt.Sprintf("Showing %d-%d of %d %s%s", startItem, endItem, totalAll, unitPlural, note)
		}
	default:
		if filtered {
			summary = fmt.Sprintf("Showing %d of %d %s%s", matched, totalAll, unitPlural, note)
		} else if totalAll == 1 {
			summary = fmt.Sprintf("1 %s%s", unitSingular, note)
		} else {
			summary = fmt.Sprintf("%d %s%s", totalAll, unitPlural, note)
		}
	}

	return pagerVM{
		Page:        page,
		PageSize:    pageSize,
		TotalPages:  totalPages,
		StartItem:   startItem,
		EndItem:     endItem,
		Matched:     matched,
		TotalAll:    totalAll,
		Filtered:    filtered,
		HasPrev:     page > 1,
		HasNext:     page < totalPages,
		PrevPage:    max(1, page-1),
		NextPage:    min(totalPages, page+1),
		SummaryText: summary,
	}, offset
}

func (s *Server) writeTablePagerOOB(out *bytes.Buffer, pager pagerVM) {
	out.WriteString(`<div id="table-pager" class="pager-group" hx-swap-oob="innerHTML">`)
	_ = s.templates.ExecuteTemplate(out, "table_pager", pager)
	out.WriteString(`</div>`)
	fmt.Fprintf(out, `<input id="book-page" type="hidden" name="page" value="%d" hx-swap-oob="outerHTML">`, pager.Page)
}

func (s *Server) queryIncomingRows(ctx context.Context, search, searchField, statusFilter, sortBy, sortDir string, requestedPage, totalAll int) ([]bookRowVM, pagerVM) {
	filter := store.BookFilter{
		Dispositions: []store.Disposition{
			store.DispositionIncoming,
			store.DispositionPendingReview,
			store.DispositionQuarantined,
		},
		Search:      search,
		SearchField: searchField,
		SortBy:      sortBy,
		SortDir:     sortDir,
	}
	filtered := strings.TrimSpace(search) != "" || strings.TrimSpace(statusFilter) != ""
	pendingMap, _ := s.store.PendingProposalBookIDs(ctx)
	overrideMap, _ := s.store.IncomingTrackOverrideBookIDs(ctx)
	threshold := s.effectiveConfig(ctx).AI.AutoApplyThreshold

	// Fast SQL pagination path when no Go-computed status filter or status sort is active.
	if statusFilter == "" && !strings.EqualFold(sortBy, "status") {
		matchedCount, _ := s.store.CountBooks(ctx, filter)
		pager, offset := buildPagerVM(requestedPage, defaultTablePageSize, matchedCount, totalAll, filtered, "book", "books", "")
		filter.Limit = defaultTablePageSize
		filter.Offset = offset

		books, err := s.store.ListBooks(ctx, filter)
		if err != nil {
			return nil, pager
		}
		rows := make([]bookRowVM, 0, len(books))
		for _, b := range books {
			_, hasPending := pendingMap[b.ForgeID]
			inStatus := pipeline.IncomingStatus(b, threshold, hasPending)
			rows = append(rows, buildBookRowVM(b, inStatus, hasPending, false))
		}
		s.populateIncomingFolderMeta(books, rows, overrideMap)
		return rows, pager
	}

	// Go-computed status filter or status sort path: filter/sort all matches, then slice exact page.
	books, err := s.store.ListBooks(ctx, filter)
	if err != nil {
		pager, _ := buildPagerVM(requestedPage, defaultTablePageSize, 0, totalAll, filtered, "book", "books", "")
		return nil, pager
	}

	bookByID := make(map[string]store.Book, len(books))
	allRows := make([]bookRowVM, 0, len(books))
	for _, b := range books {
		_, hasPending := pendingMap[b.ForgeID]
		inStatus := pipeline.IncomingStatus(b, threshold, hasPending)
		if statusFilter != "" && inStatus != statusFilter {
			continue
		}
		bookByID[b.ForgeID] = b
		allRows = append(allRows, buildBookRowVM(b, inStatus, hasPending, false))
	}

	if strings.EqualFold(sortBy, "status") {
		desc := strings.EqualFold(sortDir, "desc")
		sort.SliceStable(allRows, func(i, j int) bool {
			if allRows[i].StatusLabel == allRows[j].StatusLabel {
				if cmp := store.CompareIgnoreArticleBlanksLast(allRows[i].Title, allRows[j].Title, false); cmp != 0 {
					return cmp < 0
				}
				return allRows[i].ForgeID < allRows[j].ForgeID
			}
			if desc {
				return allRows[i].StatusLabel > allRows[j].StatusLabel
			}
			return allRows[i].StatusLabel < allRows[j].StatusLabel
		})
	}

	pager, offset := buildPagerVM(requestedPage, defaultTablePageSize, len(allRows), totalAll, filtered, "book", "books", "")
	start := min(offset, len(allRows))
	end := min(offset+defaultTablePageSize, len(allRows))
	pageRows := allRows[start:end]
	pageBooks := make([]store.Book, len(pageRows))
	for i, r := range pageRows {
		pageBooks[i] = bookByID[r.ForgeID]
	}
	s.populateIncomingFolderMeta(pageBooks, pageRows, overrideMap)
	return pageRows, pager
}

func (s *Server) populateIncomingFolderMeta(books []store.Book, rows []bookRowVM, overrideMap map[string]bool) {
	for i := range rows {
		if i >= len(books) {
			break
		}
		fullPath, err := s.resolveBookFilePath(books[i])
		if err != nil {
			continue
		}
		info, err := os.Stat(fullPath)
		if err != nil || !info.IsDir() {
			continue
		}
		_, relPaths, err := pipeline.ListFolderAudioFiles(fullPath)
		if err != nil || len(relPaths) <= 1 {
			continue
		}
		rows[i].TrackCount = len(relPaths)
		rows[i].IsMultiTrackFolder = true
		rows[i].HasTrackOverrides = overrideMap[rows[i].ForgeID]
	}
}

func (s *Server) queryLibraryRows(ctx context.Context, search, searchField, disp, sortBy, sortDir string, requestedPage, totalAll int) ([]bookRowVM, pagerVM) {
	filter := store.BookFilter{
		Search:      search,
		SearchField: searchField,
		SortBy:      sortBy,
		SortDir:     sortDir,
	}
	switch disp {
	case "missing_asin":
		filter.Dispositions = []store.Disposition{store.DispositionShelved, store.DispositionMissing}
		filter.MissingASIN = true
	case "duplicates":
		filter.Disposition = store.DispositionShelved
		filter.DuplicatesOnly = true
		if strings.TrimSpace(filter.SortBy) == "" {
			// Group duplicate pairs right next to each other by default.
			filter.SortBy = "author"
			filter.SortDir = "asc"
		}
	case "":
		filter.Dispositions = []store.Disposition{store.DispositionShelved, store.DispositionMissing}
	default:
		filter.Disposition = store.Disposition(disp)
	}

	matchedCount, _ := s.store.CountBooks(ctx, filter)
	filtered := strings.TrimSpace(search) != "" || strings.TrimSpace(disp) != ""
	pager, offset := buildPagerVM(requestedPage, defaultTablePageSize, matchedCount, totalAll, filtered, "book", "books", "")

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
		rows = append(rows, buildBookRowVM(b, string(b.Disposition), hasPending, true))
	}
	return rows, pager
}

func normalizeSortDir(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "desc") {
		return "desc"
	}
	return "asc"
}

func buildBookRowVM(b store.Book, status string, hasPending bool, isLibrary bool) bookRowVM {
	series := b.Series
	if series != "" && b.SeriesIndex != "" {
		series = fmt.Sprintf("%s #%s", series, b.SeriesIndex)
	}
	canReady := pipeline.HasValidCoreMetadata(b.Author, b.Title)
	readyTip := "Toggle inclusion in next pipeline run"
	if !canReady {
		readyTip = "Cannot mark ready: Author and Title are both required"
	} else if !isLibrary && strings.TrimSpace(b.DuplicateOf) != "" {
		canReady = false
		readyTip = "Cannot mark ready: click Duplicate to replace or disambiguate first"
	} else if b.IncludeInRun {
		readyTip = "Included in next run (click to exclude)"
	}

	confText := ""
	if b.MatchConfidence != nil {
		confText = fmt.Sprintf("%.0f%%", *b.MatchConfidence*100)
	}

	audioDisp := formatAudioStream(b.BitrateKbps, b.Channels)
	if !isLibrary && b.PreserveBitrate && audioDisp != "" {
		audioDisp += " · keep"
	}

	label, cls := statusBadgeMeta(status)
	return bookRowVM{
		ForgeID:         b.ForgeID,
		ShortID:         shortID(b.ForgeID),
		Disposition:     string(b.Disposition),
		IncomingStatus:  status,
		StatusLabel:     label,
		StatusClass:     cls,
		Author:          b.Author,
		Title:           b.Title,
		FilenameHint:    filepath.Base(b.RelativePath),
		SeriesDisplay:   series,
		Format:          b.Format,
		AudioDisplay:    audioDisp,
		DurationDisplay: formatDuration(b.DurationSec),
		AudibleASIN:     b.AudibleASIN,
		IncludeInRun:    b.IncludeInRun,
		CanMarkReady:    canReady,
		ReadyTooltip:    readyTip,
		HasPendingProp:  hasPending,
		RuntimeWarning:  b.RuntimeWarning,
		ConfidenceText:  confText,
		TagStamped:      b.TagStamped,
		IsLibrary:       isLibrary,
		DuplicateOf:     b.DuplicateOf,
		IsDuplicate:     strings.TrimSpace(b.DuplicateOf) != "",
		PreserveBitrate: b.PreserveBitrate,
		ShelfSuffix:     b.ShelfSuffix,
	}
}

func statusBadgeMeta(status string) (label string, cssClass string) {
	switch status {
	case "ready":
		return "ready", "badge-done"
	case "duplicate":
		return "duplicate", "badge-duplicate"
	case "needs_metadata":
		return "needs metadata", "badge-failed"
	case "runtime_mismatch":
		return "runtime mismatch", "badge-pending"
	case "pending_review":
		return "pending review", "badge-pending"
	case "unmatched":
		return "unmatched", "badge-incoming"
	case "quarantined":
		return "quarantined", "badge-quarantined"
	case "missing":
		return "missing", "badge-failed"
	case "shelved":
		return "shelved", "badge-shelved"
	default:
		return status, "badge-" + status
	}
}

func (s *Server) queryProposalItems(ctx context.Context, activeID int64) []proposalItemVM {
	all, err := s.store.ListProposals(ctx, store.ProposalFilter{UnacknowledgedOnly: true, Limit: 100})
	if err != nil {
		return nil
	}
	items := make([]proposalItemVM, 0, len(all))
	for _, p := range all {
		title := shortID(p.ForgeID)
		if book, err := s.store.GetBook(ctx, p.ForgeID); err == nil && book.Title != "" {
			title = book.Title
		}
		items = append(items, proposalItemVM{
			ID:              p.ID,
			ForgeID:         p.ForgeID,
			BookTitle:       title,
			Status:          string(p.Status),
			Provider:        p.Provider,
			Model:           p.Model,
			ConfidencePct:   p.Confidence * 100.0,
			ConfidenceClass: confidenceClass(p.Confidence),
			DiffSummary:     p.DiffSummary,
			Active:          p.ID == activeID,
		})
	}
	return items
}

func (s *Server) loadProposalDetail(ctx context.Context, id int64) (proposalDetailVM, error) {
	prop, err := s.store.GetProposal(ctx, id)
	if err != nil {
		return proposalDetailVM{}, err
	}
	book, _ := s.store.GetBook(ctx, prop.ForgeID)

	var parsed ai.CleanProposal
	_ = json.Unmarshal([]byte(prop.ProposedJSON), &parsed)

	strVal := func(p *string, fallback string) (string, bool) {
		if p == nil {
			return fallback, false
		}
		return *p, strings.TrimSpace(*p) != strings.TrimSpace(fallback)
	}

	curYear := ""
	if book.Year != nil && *book.Year > 0 {
		curYear = strconv.Itoa(*book.Year)
	}
	propYear := curYear
	yearChanged := false
	if parsed.Changes.Year != nil {
		if *parsed.Changes.Year > 0 {
			propYear = strconv.Itoa(*parsed.Changes.Year)
		} else {
			propYear = ""
		}
		yearChanged = propYear != curYear
	}

	addField := func(key, label, cur string, next *string) proposalFieldVM {
		pv, ch := strVal(next, cur)
		return proposalFieldVM{Key: key, Label: label, Current: cur, Proposed: pv, Changed: ch}
	}

	fields := []proposalFieldVM{
		addField("author", "Author", book.Author, parsed.Changes.Author),
		addField("title", "Title", book.Title, parsed.Changes.Title),
		addField("album", "Album", book.Title, parsed.Changes.Album),
		addField("subtitle", "Subtitle", book.Subtitle, parsed.Changes.Subtitle),
		addField("series", "Series", book.Series, parsed.Changes.Series),
		addField("series_index", "Series #", book.SeriesIndex, parsed.Changes.SeriesIndex),
		addField("narrator", "Narrator", book.Narrator, parsed.Changes.Narrator),
		{Key: "year", Label: "Year", Current: curYear, Proposed: propYear, Changed: yearChanged},
		addField("audible_asin", "Audible ASIN", book.AudibleASIN, parsed.Changes.AudibleASIN),
		addField("genre", "Genre", book.Genre, parsed.Changes.Genre),
		addField("publisher", "Publisher", book.Publisher, parsed.Changes.Publisher),
		addField("language", "Language", book.Language, parsed.Changes.Language),
		addField("comment", "Description / Comment", book.Comment, parsed.Changes.Comment),
	}

	var opID int64
	if prop.Status == store.ProposalAutoApplied || prop.Status == store.ProposalApproved {
		if ops, err := s.store.ListOperationsByBook(ctx, prop.ForgeID, 20); err == nil {
			for _, op := range ops {
				if op.Operation == store.OperationAIApply && op.RevertedAt == nil {
					opID = op.ID
					break
				}
			}
		}
	}

	title := book.Title
	if title == "" {
		title = shortID(prop.ForgeID)
	}
	return proposalDetailVM{
		ID:              prop.ID,
		ForgeID:         prop.ForgeID,
		ShortForgeID:    shortID(prop.ForgeID),
		BookTitle:       title,
		Status:          string(prop.Status),
		Provider:        prop.Provider,
		Model:           prop.Model,
		PromptVersion:   prop.PromptVersion,
		Reasoning:       parsed.Reasoning,
		ConfidencePct:   prop.Confidence * 100.0,
		ConfidenceClass: confidenceClass(prop.Confidence),
		Fields:          fields,
		CanRevert:       (prop.Status == store.ProposalAutoApplied || prop.Status == store.ProposalApproved) && opID > 0,
		OperationID:     opID,
	}, nil
}

func (s *Server) queryJobRows(ctx context.Context) []jobRowVM {
	list, err := s.store.ListJobs(ctx, store.JobFilter{Limit: 100})
	if err != nil {
		return nil
	}
	rows := make([]jobRowVM, 0, len(list))
	for _, j := range list {
		fullBook := ""
		shortBook := "—"
		if j.ForgeID != nil {
			fullBook = *j.ForgeID
			shortBook = shortID(*j.ForgeID)
		}
		var (
			jobNote  string
			hasBookP bool
			bookPct  float64
			bookLbl  string
		)
		if j.Status == store.JobStatusRunning && s.runner != nil {
			if item, ok := s.runner.ItemProgress(j.ID); ok && item.BookTotal > 0 {
				hasBookP = true
				bookPct = item.Percent
				bookLbl = item.BookTitle
				jobNote = fmt.Sprintf("(%d/%d)", item.BookIndex, item.BookTotal)
				if fullBook == "" && item.ForgeID != "" {
					fullBook = item.ForgeID
					shortBook = shortID(item.ForgeID)
				}
			}
		}
		errText := ""
		if j.Error != nil {
			errText = *j.Error
		}
		started := "—"
		if j.StartedAt != nil {
			started = j.StartedAt.UTC().Format("2006-01-02 15:04:05")
		}
		ended := "—"
		if j.FinishedAt != nil {
			ended = j.FinishedAt.UTC().Format("2006-01-02 15:04:05")
		}
		duration := "—"
		switch {
		case j.StartedAt != nil && j.FinishedAt != nil:
			duration = formatJobDuration(j.FinishedAt.Sub(*j.StartedAt))
		case j.StartedAt != nil && j.Status == store.JobStatusRunning:
			duration = formatJobDuration(time.Since(*j.StartedAt))
		}
		rows = append(rows, jobRowVM{
			ID:              j.ID,
			Type:            string(j.Type),
			Status:          string(j.Status),
			ForgeID:         fullBook,
			ShortForgeID:    shortBook,
			ProgressPct:     j.ProgressPct,
			JobProgressNote: jobNote,
			HasBookProgress: hasBookP,
			BookProgressPct: bookPct,
			BookLabel:       bookLbl,
			ErrorText:       errText,
			StartedDisplay:  started,
			EndedDisplay:    ended,
			DurationDisplay: duration,
		})
	}
	return rows
}

func (s *Server) queryOperationRows(ctx context.Context) []operationRowVM {
	list, err := s.store.ListRecentOperations(ctx, 100)
	if err != nil {
		return nil
	}
	rows := make([]operationRowVM, 0, len(list))
	for _, op := range list {
		modelDisp := op.ModelName
		if op.Confidence != nil {
			if modelDisp != "" {
				modelDisp = fmt.Sprintf("%s (%.0f%%)", modelDisp, *op.Confidence*100.0)
			} else {
				modelDisp = fmt.Sprintf("%.0f%%", *op.Confidence*100.0)
			}
		}
		if modelDisp == "" {
			modelDisp = "—"
		}
		failed := op.Operation == store.OperationNormalizeFailed
		errText := ""
		canRevert := op.RevertedAt == nil && !failed && op.Operation != store.OperationRevert
		if failed {
			var failSnap pipeline.NormalizeFailureSnapshot
			if err := json.Unmarshal([]byte(op.AfterJSON), &failSnap); err == nil {
				errText = failSnap.Error
			}
		} else if op.Operation == store.OperationDuplicateResolve {
			var dupSnap pipeline.DuplicateResolveSnapshot
			if err := json.Unmarshal([]byte(op.AfterJSON), &dupSnap); err == nil && dupSnap.Deleted {
				canRevert = false
			}
		}
		rows = append(rows, operationRowVM{
			ID:             op.ID,
			CreatedDisplay: op.CreatedAt.UTC().Format("2006-01-02 15:04:05"),
			ForgeID:        op.ForgeID,
			ShortForgeID:   shortID(op.ForgeID),
			Operation:      string(op.Operation),
			Source:         string(op.Source),
			ModelDisplay:   modelDisp,
			Reverted:       op.RevertedAt != nil,
			Failed:         failed,
			CanRevert:      canRevert,
			ErrorText:      errText,
		})
	}
	return rows
}

func proposedMetadataFromForm(r *http.Request) *ai.ProposedMetadata {
	optStr := func(key string) *string {
		if !r.Form.Has(key) {
			return nil
		}
		v := strings.TrimSpace(r.FormValue(key))
		if v == "" {
			return nil
		}
		return &v
	}
	meta := &ai.ProposedMetadata{
		Author:      optStr("author"),
		Title:       optStr("title"),
		Album:       optStr("album"),
		Subtitle:    optStr("subtitle"),
		Series:      optStr("series"),
		SeriesIndex: optStr("series_index"),
		Narrator:    optStr("narrator"),
		Genre:       optStr("genre"),
		Publisher:   optStr("publisher"),
		Language:    optStr("language"),
		AudibleASIN: optStr("audible_asin"),
		Comment:     optStr("comment"),
	}
	if rawYear := strings.TrimSpace(r.FormValue("year")); rawYear != "" {
		if y, err := strconv.Atoi(rawYear); err == nil && y >= 1800 && y <= 2100 {
			meta.Year = &y
		}
	}
	return meta
}

func shortID(id string) string {
	return identity.ShortID(id)
}

func bookDisplayName(b store.Book) string {
	if t := strings.TrimSpace(b.Title); t != "" {
		return t
	}
	if p := strings.TrimSpace(b.RelativePath); p != "" {
		return filepath.Base(p)
	}
	return shortID(b.ForgeID)
}

func confidenceClass(c float64) string {
	switch {
	case c >= 0.90:
		return "conf-high"
	case c >= 0.70:
		return "conf-mid"
	default:
		return "conf-low"
	}
}

func formatDuration(sec float64) string {
	if sec <= 0 {
		return "—"
	}
	total := int(sec)
	h := total / 3600
	m := (total % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm%02ds", m, total%60)
}

func formatJobDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return "<1s"
	}
	total := int(d.Round(time.Second) / time.Second)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatAudioStream(bitrateKbps, channels int) string {
	if bitrateKbps <= 0 && channels <= 0 {
		return "—"
	}
	if bitrateKbps > 0 && channels > 0 {
		return fmt.Sprintf("%d/%d", bitrateKbps, channels)
	}
	if bitrateKbps > 0 {
		return fmt.Sprintf("%d/—", bitrateKbps)
	}
	return fmt.Sprintf("—/%d", channels)
}

func formatBytes(n int64) string {
	if n <= 0 {
		return "—"
	}
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
	)
	f := float64(n)
	switch {
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.0f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
