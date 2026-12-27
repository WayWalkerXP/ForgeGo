package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/jobs"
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
	IsAudible         bool
	IsUpcoming        bool
	IsIgnored         bool
	IsOmnibus         bool
	MissingNumber     int
	MissingLabel      string
	ForgeID           string
	ShortID           string
	EntryKey          string
	ASIN              string
	AudibleURL        string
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
	ReleaseDate       string
	IgnoredReason     string
	HasCover          bool
	IsDramatized      bool
	FromTitleFallback bool
}

type seriesDetailVM struct {
	SeriesKey          string
	SeriesURLKey       string
	SeriesDOMID        string
	DisplayName        string
	Watched            bool
	AudibleSeriesID    string
	AudibleRegion      string
	AudibleSeriesURL   string
	LastCheckedLabel   string
	LastError          string
	IncludeNovellas    bool
	IncludeOmnibuses   bool
	IncludeIgnored     bool
	HiddenNovellaCount int
	HiddenOmnibusCount int
	HiddenIgnoredCount int
	Items              []seriesBookRowVM
}

type seriesRowVM struct {
	SeriesKey            string
	SeriesURLKey         string
	SeriesDOMID          string
	DisplayName          string
	AuthorDisplay        string
	OwnedCount           int
	CoverageDisplay      string
	StatusLabel          string
	StatusClass          string
	GapCount             int
	NovellaCount         int
	Watched              bool
	AudibleSeriesID      string
	AudibleMissingCount  int
	AudibleUpcomingCount int
	LastError            string
	IsExpanded           bool
	ExpandedDetail       *seriesDetailVM
}

type librarySeriesVM struct {
	ActiveStatus     string // "all" | "watched" | "missing" | "has_gaps" | "complete"
	Search           string
	SortBy           string // "name" | "name_desc" | "gaps" | "owned"
	SortDir          string // "asc" | "desc"
	IncludeNovellas  bool
	IncludeOmnibuses bool
	IncludeIgnored   bool
	OpenKeysRaw      string
	Counts           store.SeriesCounts
	Chips            []seriesChipVM
	Rows             []seriesRowVM
}

func normalizeSeriesStatusParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "watched":
		return "watched"
	case "missing", "missing_audible", "new_releases":
		return "missing"
	case "has_gaps", "gaps":
		return "has_gaps"
	case "complete":
		return "complete"
	default:
		return "all"
	}
}

func resolveSeriesSortParams(rawSort, rawDir string) (sortBy, sortDir string) {
	switch strings.ToLower(strings.TrimSpace(rawSort)) {
	case "gaps":
		return "gaps", normalizeSortDir(rawDir)
	case "owned":
		return "owned", normalizeSortDir(rawDir)
	case "name_desc":
		return "name_desc", "desc"
	default:
		if strings.EqualFold(strings.TrimSpace(rawDir), "desc") {
			return "name_desc", "desc"
		}
		return "name", "asc"
	}
}

func parseBoolQueryOrForm(r *http.Request, key string) bool {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" && r.Method == http.MethodPost {
		raw = strings.TrimSpace(r.FormValue(key))
	}
	v := strings.ToLower(raw)
	return v == "1" || v == "true" || v == "on" || v == "yes"
}

func parseNovellasParam(r *http.Request) bool {
	return parseBoolQueryOrForm(r, "novellas")
}

func parseOmnibusesParam(r *http.Request) bool {
	return parseBoolQueryOrForm(r, "omnibuses")
}

func parseIgnoredParam(r *http.Request) bool {
	return parseBoolQueryOrForm(r, "ignored")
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
			Tooltip: "All shelved series in your library",
			Active:  activeStatus == "all",
		},
		{
			Key:     "watched",
			Label:   "Watched",
			Count:   counts.Watched,
			Tooltip: "Series on your Audible Watchlist (checked by Check Watched)",
			Active:  activeStatus == "watched",
		},
		{
			Key:     "missing",
			Label:   "Missing / New Releases",
			Count:   counts.MissingOrUpcoming,
			Tooltip: "Series with unowned released books or upcoming Audible releases",
			Active:  activeStatus == "missing",
		},
		{
			Key:     "has_gaps",
			Label:   "Has Gaps",
			Count:   counts.HasGaps,
			Tooltip: "Series missing one or more local integer slots in 1..max_owned",
			Active:  activeStatus == "has_gaps",
		},
		{
			Key:     "complete",
			Label:   "Complete",
			Count:   counts.Complete,
			Tooltip: "Series with every local integer slot in 1..max_owned satisfied",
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

func buildSeriesDetailVM(det store.SeriesDetail, defaultRegion string) seriesDetailVM {
	multiAuthor := len(det.Summary.Authors) > 1
	region := det.Summary.AudibleRegion
	if region == "" {
		region = defaultRegion
	}
	if region == "" {
		region = audible.RegionUS
	}

	rows := make([]seriesBookRowVM, 0, len(det.Items))
	for _, it := range det.Items {
		switch it.Kind {
		case store.SeriesItemMissing:
			rows = append(rows, seriesBookRowVM{
				IsMissing:     true,
				MissingNumber: it.MissingNumber,
				MissingLabel:  it.MissingLabel,
				SeqDisplay:    fmt.Sprintf("#%d", it.MissingNumber),
			})

		case store.SeriesItemAudible:
			if it.CatalogEntry == nil {
				continue
			}
			ce := *it.CatalogEntry
			seqDisp := it.Sequence.Display
			if seqDisp == "" || (it.Sequence.IsUnnumbered && strings.TrimSpace(ce.SequenceRaw) != "") {
				seqDisp = strings.TrimSpace(ce.SequenceRaw)
			}
			if seqDisp == "" {
				seqDisp = "—"
			}
			seqClass := "badge-warn"
			if it.IsUpcoming {
				seqClass = "badge-running"
			} else if it.IsIgnored {
				seqClass = "badge-subtle"
			}
			durDisp := "—"
			if ce.RuntimeMinutes > 0 {
				durDisp = formatDuration(float64(ce.RuntimeMinutes * 60))
			}
			rows = append(rows, seriesBookRowVM{
				IsAudible:       true,
				IsUpcoming:      it.IsUpcoming,
				IsIgnored:       it.IsIgnored,
				IsOmnibus:       ce.IsOmnibus || it.Sequence.IsOmnibus,
				EntryKey:        it.EntryKey,
				ASIN:            ce.ASIN,
				AudibleURL:      audible.ProductWebURL(region, ce.ASIN),
				SeqDisplay:      seqDisp,
				SeqClass:        seqClass,
				Title:           ce.Title,
				Subtitle:        ce.Subtitle,
				Narrator:        ce.Narrator,
				DurationDisplay: durDisp,
				ReleaseDate:     ce.ReleaseDate,
				IgnoredReason:   it.IgnoredReason,
			})

		default:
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
	}

	lastChecked := "Never checked"
	if det.Summary.LastCheckedAt != nil {
		lastChecked = det.Summary.LastCheckedAt.UTC().Format("2006-01-02 15:04 UTC")
	}

	return seriesDetailVM{
		SeriesKey:          det.Summary.SeriesKey,
		SeriesURLKey:       det.Summary.SeriesURLKey,
		SeriesDOMID:        seriesDOMID(det.Summary.SeriesKey),
		DisplayName:        det.Summary.DisplayName,
		Watched:            det.Summary.Watched,
		AudibleSeriesID:    det.Summary.AudibleSeriesID,
		AudibleRegion:      region,
		AudibleSeriesURL:   audible.ProductWebURL(region, det.Summary.AudibleSeriesID),
		LastCheckedLabel:   lastChecked,
		LastError:          det.Summary.LastError,
		IncludeNovellas:    det.IncludeNovellas,
		IncludeOmnibuses:   det.IncludeOmnibuses,
		IncludeIgnored:     det.IncludeIgnored,
		HiddenNovellaCount: det.HiddenNovellaCount,
		HiddenOmnibusCount: det.HiddenOmnibusCount,
		HiddenIgnoredCount: det.HiddenIgnoredCount,
		Items:              rows,
	}
}

func (s *Server) queryLibrarySeriesVM(
	ctx context.Context,
	status, search, sortBy, sortDir string,
	includeNovellas, includeOmnibuses, includeIgnored bool,
	openKeysRaw string,
	requestedPage int,
) (*librarySeriesVM, pagerVM) {
	sortBy, sortDir = resolveSeriesSortParams(sortBy, sortDir)
	filter := store.SeriesFilter{
		Status:           status,
		Search:           search,
		SortBy:           sortBy,
		SortDir:          sortDir,
		IncludeNovellas:  includeNovellas,
		IncludeOmnibuses: includeOmnibuses,
		IncludeIgnored:   includeIgnored,
		Limit:            1,
	}
	_, counts, matched, err := s.store.ListSeries(ctx, filter)
	if err != nil {
		s.logger.Warn("failed counting library series", "err", err)
	}
	filtered := strings.TrimSpace(search) != "" || status != "all"
	pager, offset := buildPagerVM(requestedPage, seriesPageSize, matched, counts.AllSeries, filtered, "series", "series", "")

	filter.Limit = seriesPageSize
	filter.Offset = offset
	summaries, counts, _, err := s.store.ListSeries(ctx, filter)
	if err != nil {
		s.logger.Warn("failed listing library series", "err", err)
	}

	openSet := parseOpenSeriesKeys(openKeysRaw)
	rows := make([]seriesRowVM, 0, len(summaries))
	for _, sum := range summaries {
		cov, badgeLabel, badgeClass := formatSeriesCoverageAndBadge(sum)
		row := seriesRowVM{
			SeriesKey:            sum.SeriesKey,
			SeriesURLKey:         sum.SeriesURLKey,
			SeriesDOMID:          seriesDOMID(sum.SeriesKey),
			DisplayName:          sum.DisplayName,
			AuthorDisplay:        sum.PrimaryAuthor,
			OwnedCount:           sum.OwnedCount,
			CoverageDisplay:      cov,
			StatusLabel:          badgeLabel,
			StatusClass:          badgeClass,
			GapCount:             sum.GapCount,
			NovellaCount:         sum.NovellaCount,
			Watched:              sum.Watched,
			AudibleSeriesID:      sum.AudibleSeriesID,
			AudibleMissingCount:  sum.AudibleMissingCount,
			AudibleUpcomingCount: sum.AudibleUpcomingCount,
			LastError:            sum.LastError,
		}
		if _, isOpen := openSet[sum.SeriesKey]; isOpen {
			if det, dErr := s.store.GetSeriesDetailWithOptions(ctx, sum.SeriesKey, store.SeriesDetailOptions{
				IncludeNovellas:  includeNovellas,
				IncludeOmnibuses: includeOmnibuses,
				IncludeIgnored:   includeIgnored,
			}); dErr == nil {
				vm := buildSeriesDetailVM(det, s.cfg.Audible.Region)
				row.IsExpanded = true
				row.ExpandedDetail = &vm
			}
		}
		rows = append(rows, row)
	}

	return &librarySeriesVM{
		ActiveStatus:     status,
		Search:           search,
		SortBy:           sortBy,
		SortDir:          sortDir,
		IncludeNovellas:  includeNovellas,
		IncludeOmnibuses: includeOmnibuses,
		IncludeIgnored:   includeIgnored,
		OpenKeysRaw:      openKeysRaw,
		Counts:           counts,
		Chips:            buildSeriesFilterChips(counts, status),
		Rows:             rows,
	}, pager
}

func (s *Server) buildLibrarySeriesPageVM(r *http.Request) pageVM {
	ctx := r.Context()
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy, sortDir := resolveSeriesSortParams(r.URL.Query().Get("sort"), r.URL.Query().Get("dir"))
	incNov := parseNovellasParam(r)
	incOmn := parseOmnibusesParam(r)
	incIgn := parseIgnoredParam(r)
	openRaw := strings.TrimSpace(r.URL.Query().Get("open"))
	page := parsePageParam(r)

	counts := s.loadNavCounts(ctx)
	seriesVM, pager := s.queryLibrarySeriesVM(ctx, status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page)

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

func (s *Server) decodeSeriesKeyFromRequest(r *http.Request) string {
	rawKey := strings.TrimSpace(r.PathValue("key"))
	if unesc, err := url.PathUnescape(rawKey); err == nil {
		rawKey = unesc
	}
	if rawKey == "" {
		rawKey = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	return store.DecodeSeriesURLKey(rawKey)
}

func (s *Server) enqueueSeriesCatalogSync(ctx context.Context, singleSeriesKey string, force bool) (store.Job, bool, error) {
	if s.audible == nil {
		return store.Job{}, false, errors.New("Audible integration is disabled in configuration")
	}
	singleSeriesKey = store.DecodeSeriesURLKey(singleSeriesKey)

	// Deduplicate concurrent batch Check Watched jobs.
	if singleSeriesKey == "" {
		if existing, err := s.store.ListJobs(ctx, store.JobFilter{Type: store.JobTypeSeriesCatalogSync, Limit: 5}); err == nil {
			for _, j := range existing {
				if j.Status == store.JobStatusRunning || j.Status == store.JobStatusQueued {
					return j, true, nil
				}
			}
		}
	}

	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeSeriesCatalogSync,
		Lane: jobs.LaneAI,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(2)
			if singleSeriesKey != "" {
				jobs.ReportItemProgress(runCtx, jobs.ItemProgress{
					BookIndex: 1,
					BookTotal: 1,
					BookTitle: singleSeriesKey,
					Percent:   25,
				})
				res, syncErr := s.pipeline.SyncSingleSeries(runCtx, s.audible, singleSeriesKey, force, pipeline.DefaultSeriesSyncTTL)
				s.bus.Publish(jobs.Event{
					Type: jobs.EventBookUpdated,
					Payload: map[string]any{
						"source":     "series_catalog_sync",
						"series_key": singleSeriesKey,
					},
				})
				if syncErr != nil {
					return syncErr
				}
				report(100)
				s.logger.Info("series catalog sync completed",
					"series_key", res.SeriesKey,
					"audible_series_id", res.AudibleSeriesID,
					"entries", res.EntriesFetched,
				)
				return nil
			}

			sum, batchErr := s.pipeline.SyncWatchedSeries(runCtx, s.audible, force, pipeline.DefaultSeriesSyncTTL, func(idx, total int, name string) {
				pct := 5.0
				if total > 0 {
					pct = 5.0 + (float64(idx-1)/float64(total))*90.0
				}
				jobs.ReportItemProgress(runCtx, jobs.ItemProgress{
					BookIndex: idx,
					BookTotal: total,
					BookTitle: name,
					Percent:   50,
				})
				report(pct)
			})
			s.bus.Publish(jobs.Event{
				Type: jobs.EventBookUpdated,
				Payload: map[string]any{
					"source":        "series_catalog_sync",
					"total_watched": sum.TotalWatched,
					"checked":       sum.Checked,
					"skipped_fresh": sum.SkippedFresh,
					"failed":        sum.Failed,
				},
			})
			if batchErr != nil {
				return batchErr
			}
			report(100)
			s.logger.Info("watched series catalog sync completed",
				"total_watched", sum.TotalWatched,
				"checked", sum.Checked,
				"skipped_fresh", sum.SkippedFresh,
				"failed", sum.Failed,
			)
			return nil
		},
	})
	return job, false, err
}

// --- REST JSON API handlers for Stage 5 & 6 ---

func (s *Server) handleListLibrarySeriesAPI(w http.ResponseWriter, r *http.Request) {
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy, sortDir := resolveSeriesSortParams(r.URL.Query().Get("sort"), r.URL.Query().Get("dir"))
	limit := parseIntQuery(r, "limit", seriesPageSize)
	offset := parseIntQuery(r, "offset", 0)

	items, counts, matched, err := s.store.ListSeries(r.Context(), store.SeriesFilter{
		Status:           status,
		Search:           q,
		SortBy:           sortBy,
		SortDir:          sortDir,
		IncludeNovellas:  parseNovellasParam(r),
		IncludeOmnibuses: parseOmnibusesParam(r),
		IncludeIgnored:   parseIgnoredParam(r),
		Limit:            limit,
		Offset:           offset,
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
		"dir":           sortDir,
		"matched_total": matched,
		"count":         len(items),
		"series":        items,
	})
}

func (s *Server) handleGetLibrarySeriesAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	det, err := s.store.GetSeriesDetailWithOptions(r.Context(), key, store.SeriesDetailOptions{
		IncludeNovellas:  parseNovellasParam(r),
		IncludeOmnibuses: parseOmnibusesParam(r),
		IncludeIgnored:   parseIgnoredParam(r),
	})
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

func (s *Server) handleSyncLibrarySeriesAPI(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		SeriesKey string `json:"series_key"`
		Force     bool   `json:"force"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	job, alreadyRunning, err := s.enqueueSeriesCatalogSync(r.Context(), payload.SeriesKey, payload.Force)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job":             job,
		"already_running": alreadyRunning,
	})
}

func (s *Server) handleToggleSeriesWatchAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	if key == "" {
		writeAPIError(w, http.StatusBadRequest, "series key is required")
		return
	}
	var payload struct {
		Watched *bool `json:"watched"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	nextWatched := true
	if payload.Watched != nil {
		nextWatched = *payload.Watched
	} else if cur, err := s.store.GetSeriesWatch(r.Context(), key); err == nil {
		nextWatched = !cur.Watched
	}

	_, displayName, authorHint, _ := s.store.OwnedASINsForSeries(r.Context(), key)
	if displayName == "" {
		displayName = key
	}
	watch, err := s.store.SetSeriesWatched(r.Context(), key, displayName, authorHint, nextWatched)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
}

func (s *Server) handleCheckSingleSeriesAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	if key == "" {
		writeAPIError(w, http.StatusBadRequest, "series key is required")
		return
	}
	job, alreadyRunning, err := s.enqueueSeriesCatalogSync(r.Context(), key, true)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job":             job,
		"already_running": alreadyRunning,
		"series_key":      key,
	})
}

func (s *Server) handleSetSeriesAudibleIDAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	if key == "" {
		writeAPIError(w, http.StatusBadRequest, "series key is required")
		return
	}
	var payload struct {
		AudibleSeriesID string `json:"audible_series_id"`
		AudibleRegion   string `json:"audible_region"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	sid := strings.ToUpper(strings.TrimSpace(payload.AudibleSeriesID))
	if sid != "" && !isValidASINFormat(sid) {
		writeAPIError(w, http.StatusBadRequest, "audible_series_id must be a 10-character ASIN (or blank to reset)")
		return
	}
	_, displayName, authorHint, _ := s.store.OwnedASINsForSeries(r.Context(), key)
	watch, err := s.store.SetSeriesAudibleIDOverride(r.Context(), key, displayName, authorHint, sid, payload.AudibleRegion)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
}

func (s *Server) handleIgnoreSeriesEntryAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	var payload struct {
		EntryKey string `json:"entry_key"`
		ASIN     string `json:"asin"`
		Title    string `json:"title"`
		Reason   string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	ek := payload.EntryKey
	if ek == "" {
		ek = payload.ASIN
	}
	if err := s.store.AddSeriesIgnoredEntry(r.Context(), key, ek, payload.Title, payload.Reason); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{"ignored": true, "series_key": key})
}

func (s *Server) handleUnignoreSeriesEntryAPI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	var payload struct {
		EntryKey string `json:"entry_key"`
		ASIN     string `json:"asin"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	ek := payload.EntryKey
	if ek == "" {
		ek = payload.ASIN
	}
	if ek == "" {
		ek = strings.TrimSpace(r.URL.Query().Get("entry_key"))
	}
	if err := s.store.RemoveSeriesIgnoredEntry(r.Context(), key, ek); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
	writeJSON(w, http.StatusOK, map[string]any{"unignored": true, "series_key": key})
}

// --- HTMX UI fragment handlers for Stage 5 & 6 ---

func (s *Server) writeSeriesListResponse(
	w http.ResponseWriter,
	ctx context.Context,
	status, q, sortBy, sortDir string,
	incNov, incOmn, incIgn bool,
	openRaw string,
	page int,
	toastErr bool,
	toastMsg string,
) {
	seriesVM, pager := s.queryLibrarySeriesVM(ctx, status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page)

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
	if toastMsg != "" {
		cls := "notice-ok"
		if toastErr {
			cls = "notice-err"
		}
		fmt.Fprintf(&out, `<div id="toast-area" hx-swap-oob="innerHTML"><div class="notice %s">%s</div></div>`, cls, template.HTMLEscapeString(toastMsg))
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleLibrarySeriesListUI(w http.ResponseWriter, r *http.Request) {
	status := normalizeSeriesStatusParam(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	sortBy, sortDir := resolveSeriesSortParams(r.URL.Query().Get("sort"), r.URL.Query().Get("dir"))
	incNov := parseNovellasParam(r)
	incOmn := parseOmnibusesParam(r)
	incIgn := parseIgnoredParam(r)
	openRaw := strings.TrimSpace(r.URL.Query().Get("open"))
	page := parsePageParam(r)

	s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, false, "")
}

func (s *Server) handleLibrarySeriesBooksUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	det, err := s.store.GetSeriesDetailWithOptions(r.Context(), key, store.SeriesDetailOptions{
		IncludeNovellas:  parseNovellasParam(r),
		IncludeOmnibuses: parseOmnibusesParam(r),
		IncludeIgnored:   parseIgnoredParam(r),
	})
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
	s.renderTemplate(w, "library_series_books", buildSeriesDetailVM(det, s.cfg.Audible.Region))
}

func (s *Server) handleSyncLibrarySeriesUI(w http.ResponseWriter, r *http.Request) {
	job, alreadyRunning, err := s.enqueueSeriesCatalogSync(r.Context(), "", false)
	if err != nil {
		s.renderNotice(w, true, "Failed to start watched series check: "+err.Error())
		return
	}
	msg := fmt.Sprintf("Queued Audible series sync job #%d for watched series", job.ID)
	if alreadyRunning {
		msg = fmt.Sprintf("Audible series sync job #%d is already running", job.ID)
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, `<div class="notice notice-ok">%s</div>`, template.HTMLEscapeString(msg))
	writeNavPillsOOB(&out, s.loadNavCounts(r.Context()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleCheckSingleSeriesUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	job, _, err := s.enqueueSeriesCatalogSync(r.Context(), key, true)
	if err != nil {
		s.renderNotice(w, true, "Check Now failed: "+err.Error())
		return
	}
	_, displayName, _, _ := s.store.OwnedASINsForSeries(r.Context(), key)
	if displayName == "" {
		displayName = key
	}
	msg := fmt.Sprintf("Queued Audible Check Now for %q (job #%d)", displayName, job.ID)
	var out bytes.Buffer
	fmt.Fprintf(&out, `<div class="notice notice-ok">%s</div>`, template.HTMLEscapeString(msg))
	writeNavPillsOOB(&out, s.loadNavCounts(r.Context()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(out.Bytes())
}

func (s *Server) readSeriesListStateFromForm(r *http.Request) (status, q, sortBy, sortDir string, incNov, incOmn, incIgn bool, openRaw string, page int) {
	_ = r.ParseForm()
	status = normalizeSeriesStatusParam(r.FormValue("status"))
	q = strings.TrimSpace(r.FormValue("q"))
	sortBy, sortDir = resolveSeriesSortParams(r.FormValue("sort"), r.FormValue("dir"))
	incNov = parseNovellasParam(r)
	incOmn = parseOmnibusesParam(r)
	incIgn = parseIgnoredParam(r)
	openRaw = strings.TrimSpace(r.FormValue("open"))
	page, _ = strconv.Atoi(strings.TrimSpace(r.FormValue("page")))
	if page < 1 {
		page = 1
	}
	return
}

func (s *Server) handleToggleSeriesWatchUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page := s.readSeriesListStateFromForm(r)

	nextWatched := true
	if raw := strings.TrimSpace(r.FormValue("watched")); raw != "" {
		nextWatched = raw == "1" || strings.EqualFold(raw, "true")
	} else if cur, err := s.store.GetSeriesWatch(r.Context(), key); err == nil {
		nextWatched = !cur.Watched
	}
	_, displayName, authorHint, _ := s.store.OwnedASINsForSeries(r.Context(), key)
	if displayName == "" {
		displayName = key
	}
	watch, err := s.store.SetSeriesWatched(r.Context(), key, displayName, authorHint, nextWatched)
	if err != nil {
		s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, true, "Watch toggle failed: "+err.Error())
		return
	}
	msg := fmt.Sprintf("Added %q to Watchlist", watch.SeriesName)
	if !watch.Watched {
		msg = fmt.Sprintf("Removed %q from Watchlist", watch.SeriesName)
	}
	s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, false, msg)
}

func (s *Server) handleSetSeriesAudibleIDUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page := s.readSeriesListStateFromForm(r)
	sid := strings.ToUpper(strings.TrimSpace(r.FormValue("audible_series_id")))
	if r.FormValue("reset") == "true" {
		sid = ""
	}
	if sid != "" && !isValidASINFormat(sid) {
		s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, true, "Invalid Audible Series ASIN (must be 10 alphanumeric characters, or click Reset)")
		return
	}
	_, displayName, authorHint, _ := s.store.OwnedASINsForSeries(r.Context(), key)
	if _, err := s.store.SetSeriesAudibleIDOverride(r.Context(), key, displayName, authorHint, sid, strings.TrimSpace(r.FormValue("audible_region"))); err != nil {
		s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, true, "Failed saving Audible Series ID: "+err.Error())
		return
	}
	msg := fmt.Sprintf("Linked %q to Audible Series ID %s - click Check Now to sync", displayName, sid)
	if sid == "" {
		msg = fmt.Sprintf("Reset Audible Series ID for %q", displayName)
	}
	s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, false, msg)
}

func (s *Server) lookupSeriesCatalogTitle(ctx context.Context, seriesKey, entryKey string) string {
	entries, err := s.store.ListSeriesCatalogEntries(ctx, seriesKey)
	if err != nil {
		return ""
	}
	for _, ce := range entries {
		if strings.EqualFold(ce.ASIN, entryKey) || store.CanonicalSeriesEntryKey(ce.ASIN, ce.Title) == entryKey {
			return ce.Title
		}
	}
	return ""
}

func (s *Server) handleIgnoreSeriesEntryUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page := s.readSeriesListStateFromForm(r)
	entryKey := strings.TrimSpace(r.FormValue("entry_key"))
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" && entryKey != "" {
		title = s.lookupSeriesCatalogTitle(r.Context(), key, entryKey)
	}
	reason := strings.TrimSpace(r.FormValue("reason"))

	if err := s.store.AddSeriesIgnoredEntry(r.Context(), key, entryKey, title, reason); err != nil {
		s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, true, "Failed ignoring entry: "+err.Error())
		return
	}
	label := title
	if label == "" {
		label = entryKey
	}
	s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, false, fmt.Sprintf("Ignored %q for this series", label))
}

func (s *Server) handleUnignoreSeriesEntryUI(w http.ResponseWriter, r *http.Request) {
	key := s.decodeSeriesKeyFromRequest(r)
	status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page := s.readSeriesListStateFromForm(r)
	entryKey := strings.TrimSpace(r.FormValue("entry_key"))
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" && entryKey != "" {
		title = s.lookupSeriesCatalogTitle(r.Context(), key, entryKey)
	}

	if err := s.store.RemoveSeriesIgnoredEntry(r.Context(), key, entryKey); err != nil {
		s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, true, "Failed un-ignoring entry: "+err.Error())
		return
	}
	label := title
	if label == "" {
		label = entryKey
	}
	s.writeSeriesListResponse(w, r.Context(), status, q, sortBy, sortDir, incNov, incOmn, incIgn, openRaw, page, false, fmt.Sprintf("Restored %q to series diff", label))
}

func isValidASINFormat(s string) bool {
	if len(s) != 10 {
		return false
	}
	for _, r := range s {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}
