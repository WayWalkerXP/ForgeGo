package store

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/waywalkerxp/forgego/internal/seriesseq"
)

// SeriesStatus classifies a series's offline internal completeness.
type SeriesStatus string

const (
	SeriesStatusComplete       SeriesStatus = "complete"
	SeriesStatusHasGaps        SeriesStatus = "has_gaps"
	SeriesStatusUnnumberedOnly SeriesStatus = "unnumbered_only"
)

// SeriesCounts summarizes live counts across all shelved series (Layer 1 + Layer 2).
type SeriesCounts struct {
	AllSeries         int `json:"all_series"`
	Watched           int `json:"watched"`
	MissingOrUpcoming int `json:"missing_or_upcoming"`
	HasGaps           int `json:"has_gaps"`
	Complete          int `json:"complete"`
	UnnumberedOnly    int `json:"unnumbered_only"`
}

// SeriesFilter narrows and sorts series summaries.
type SeriesFilter struct {
	Status           string // "" / "all" | "watched" | "missing" | "has_gaps" | "complete" | "unnumbered_only"
	Search           string // matches series name or any contributing author
	SortBy           string // "" / "name" | "name_desc" | "gaps" | "owned"
	SortDir          string // "" / "asc" | "desc"
	IncludeNovellas  bool
	IncludeOmnibuses bool
	IncludeIgnored   bool
	ReferenceTime    time.Time
	Limit            int
	Offset           int
}

// SeriesSummary describes one grouped shelved series with offline gap analysis
// and optional Stage 6 Audible watchlist/catalog diff counts.
type SeriesSummary struct {
	SeriesKey            string       `json:"series_key"`
	SeriesURLKey         string       `json:"series_url_key"`
	DisplayName          string       `json:"display_name"`
	PrimaryAuthor        string       `json:"primary_author"`
	Authors              []string     `json:"authors"`
	OwnedCount           int          `json:"owned_count"`
	IntegerOwnedCount    int          `json:"integer_owned_count"`
	CoveredIntCount      int          `json:"covered_int_count"`
	NovellaCount         int          `json:"novella_count"`
	UnnumberedCount      int          `json:"unnumbered_count"`
	MinInt               int          `json:"min_int"`
	MaxInt               int          `json:"max_int"`
	MissingSlots         []int        `json:"missing_slots"`
	GapCount             int          `json:"gap_count"`
	Status               SeriesStatus `json:"status"`
	Watched              bool         `json:"watched"`
	AudibleSeriesID      string       `json:"audible_series_id,omitempty"`
	AudibleRegion        string       `json:"audible_region,omitempty"`
	LastCheckedAt        *time.Time   `json:"last_checked_at,omitempty"`
	LastError            string       `json:"last_error,omitempty"`
	AudibleTotalCount    int          `json:"audible_total_count"`
	AudibleMissingCount  int          `json:"audible_missing_count"`
	AudibleUpcomingCount int          `json:"audible_upcoming_count"`
	AudibleIgnoredCount  int          `json:"audible_ignored_count"`
}

// SeriesItemKind distinguishes an owned shelved book row, an unowned Audible catalog
// entry row, and a fallback synthetic missing integer slot row.
type SeriesItemKind string

const (
	SeriesItemOwned   SeriesItemKind = "owned"
	SeriesItemAudible SeriesItemKind = "audible"
	SeriesItemMissing SeriesItemKind = "missing"
)

// SeriesDetailOptions controls visibility filters when rendering an expanded series.
type SeriesDetailOptions struct {
	IncludeNovellas  bool
	IncludeOmnibuses bool
	IncludeIgnored   bool
	ReferenceTime    time.Time
}

// SeriesDetailItem represents one row in an expanded series listing.
type SeriesDetailItem struct {
	Kind          SeriesItemKind           `json:"kind"`
	Sequence      seriesseq.ParsedSequence `json:"sequence,omitempty"`
	Book          *Book                    `json:"book,omitempty"`
	CatalogEntry  *SeriesCatalogEntry      `json:"catalog_entry,omitempty"`
	EntryKey      string                   `json:"entry_key,omitempty"`
	IsUpcoming    bool                     `json:"is_upcoming,omitempty"`
	IsIgnored     bool                     `json:"is_ignored,omitempty"`
	IgnoredReason string                   `json:"ignored_reason,omitempty"`
	MissingNumber int                      `json:"missing_number,omitempty"`
	MissingLabel  string                   `json:"missing_label,omitempty"`
}

// SeriesDetail combines a series summary with naturally ordered owned books
// interleaved with unowned Audible catalog entries and fallback synthetic missing slots.
type SeriesDetail struct {
	Summary            SeriesSummary      `json:"summary"`
	IncludeNovellas    bool               `json:"include_novellas"`
	IncludeOmnibuses   bool               `json:"include_omnibuses"`
	IncludeIgnored     bool               `json:"include_ignored"`
	HiddenNovellaCount int                `json:"hidden_novella_count"`
	HiddenOmnibusCount int                `json:"hidden_omnibus_count"`
	HiddenIgnoredCount int                `json:"hidden_ignored_count"`
	Items              []SeriesDetailItem `json:"items"`
}

const seriesB64Prefix = "~b64~"

// EncodeSeriesURLKey encodes a normalized series_key so it is always safe as a
// single Go 1.22 ServeMux URL path segment (even for names containing '/', '.', '?', '%', '#').
func EncodeSeriesURLKey(seriesKey string) string {
	norm := seriesseq.NormalizeSeriesKey(seriesKey)
	if norm == "" {
		return ""
	}
	needsEncoding := false
	for _, r := range norm {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			needsEncoding = true
			break
		}
	}
	if !needsEncoding {
		return norm
	}
	return seriesB64Prefix + base64.RawURLEncoding.EncodeToString([]byte(norm))
}

// DecodeSeriesURLKey decodes either an EncodeSeriesURLKey token (~b64~...) or a
// plain URL-decoded series key/name into its canonical normalized series_key.
func DecodeSeriesURLKey(param string) string {
	raw := strings.TrimSpace(param)
	if strings.HasPrefix(raw, seriesB64Prefix) {
		if decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, seriesB64Prefix)); err == nil {
			return seriesseq.NormalizeSeriesKey(string(decoded))
		}
	}
	return seriesseq.NormalizeSeriesKey(raw)
}

type shelvedSeriesRow struct {
	author      string
	title       string
	subtitle    string
	series      string
	seriesIndex string
	audibleASIN string
}

// ListSeries aggregates active shelved books with a non-empty series field into
// SeriesSummary records enriched with Stage 6 watchlist & Audible catalog diff counts.
func (s *Store) ListSeries(ctx context.Context, filter SeriesFilter) ([]SeriesSummary, SeriesCounts, int, error) {
	const q = `
SELECT author, title, subtitle, series, series_index, audible_asin
FROM books
WHERE disposition = 'shelved' AND TRIM(series) != ''`

	rows, err := s.readDB.QueryContext(ctx, q)
	if err != nil {
		return nil, SeriesCounts{}, 0, fmt.Errorf("querying shelved series books: %w", err)
	}
	defer rows.Close()

	grouped := make(map[string][]shelvedSeriesRow)
	for rows.Next() {
		var r shelvedSeriesRow
		if err := rows.Scan(&r.author, &r.title, &r.subtitle, &r.series, &r.seriesIndex, &r.audibleASIN); err != nil {
			return nil, SeriesCounts{}, 0, fmt.Errorf("scanning shelved series book: %w", err)
		}
		key := seriesseq.NormalizeSeriesKey(r.series)
		if key == "" {
			continue
		}
		grouped[key] = append(grouped[key], r)
	}
	if err := rows.Err(); err != nil {
		return nil, SeriesCounts{}, 0, fmt.Errorf("iterating shelved series books: %w", err)
	}

	watchesMap, err := s.listAllSeriesWatchesMap(ctx)
	if err != nil {
		return nil, SeriesCounts{}, 0, err
	}
	catalogMap, err := s.listAllSeriesCatalogEntriesMap(ctx)
	if err != nil {
		return nil, SeriesCounts{}, 0, err
	}
	ignoredMap, err := s.listAllSeriesIgnoredEntriesMap(ctx)
	if err != nil {
		return nil, SeriesCounts{}, 0, err
	}

	refTime := filter.ReferenceTime
	if refTime.IsZero() {
		refTime = time.Now().UTC()
	}
	diffOpts := SeriesDetailOptions{
		IncludeNovellas:  filter.IncludeNovellas,
		IncludeOmnibuses: filter.IncludeOmnibuses,
		IncludeIgnored:   filter.IncludeIgnored,
		ReferenceTime:    refTime,
	}

	var (
		all    = make([]SeriesSummary, 0, len(grouped))
		counts SeriesCounts
	)
	for key, items := range grouped {
		sum := buildSeriesSummaryFromRows(key, items)
		if w, ok := watchesMap[key]; ok {
			applySeriesWatchToSummary(&sum, w)
		}
		if catEntries := catalogMap[key]; len(catEntries) > 0 {
			diff := computeSeriesCatalogDiff(sum.DisplayName, items, catEntries, ignoredMap[key], diffOpts)
			applyCatalogDiffToSummary(&sum, diff)
		}

		counts.AllSeries++
		if sum.Watched {
			counts.Watched++
		}
		if sum.AudibleMissingCount > 0 || sum.AudibleUpcomingCount > 0 {
			counts.MissingOrUpcoming++
		}
		switch sum.Status {
		case SeriesStatusHasGaps:
			counts.HasGaps++
		case SeriesStatusComplete:
			counts.Complete++
		case SeriesStatusUnnumberedOnly:
			counts.UnnumberedOnly++
		}
		all = append(all, sum)
	}

	statusFilter := normalizeSeriesStatusFilter(filter.Status)
	searchLower := strings.ToLower(strings.TrimSpace(filter.Search))

	filtered := make([]SeriesSummary, 0, len(all))
	for _, sum := range all {
		switch statusFilter {
		case "", "all":
		case "watched":
			if !sum.Watched {
				continue
			}
		case "missing":
			if sum.AudibleMissingCount == 0 && sum.AudibleUpcomingCount == 0 {
				continue
			}
		default:
			if string(sum.Status) != statusFilter {
				continue
			}
		}
		if searchLower != "" && !seriesMatchesSearch(sum, searchLower) {
			continue
		}
		filtered = append(filtered, sum)
	}

	sortSeriesSummaries(filtered, filter.SortBy, filter.SortDir)

	matchedTotal := len(filtered)
	if filter.Offset >= matchedTotal {
		return []SeriesSummary{}, counts, matchedTotal, nil
	}
	start := max(0, filter.Offset)
	end := matchedTotal
	if filter.Limit > 0 && start+filter.Limit < end {
		end = start + filter.Limit
	}
	return filtered[start:end], counts, matchedTotal, nil
}

// GetSeriesDetail loads all shelved books belonging to seriesKeyOrParam with default
// omnibus/ignored hiding (Stage 5 backward-compatible signature).
func (s *Store) GetSeriesDetail(ctx context.Context, seriesKeyOrParam string, includeNovellas bool) (SeriesDetail, error) {
	return s.GetSeriesDetailWithOptions(ctx, seriesKeyOrParam, SeriesDetailOptions{
		IncludeNovellas: includeNovellas,
	})
}

// GetSeriesDetailWithOptions loads all shelved books for seriesKeyOrParam, merges
// Stage 6 Audible catalog diff entries, deduplicates against Stage 5 missing slots,
// and returns naturally ordered rows honoring visibility toggles.
func (s *Store) GetSeriesDetailWithOptions(ctx context.Context, seriesKeyOrParam string, opts SeriesDetailOptions) (SeriesDetail, error) {
	targetKey := DecodeSeriesURLKey(seriesKeyOrParam)
	if targetKey == "" {
		return SeriesDetail{}, fmt.Errorf("%w: series key is required", ErrInvalidInput)
	}
	if opts.ReferenceTime.IsZero() {
		opts.ReferenceTime = time.Now().UTC()
	}

	books, err := s.queryShelvedBooksForSeriesKey(ctx, targetKey)
	if err != nil {
		return SeriesDetail{}, err
	}
	if len(books) == 0 {
		return SeriesDetail{}, fmt.Errorf("series %q: %w", targetKey, ErrNotFound)
	}

	rows := make([]shelvedSeriesRow, len(books))
	for i, b := range books {
		rows[i] = shelvedSeriesRow{
			author:      b.Author,
			title:       b.Title,
			subtitle:    b.Subtitle,
			series:      b.Series,
			seriesIndex: b.SeriesIndex,
			audibleASIN: b.AudibleASIN,
		}
	}
	summary := buildSeriesSummaryFromRows(targetKey, rows)

	if watch, wErr := s.GetSeriesWatch(ctx, targetKey); wErr == nil {
		applySeriesWatchToSummary(&summary, watch)
	}
	catEntries, _ := s.ListSeriesCatalogEntries(ctx, targetKey)
	ignoredEntries, _ := s.ListSeriesIgnoredEntries(ctx, targetKey)

	diff := computeSeriesCatalogDiff(summary.DisplayName, rows, catEntries, ignoredEntries, opts)
	applyCatalogDiffToSummary(&summary, diff)

	type sortableItem struct {
		item       SeriesDetailItem
		unnumbered bool
		sortKey    float64
		subOrder   int
		kindRank   int // 0=owned, 1=audible, 2=missing
		covLen     int
		titleRaw   string
		tieID      string
	}

	entries := make([]sortableItem, 0, len(books)+len(diff.visibleItems)+len(summary.MissingSlots))
	hiddenNovellas := diff.hiddenNovellaCount

	for i := range books {
		b := books[i]
		seq := seriesseq.ParseSeriesSequenceWithFallback(b.SeriesIndex, b.Title, b.Subtitle, b.Series)
		if !opts.IncludeNovellas && seq.IsNovellaOrPrequel() {
			hiddenNovellas++
			continue
		}
		bCopy := b
		entries = append(entries, sortableItem{
			item: SeriesDetailItem{
				Kind:     SeriesItemOwned,
				Sequence: seq,
				Book:     &bCopy,
			},
			unnumbered: seq.IsUnnumbered,
			sortKey:    seq.SortKey,
			subOrder:   seq.SubOrder,
			kindRank:   0,
			covLen:     len(seq.CoveredInts),
			titleRaw:   b.Title,
			tieID:      b.ForgeID,
		})
	}

	for _, ae := range diff.visibleItems {
		ceCopy := ae.entry
		entries = append(entries, sortableItem{
			item: SeriesDetailItem{
				Kind:          SeriesItemAudible,
				Sequence:      ae.seq,
				CatalogEntry:  &ceCopy,
				EntryKey:      ae.entryKey,
				IsUpcoming:    ae.isUpcoming,
				IsIgnored:     ae.isIgnored,
				IgnoredReason: ae.ignoredReason,
			},
			unnumbered: ae.seq.IsUnnumbered,
			sortKey:    ae.seq.SortKey,
			subOrder:   ae.seq.SubOrder,
			kindRank:   1,
			covLen:     len(ae.seq.CoveredInts),
			titleRaw:   ae.entry.Title,
			tieID:      ae.entry.ASIN,
		})
	}

	// Seamless merge with Stage 5 local missing slots: only render generic "Missing: Book N"
	// when Audible did NOT already supply a known catalog entry for slot N.
	for _, slot := range summary.MissingSlots {
		if diff.audibleCoveredMissingSlots[slot] {
			continue
		}
		entries = append(entries, sortableItem{
			item: SeriesDetailItem{
				Kind:          SeriesItemMissing,
				MissingNumber: slot,
				MissingLabel:  fmt.Sprintf("Missing: Book %d", slot),
			},
			unnumbered: false,
			sortKey:    float64(slot),
			kindRank:   2,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.unnumbered != b.unnumbered {
			return !a.unnumbered
		}
		if !a.unnumbered && a.sortKey != b.sortKey {
			return a.sortKey < b.sortKey
		}
		if a.subOrder != b.subOrder {
			return a.subOrder < b.subOrder
		}
		if a.kindRank != b.kindRank {
			return a.kindRank < b.kindRank
		}
		if a.covLen != b.covLen {
			return a.covLen < b.covLen
		}
		if cmp := CompareIgnoreArticle(a.titleRaw, b.titleRaw); cmp != 0 {
			return cmp < 0
		}
		return a.tieID < b.tieID
	})

	items := make([]SeriesDetailItem, len(entries))
	for i := range entries {
		items[i] = entries[i].item
	}

	return SeriesDetail{
		Summary:            summary,
		IncludeNovellas:    opts.IncludeNovellas,
		IncludeOmnibuses:   opts.IncludeOmnibuses,
		IncludeIgnored:     opts.IncludeIgnored,
		HiddenNovellaCount: hiddenNovellas,
		HiddenOmnibusCount: diff.hiddenOmnibusCount,
		HiddenIgnoredCount: diff.hiddenIgnoredCount,
		Items:              items,
	}, nil
}

type diffAudibleItem struct {
	entry         SeriesCatalogEntry
	seq           seriesseq.ParsedSequence
	entryKey      string
	isUpcoming    bool
	isIgnored     bool
	ignoredReason string
	isOmnibus     bool
	isNovellaPreq bool
}

type seriesCatalogDiffResult struct {
	totalCatalog               int
	missingCount               int
	upcomingCount              int
	ignoredCount               int
	hiddenNovellaCount         int
	hiddenOmnibusCount         int
	hiddenIgnoredCount         int
	audibleCoveredMissingSlots map[int]bool
	visibleItems               []diffAudibleItem
}

type ownedSlotRecord struct {
	titleNorm string
	isOmnibus bool
}

func computeSeriesCatalogDiff(
	seriesDisplayName string,
	ownedRows []shelvedSeriesRow,
	catalogEntries []SeriesCatalogEntry,
	ignoredMap map[string]SeriesIgnoredEntry,
	opts SeriesDetailOptions,
) seriesCatalogDiffResult {
	res := seriesCatalogDiffResult{
		totalCatalog:               len(catalogEntries),
		audibleCoveredMissingSlots: make(map[int]bool),
	}
	if len(catalogEntries) == 0 {
		return res
	}

	ownedASINs := make(map[string]bool, len(ownedRows))
	ownedSlots := make(map[int][]ownedSlotRecord)
	ownedNovellaSeqs := make(map[int][]string) // round(sortKey * 1000) -> []titleNorm
	ownedTitles := make(map[string][]seriesseq.ParsedSequence)

	for _, r := range ownedRows {
		if a := strings.ToUpper(strings.TrimSpace(r.audibleASIN)); a != "" {
			ownedASINs[a] = true
		}
		seq := seriesseq.ParseSeriesSequenceWithFallback(r.seriesIndex, r.title, r.subtitle, r.series)
		titleNorm := seriesseq.NormalizeSeriesBookTitle(r.title, seriesDisplayName)
		if titleNorm != "" {
			ownedTitles[titleNorm] = append(ownedTitles[titleNorm], seq)
		}
		for _, n := range seq.CoveredInts {
			ownedSlots[n] = append(ownedSlots[n], ownedSlotRecord{
				titleNorm: titleNorm,
				isOmnibus: seq.IsOmnibus,
			})
		}
		if seq.IsNovellaOrPrequel() && !seq.IsUnnumbered {
			k := int(math.Round(seq.SortKey * 1000))
			ownedNovellaSeqs[k] = append(ownedNovellaSeqs[k], titleNorm)
		}
	}

	todayUTC := opts.ReferenceTime.UTC().Format("2006-01-02")
	unowned := make([]diffAudibleItem, 0, len(catalogEntries))

	for _, ce := range catalogEntries {
		ceSeq := seriesseq.ParseSeriesSequenceWithFallback(ce.SequenceRaw, ce.Title, ce.Subtitle, seriesDisplayName)
		isOmnibus := ce.IsOmnibus || ceSeq.IsOmnibus || seriesseq.HasOmnibusTitleMarker(ce.Title, ce.Subtitle)
		isNovellaPreq := (ce.IsNovella || ce.IsPrequel || ceSeq.IsNovellaOrPrequel()) && !isOmnibus
		ceTitleNorm := seriesseq.NormalizeSeriesBookTitle(ce.Title, seriesDisplayName)

		if isCatalogEntryOwned(ce, ceSeq, ceTitleNorm, isOmnibus, isNovellaPreq, seriesDisplayName, ownedASINs, ownedSlots, ownedNovellaSeqs, ownedTitles) {
			continue
		}

		ek := CanonicalSeriesEntryKey(ce.ASIN, ce.Title)
		ignEntry, isIgnored := ignoredMap[ek]
		if !isIgnored && ce.ASIN != "" {
			if alt, ok := ignoredMap[strings.ToUpper(strings.TrimSpace(ce.ASIN))]; ok {
				ignEntry = alt
				isIgnored = true
			}
		}

		unowned = append(unowned, diffAudibleItem{
			entry:         ce,
			seq:           ceSeq,
			entryKey:      ek,
			isUpcoming:    isFutureReleaseDate(ce.ReleaseDate, todayUTC),
			isIgnored:     isIgnored,
			ignoredReason: ignEntry.Reason,
			isOmnibus:     isOmnibus,
			isNovellaPreq: isNovellaPreq,
		})
	}

	// Deduplicate multiple Audible editions of the same unowned book (same single
	// integer slot + compatible normalized title) so regional re-issues don't double-count.
	unowned = deduplicateUnownedAudibleItems(unowned, seriesDisplayName)

	for _, it := range unowned {
		// Record every integer slot that Audible knows about (even if ignored or hidden),
		// unless it's a hidden omnibus box set that doesn't represent one single missing book.
		if !it.isOmnibus {
			for _, n := range it.seq.CoveredInts {
				res.audibleCoveredMissingSlots[n] = true
			}
		}
		if it.isIgnored {
			res.ignoredCount++
			if !opts.IncludeIgnored {
				res.hiddenIgnoredCount++
				continue
			}
		}
		if it.isOmnibus && !opts.IncludeOmnibuses {
			res.hiddenOmnibusCount++
			continue
		}
		if it.isNovellaPreq && !opts.IncludeNovellas {
			res.hiddenNovellaCount++
			continue
		}
		if !it.isIgnored {
			if it.isUpcoming {
				res.upcomingCount++
			} else {
				res.missingCount++
			}
		}
		res.visibleItems = append(res.visibleItems, it)
	}

	return res
}

func isCatalogEntryOwned(
	ce SeriesCatalogEntry,
	ceSeq seriesseq.ParsedSequence,
	ceTitleNorm string,
	isOmnibus bool,
	isNovellaPreq bool,
	seriesDisplayName string,
	ownedASINs map[string]bool,
	ownedSlots map[int][]ownedSlotRecord,
	ownedNovellaSeqs map[int][]string,
	ownedTitles map[string][]seriesseq.ParsedSequence,
) bool {
	// (a) Exact ASIN match.
	if a := strings.ToUpper(strings.TrimSpace(ce.ASIN)); a != "" && ownedASINs[a] {
		return true
	}

	// (b) Covered sequence slot match (including owned omnibus covering individual 1..3
	// AND suppressing an Audible omnibus/box-set when user owns all constituent integer books).
	if len(ceSeq.CoveredInts) > 0 {
		allSlotsOwned := true
		for _, n := range ceSeq.CoveredInts {
			if len(ownedSlots[n]) == 0 {
				allSlotsOwned = false
				break
			}
		}
		if allSlotsOwned {
			if isOmnibus {
				// User already owns every constituent book in this Audible omnibus/box set.
				return true
			}
			slotRecs := ownedSlots[ceSeq.CoveredInts[0]]
			for _, rec := range slotRecs {
				if rec.isOmnibus || titlesCompatibleForSeriesSlot(rec.titleNorm, ceTitleNorm, seriesDisplayName) {
					return true
				}
			}
		}
	} else if isNovellaPreq && !ceSeq.IsUnnumbered {
		k := int(math.Round(ceSeq.SortKey * 1000))
		for _, ownedStem := range ownedNovellaSeqs[k] {
			if titlesCompatibleForSeriesSlot(ownedStem, ceTitleNorm, seriesDisplayName) {
				return true
			}
		}
	}

	// (c) Normalized title match (when sequences do not explicitly conflict).
	if len([]rune(ceTitleNorm)) >= 3 {
		if seqs, ok := ownedTitles[ceTitleNorm]; ok {
			for _, oSeq := range seqs {
				if !sequencesConflict(oSeq, ceSeq) {
					return true
				}
			}
		}
	}
	return false
}

func sequencesConflict(a, b seriesseq.ParsedSequence) bool {
	if len(a.CoveredInts) == 1 && len(b.CoveredInts) == 1 && a.CoveredInts[0] != b.CoveredInts[0] {
		return true
	}
	return false
}

func titlesCompatibleForSeriesSlot(ownedStem, catalogStem, seriesDisplayName string) bool {
	if ownedStem == "" || catalogStem == "" {
		return true
	}
	if ownedStem == catalogStem {
		return true
	}
	if strings.Contains(ownedStem, catalogStem) || strings.Contains(catalogStem, ownedStem) {
		return true
	}
	// If local title is just the series name / placeholder (e.g. "Cradle" or "Book 1"), trust the sequence slot.
	seriesNorm := seriesseq.NormalizeSeriesBookTitle(seriesDisplayName, "")
	if ownedStem == seriesNorm || catalogStem == seriesNorm {
		return true
	}
	tokA := strings.Fields(ownedStem)
	tokB := strings.Fields(catalogStem)
	if len(tokA) == 0 || len(tokB) == 0 {
		return true
	}
	setA := make(map[string]struct{}, len(tokA))
	for _, t := range tokA {
		setA[t] = struct{}{}
	}
	inter := 0
	for _, t := range tokB {
		if _, ok := setA[t]; ok {
			inter++
		}
	}
	dice := (2.0 * float64(inter)) / float64(len(setA)+len(tokB))
	return dice >= 0.55
}

func deduplicateUnownedAudibleItems(items []diffAudibleItem, seriesDisplayName string) []diffAudibleItem {
	if len(items) <= 1 {
		return items
	}
	out := make([]diffAudibleItem, 0, len(items))
	for _, cand := range items {
		candTitle := seriesseq.NormalizeSeriesBookTitle(cand.entry.Title, seriesDisplayName)
		merged := false
		for i := range out {
			existing := out[i]
			if existing.isOmnibus != cand.isOmnibus || existing.isNovellaPreq != cand.isNovellaPreq {
				continue
			}
			sameSlot := len(existing.seq.CoveredInts) == 1 && len(cand.seq.CoveredInts) == 1 &&
				existing.seq.CoveredInts[0] == cand.seq.CoveredInts[0]
			exTitle := seriesseq.NormalizeSeriesBookTitle(existing.entry.Title, seriesDisplayName)
			if sameSlot && candTitle != "" && exTitle == candTitle {
				// Prefer non-ignored, non-upcoming, or fuller runtime metadata.
				if (existing.isIgnored && !cand.isIgnored) ||
					(existing.isIgnored == cand.isIgnored && cand.entry.RuntimeMinutes > existing.entry.RuntimeMinutes) {
					out[i] = cand
				}
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, cand)
		}
	}
	return out
}

func isFutureReleaseDate(releaseDate, todayUTC string) bool {
	s := strings.TrimSpace(releaseDate)
	if len(s) < 10 {
		return false
	}
	datePart := s[:10]
	if datePart[4] != '-' || datePart[7] != '-' {
		return false
	}
	return datePart > todayUTC
}

func applySeriesWatchToSummary(sum *SeriesSummary, w SeriesWatch) {
	sum.Watched = w.Watched
	sum.AudibleSeriesID = w.AudibleSeriesID
	sum.AudibleRegion = w.AudibleRegion
	sum.LastCheckedAt = w.LastCheckedAt
	sum.LastError = w.LastError
}

func applyCatalogDiffToSummary(sum *SeriesSummary, diff seriesCatalogDiffResult) {
	sum.AudibleTotalCount = diff.totalCatalog
	sum.AudibleMissingCount = diff.missingCount
	sum.AudibleUpcomingCount = diff.upcomingCount
	sum.AudibleIgnoredCount = diff.ignoredCount
}

func (s *Store) queryShelvedBooksForSeriesKey(ctx context.Context, targetKey string) ([]Book, error) {
	firstTok := targetKey
	if sp := strings.IndexByte(targetKey, ' '); sp > 0 {
		firstTok = targetKey[:sp]
	}
	pattern := "%" + firstTok + "%"

	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT `+bookColumns+`
		FROM books
		WHERE disposition = 'shelved' AND TRIM(series) != '' AND LOWER(series) LIKE ?`,
		pattern,
	)
	if err != nil {
		return nil, fmt.Errorf("querying shelved books for series %q: %w", targetKey, err)
	}
	defer rows.Close()

	candidates, err := scanBooks(rows)
	if err != nil {
		return nil, err
	}
	out := make([]Book, 0, len(candidates))
	for _, b := range candidates {
		if seriesseq.NormalizeSeriesKey(b.Series) == targetKey {
			out = append(out, b)
		}
	}
	return out, nil
}

func buildSeriesSummaryFromRows(key string, items []shelvedSeriesRow) SeriesSummary {
	nameCounts := make(map[string]int)
	authorCounts := make(map[string]int)
	parsed := make([]seriesseq.ParsedSequence, len(items))

	integerOwned := 0
	novellaCount := 0
	unnumberedCount := 0

	for i, it := range items {
		if name := strings.TrimSpace(it.series); name != "" {
			nameCounts[name]++
		}
		if auth := strings.TrimSpace(it.author); auth != "" {
			authorCounts[auth]++
		}
		seq := seriesseq.ParseSeriesSequenceWithFallback(it.seriesIndex, it.title, it.subtitle, it.series)
		parsed[i] = seq
		switch {
		case len(seq.CoveredInts) > 0:
			integerOwned++
		case seq.IsNovellaOrPrequel():
			novellaCount++
		default:
			unnumberedCount++
		}
	}

	displayName := pickCanonicalSeriesName(nameCounts, key)
	authors, primaryAuthor := summarizeSeriesAuthors(authorCounts)
	minInt, maxInt, coveredCount, missing := seriesseq.ComputeSeriesGaps(parsed)

	status := SeriesStatusUnnumberedOnly
	if maxInt >= 1 {
		if len(missing) > 0 {
			status = SeriesStatusHasGaps
		} else {
			status = SeriesStatusComplete
		}
	}

	return SeriesSummary{
		SeriesKey:         key,
		SeriesURLKey:      EncodeSeriesURLKey(key),
		DisplayName:       displayName,
		PrimaryAuthor:     primaryAuthor,
		Authors:           authors,
		OwnedCount:        len(items),
		IntegerOwnedCount: integerOwned,
		CoveredIntCount:   coveredCount,
		NovellaCount:      novellaCount,
		UnnumberedCount:   unnumberedCount,
		MinInt:            minInt,
		MaxInt:            maxInt,
		MissingSlots:      missing,
		GapCount:          len(missing),
		Status:            status,
	}
}

func pickCanonicalSeriesName(counts map[string]int, fallback string) string {
	type cand struct {
		name      string
		count     int
		mixedCase bool
	}
	list := make([]cand, 0, len(counts))
	for name, n := range counts {
		list = append(list, cand{
			name:      name,
			count:     n,
			mixedCase: hasMixedCase(name),
		})
	}
	if len(list) == 0 {
		return fallback
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		if list[i].mixedCase != list[j].mixedCase {
			return list[i].mixedCase
		}
		return list[i].name < list[j].name
	})
	return list[0].name
}

func hasMixedCase(s string) bool {
	hasUpper, hasLower := false, false
	for _, r := range s {
		if unicode.IsUpper(r) {
			hasUpper = true
		} else if unicode.IsLower(r) {
			hasLower = true
		}
		if hasUpper && hasLower {
			return true
		}
	}
	return false
}

func summarizeSeriesAuthors(counts map[string]int) (authors []string, primary string) {
	type pair struct {
		name  string
		count int
	}
	list := make([]pair, 0, len(counts))
	for name, n := range counts {
		list = append(list, pair{name: name, count: n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return strings.ToLower(list[i].name) < strings.ToLower(list[j].name)
	})
	authors = make([]string, len(list))
	for i, p := range list {
		authors[i] = p.name
	}
	switch len(authors) {
	case 0:
		primary = ""
	case 1:
		primary = authors[0]
	case 2:
		primary = authors[0] + ", " + authors[1]
	default:
		primary = fmt.Sprintf("%s +%d more", authors[0], len(authors)-1)
	}
	return authors, primary
}

func normalizeSeriesStatusFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "watched":
		return "watched"
	case "missing", "missing_audible", "new_releases":
		return "missing"
	case "has_gaps", "gaps":
		return string(SeriesStatusHasGaps)
	case "complete":
		return string(SeriesStatusComplete)
	case "unnumbered_only", "unnumbered":
		return string(SeriesStatusUnnumberedOnly)
	default:
		return "all"
	}
}

func seriesMatchesSearch(sum SeriesSummary, qLower string) bool {
	if strings.Contains(strings.ToLower(sum.DisplayName), qLower) ||
		strings.Contains(sum.SeriesKey, qLower) {
		return true
	}
	for _, a := range sum.Authors {
		if strings.Contains(strings.ToLower(a), qLower) {
			return true
		}
	}
	return false
}

func sortSeriesSummaries(list []SeriesSummary, sortBy, sortDir string) {
	sb := strings.ToLower(strings.TrimSpace(sortBy))
	switch sb {
	case "gaps":
		sort.Slice(list, func(i, j int) bool {
			gi := list[i].GapCount + list[i].AudibleMissingCount + list[i].AudibleUpcomingCount
			gj := list[j].GapCount + list[j].AudibleMissingCount + list[j].AudibleUpcomingCount
			if gi != gj {
				return gi > gj
			}
			if list[i].OwnedCount != list[j].OwnedCount {
				return list[i].OwnedCount > list[j].OwnedCount
			}
			if cmp := CompareIgnoreArticle(list[i].DisplayName, list[j].DisplayName); cmp != 0 {
				return cmp < 0
			}
			return list[i].SeriesKey < list[j].SeriesKey
		})
	case "owned":
		sort.Slice(list, func(i, j int) bool {
			if list[i].OwnedCount != list[j].OwnedCount {
				return list[i].OwnedCount > list[j].OwnedCount
			}
			if list[i].GapCount != list[j].GapCount {
				return list[i].GapCount > list[j].GapCount
			}
			if cmp := CompareIgnoreArticle(list[i].DisplayName, list[j].DisplayName); cmp != 0 {
				return cmp < 0
			}
			return list[i].SeriesKey < list[j].SeriesKey
		})
	default:
		desc := sb == "name_desc" || strings.EqualFold(strings.TrimSpace(sortDir), "desc")
		sort.Slice(list, func(i, j int) bool {
			if cmp := CompareIgnoreArticle(list[i].DisplayName, list[j].DisplayName); cmp != 0 {
				if desc {
					return cmp > 0
				}
				return cmp < 0
			}
			if desc {
				return list[i].SeriesKey > list[j].SeriesKey
			}
			return list[i].SeriesKey < list[j].SeriesKey
		})
	}
}
