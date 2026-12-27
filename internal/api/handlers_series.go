package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

const seriesPageSize = 250

type seriesChipVM struct {
	Key     string
	Label   string
	Count   int
	Tooltip string
	Active  bool
}

type seriesBookRowVM struct {
	IsMissing         bool
	MissingNumber     int
	MissingLabel      string
	ForgeID           string
	ShortID           string
	SeqDisplay        string
	SeqClass          string
	SeqTooltip        string
	Title             string
	Subtitle          string
	Author            string
	ShowAuthor        bool
	Narrator          string
	FormatCodec       string
	AudioDisplay      string
	DurationDisplay   string
	HasCover          bool
	IsDramatized      bool
	FromTitleFallback bool
}

type seriesDetailVM struct {
	SeriesKey          string
	SeriesURLKey       string
	DisplayName        string
	IncludeNovellas    bool
	HiddenNovellaCount int
	Items              []seriesBookRowVM
}

type seriesRowVM struct {
	SeriesKey       string
	SeriesURLKey    string
	SeriesDOMID     string
	DisplayName     string
	AuthorDisplay   string
	OwnedCount      int
	CoverageDisplay string
	StatusLabel     string
	StatusClass     string
	GapCount        int
	NovellaCount    int
	IsExpanded      bool
	ExpandedDetail  *seriesDetailVM
}

type librarySeriesVM struct {
	ActiveStatus    string // "all" | "has_gaps" | "complete"
	Search          string
	SortBy          string // "name" | "gaps" | "owned"
	IncludeNovellas bool
	OpenKeysRaw     string
	Counts          store.SeriesCounts
	Chips           []seriesChipVM
	Rows            []seriesRowVM
}

func normalizeSeriesStatusParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "has_gaps", "gaps":
		return "has_gaps"
	case "complete":
		return "complete"
	default:
		return "all"
	}
}

func normalizeSeriesSortParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "gaps":
		return "gaps"
	case "owned":
		return "owned"
	default:
		return "name"
	}
}

func parseNovellasParam(r *http.Request) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("novellas")))
	return v == "1" || v == "true" || v == "on" || v == "yes"
}

func parseOpenSeriesKeys(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	if strings.TrimSpace(raw) == "" {
		return out
	}
	for _, tok := range strings.Split(raw, "|") {
		if len(out) >= 20 {
			break
		}
		k := store.DecodeSeriesURLKey(tok)
		if k != "" {
			out[k] = struct{}{}
		}
	}
	return out
}

func seriesDOMID(seriesKey string) string {
	sum := sha256.Sum256([]byte(seriesKey))
	return hex.EncodeToString(sum[:6])
}

func buildSeriesFilterChips(counts store.SeriesCounts, activeStatus string) []seriesChipVM {
	return []seriesChipVM{
		{
			Key:     "all",
			Label:   "All Series",
			Count:   counts.AllSeries,
			Tooltip: "All shelved series in your library (including complete, gapped, and unnumbered series)",
			Active:  activeStatus == "all",
		},
		{
			Key:     "has_gaps",
			Label:   "Has Gaps",
			Count:   counts.HasGaps,
			Tooltip: "Series missing one or more integer book slots in 1..max_owned",
			Active:  activeStatus == "has_gaps",
		},
		{
			Key:     "complete",
			Label:   "Complete",
			Count:   counts.Complete,
			Tooltip: "Series with every integer slot in 1..max_owned satisfied (including omnibus coverage)",
			Active:  activeStatus == "complete",
		},
	}
}

func formatSeriesCoverageAndBadge(sum store.SeriesSummary) (coverage, badgeLabel, badgeClass string) {
	extras := make([]string, 0, 2)
	if sum.NovellaCount > 0 {
		if sum.NovellaCount == 1 {
			extras = append(extras, "+1 novella/prequel")
		} else {
			extras = append(extras, fmt.Sprintf("+%d novellas/prequels", sum.NovellaCount))
		}
	}
	if sum.UnnumberedCount > 0 {
		extras = append(extras, fmt.Sprintf("+%d unnumbered", sum.UnnumberedCount))
	}

	switch sum.Status {
	case store.SeriesStatusComplete:
		rangeLabel := fmt.Sprintf("1–%d", sum.MaxInt)
		if sum.MaxInt == 1 {
			rangeLabel = "1"
		}
		badgeLabel = fmt.Sprintf("Complete (%s)", rangeLabel)
		badgeClass = "badge-done"
		coverage = "Books " + rangeLabel
		if len(extras) > 0 {
			coverage += " · " + strings.Join(extras, " · ")
		}
	case store.SeriesStatusHasGaps:
		gapWord := "gap"
		if sum.GapCount != 1 {
			gapWord = "gaps"
		}
		badgeLabel = fmt.Sprintf("%d owned · %d %s", sum.OwnedCount, sum.GapCount, gapWord)
		badgeClass = "badge-warn"

		missingStrs := make([]string, 0, min(4, len(sum.MissingSlots)))
		for i, n := range sum.MissingSlots {
			if i >= 4 {
				break
			}
			missingStrs = append(missingStrs, "#"+strconv.Itoa(n))
		}
		missNote := strings.Join(missingStrs, ", ")
		if len(sum.MissingSlots) > 4 {
			missNote += fmt.Sprintf(" +%d more", len(sum.MissingSlots)-4)
		}
		rangeLabel := fmt.Sprintf("%d–%d", sum.MinInt, sum.MaxInt)
		if sum.MinInt == sum.MaxInt {
			rangeLabel = strconv.Itoa(sum.MaxInt)
		}
		coverage = fmt.Sprintf("Books %s · missing %s", rangeLabel, missNote)
		if len(extras) > 0 {
			coverage += " · " + strings.Join(extras, " · ")
		}
	default:
		if sum.NovellaCount > 0 && sum.UnnumberedCount == 0 {
			badgeLabel = "Prequels / Novellas"
		} else {
			badgeLabel = "Unnumbered"
		}
		badgeClass = "badge-subtle"
		if len(extras) > 0 {
			coverage = strings.TrimPrefix(strings.Join(extras, " · "), "+")
		} else {
			coverage = "No sequence numbers"
		}
	}
	return coverage, badgeLabel, badgeClass
}

func buildSeriesDetailVM(det store.SeriesDetail) seriesDetailVM {
	multiAuthor := len(det.Summary.Authors) > 1
	rows := make([]seriesBookRowVM, 0, len(det.Items))
	for _, it := range det.Items {
		if it.Kind == store.SeriesItemMissing {
			rows = append(rows, seriesBookRowVM{
				IsMissing:     true,
				MissingNumber: it.MissingNumber,
				MissingLabel:  it.MissingLabel,
				SeqDisplay:    fmt.Sprintf("#%d", it.MissingNumber),
			})
			continue
		}
		if it.Book == nil {
			continue
		}
		b := *it.Book
		seqClass := "badge-shelved"
		seqTip := "Parsed from series_index tag"
		switch {
		case it.Sequence.IsUnnumbered:
			seqClass = "badge-warn"
			seqTip = "Missing or non-numeric series_index — click Edit to assign a sequence number"
		case it.Sequence.IsOmnibus:
			seqClass = "badge-done"
			seqTip = fmt.Sprintf("Omnibus / box set covering %d integer slots", len(it.Sequence.CoveredInts))
		case it.Sequence.IsNovellaOrPrequel():
			seqClass = "badge-pending"
			seqTip = "Novella or prequel (excluded from integer gap checks)"
		}
		if it.Sequence.FromTitleFallback {
			seqTip = "Inferred from title (series_index tag is empty — click Edit to tag explicitly)"
		}

		rows = append(rows, seriesBookRowVM{
			IsMissing:         false,
			ForgeID:           b.ForgeID,
			ShortID:           shortID(b.ForgeID),
			SeqDisplay:        it.Sequence.Display,
			SeqClass:          seqClass,
			SeqTooltip:        seqTip,
			Title:             bookDisplayName(b),
			Subtitle:          strings.TrimSpace(b.Subtitle),
			Author:            strings.TrimSpace(b.Author),
			ShowAuthor:        multiAuthor && strings.TrimSpace(b.Author) != "",
			Narrator:          strings.TrimSpace(b.Narrator),
			FormatCodec:       formatFormatCodecFromBook(b),
			AudioDisplay:      formatAudioStream(b.BitrateKbps, b.Channels),
			DurationDisplay:   formatDuration(b.DurationSec),
			HasCover:          b.HasCover == nil || *b.HasCover,
			IsDramatized:      pipeline.IsDramatizedEdition(b),
			FromTitleFallback: it.Sequence.FromTitleFallback,
		})
	}
	return seriesDetailVM{
		SeriesKey:          det.Summary.SeriesKey,
		SeriesURLKey:       det.Summary.SeriesURLKey,
		DisplayName:        det.Summary.DisplayName,
		IncludeNovellas:    det.IncludeNovellas,
		HiddenNovellaCount: det.HiddenNovellaCount,
		Items:              rows,
	}
}

func (s *Server) queryLibrarySeriesVM(
	ctx context.Context,
	status, search, sortBy string,
	includeNovellas bool,
	openKeysRaw string,
	requestedPage int,
) (*librarySeriesVM, pagerVM) {
	_, counts, matched, err := s.store.ListSeries(ctx, store.SeriesFilter{
		Status: status,
		Search: search,
		SortBy: sortBy,
		Limit:  1,
	})
	if err != nil {
		s.logger.Warn("failed counting library series", "err", err)
	}
	filtered := strings.TrimSpace(search) != "" || status != "all"
	pager, offset := buildPagerVM(requestedPage, seriesPageSize, matched, counts.AllSeries, filtered, "series", "series", "")

	summaries, counts, _, err := s.store.ListSeries(ctx, store.SeriesFilter{
		Status: status,
		Search: search,
		SortBy: sortBy,
		Limit:  seriesPageSize,
		Offset: offset,
	})
	if err != nil {
		s.logger.Warn("failed listing library series", "err", err)
	}

	openSet := parseOpenSeriesKeys(openKeysRaw)
	rows := make([]seriesRowVM, 0, len(summaries))
	for _, sum := range summaries {
		cov, badgeLabel, badgeClass := formatSeriesCoverageAndBadge(sum)
		row := seriesRowVM{
			SeriesKey:       sum.SeriesKey,
			SeriesURLKey:    sum.SeriesURLKey,
			SeriesDOMID:     seriesDOMID(sum.SeriesKey),
			DisplayName:     sum.DisplayName,
			AuthorDisplay:   sum.PrimaryAuthor,
			OwnedCount:      sum.OwnedCount,
			CoverageDisplay: cov,
			StatusLabel:     badgeLabel,
			StatusClass:     badgeClass,
			GapCount:        sum.GapCount,
			NovellaCount:    sum.NovellaCount,
		}
		if _, isOpen := openSet[sum.SeriesKey]; isOpen {
			if det, dErr := s.store.GetSeriesDetail(ctx, sum.SeriesKey, includeNovellas); dErr == nil {
				vm := buildSeriesDetailVM(det)
				row.IsExpanded = true
				row.ExpandedDetail = &vm
			}
		}
		rows = append(rows, row)
	}

	return &librarySeriesVM{
		ActiveStatus:    status,
		Search:          search,
		SortBy:          sortBy,
		IncludeNovellas: includeNovellas,
		OpenKeysRaw:     openKeysRaw,
		Counts:          counts,
		Chips:           buildSeriesFilterChips(counts, status),
		Rows:            rows,
	}, pager
}

func (s *Server) buildLibrarySeriesPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy := normalizeSeriesSortParam(r.URL.Query().Get("sort"))
	includeNovellas := parseNovellasParam(r)
	openRaw := strings.TrimSpace(r.URL.Query().Get("open"))
	page := parsePageParam(r)

	counts := s.loadNavCounts(ctx)
	seriesVM, pager := s.queryLibrarySeriesVM(ctx, status, q, sortBy, includeNovellas, openRaw, page)

	return pageVM{
		Title:         "Library",
		ActiveTab:     "library",
		Counts:        counts,
		Search:        q,
		LibraryLens:   "series",
		LibraryLenses: buildLibraryLenses("series"),
		Pager:         pager,
		ShownCount:    len(seriesVM.Rows),
		TotalTabCount: counts.LibraryBooks,
		CountSummary:  pager.SummaryText,
		Series:        seriesVM,
	}
}

// --- REST JSON API handlers for Stage 5 ---

func (s *Server) handleListLibrarySeriesAPI(w http.ResponseWriter, r *http.Request) {
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy := normalizeSeriesSortParam(r.URL.Query().Get("sort"))
	limit := parseIntQuery(r, "limit", seriesPageSize)
	offset := parseIntQuery(r, "offset", 0)

	items, counts, matched, err := s.store.ListSeries(r.Context(), store.SeriesFilter{
		Status: status,
		Search: q,
		SortBy: sortBy,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []store.SeriesSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"counts":        counts,
		"status":        status,
		"sort":          sortBy,
		"matched_total": matched,
		"count":         len(items),
		"series":        items,
	})
}

func (s *Server) handleGetLibrarySeriesAPI(w http.ResponseWriter, r *http.Request) {
	rawKey := strings.TrimSpace(r.PathValue("key"))
	if unesc, err := url.PathUnescape(rawKey); err == nil {
		rawKey = unesc
	}
	if rawKey == "" {
		rawKey = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	includeNovellas := parseNovellasParam(r)

	det, err := s.store.GetSeriesDetail(r.Context(), rawKey, includeNovellas)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, det)
}

// --- HTMX UI fragment handlers for Stage 5 ---

func (s *Server) handleLibrarySeriesListUI(w http.ResponseWriter, r *http.Request) {
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy := normalizeSeriesSortParam(r.URL.Query().Get("sort"))
	includeNovellas := parseNovellasParam(r)
	openRaw := strings.TrimSpace(r.URL.Query().Get("open"))
	page := parsePageParam(r)

	seriesVM, pager := s.queryLibrarySeriesVM(r.Context(), status, q, sortBy, includeNovellas, openRaw, page)

	var out bytes.Buffer
	if err := s.templates.ExecuteTemplate(&out, "library_series_list", seriesVM); err != nil {
		s.logger.Error("template render failed", "template", "library_series_list", "err", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	s.writeTablePagerOOB(&out, pager)
	out.WriteString(`<div id="series-filter-chips" class="health-chips-bar" hx-swap-oob="outerHTML">`)
	_ = s.templates.ExecuteTemplate(&out, "series_filter_chips_inner", seriesVM)
	out.WriteString(`</div>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleLibrarySeriesBooksUI(w http.ResponseWriter, r *http.Request) {
	rawKey := strings.TrimSpace(r.PathValue("key"))
	if unesc, err := url.PathUnescape(rawKey); err == nil {
		rawKey = unesc
	}
	if rawKey == "" {
		rawKey = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	includeNovellas := parseNovellasParam(r)

	det, err := s.store.GetSeriesDetail(r.Context(), rawKey, includeNovellas)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<div class="empty-state" style="padding:10px;">Series no longer has shelved books.</div>`))
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.renderTemplate(w, "library_series_books", buildSeriesDetailVM(det))
}
