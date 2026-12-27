package store

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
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

// SeriesCounts summarizes live offline counts across all shelved series.
type SeriesCounts struct {
	AllSeries      int `json:"all_series"`
	HasGaps        int `json:"has_gaps"`
	Complete       int `json:"complete"`
	UnnumberedOnly int `json:"unnumbered_only"`
}

// SeriesFilter narrows and sorts offline series summaries.
type SeriesFilter struct {
	Status string // "" / "all" | "has_gaps" | "complete" | "unnumbered_only"
	Search string // matches series name or any contributing author
	SortBy string // "" / "name" | "gaps" | "owned"
	Limit  int
	Offset int
}

// SeriesSummary describes one grouped shelved series and its offline gap analysis.
type SeriesSummary struct {
	SeriesKey         string       `json:"series_key"`
	SeriesURLKey      string       `json:"series_url_key"`
	DisplayName       string       `json:"display_name"`
	PrimaryAuthor     string       `json:"primary_author"`
	Authors           []string     `json:"authors"`
	OwnedCount        int          `json:"owned_count"`
	IntegerOwnedCount int          `json:"integer_owned_count"`
	CoveredIntCount   int          `json:"covered_int_count"`
	NovellaCount      int          `json:"novella_count"`
	UnnumberedCount   int          `json:"unnumbered_count"`
	MinInt            int          `json:"min_int"`
	MaxInt            int          `json:"max_int"`
	MissingSlots      []int        `json:"missing_slots"`
	GapCount          int          `json:"gap_count"`
	Status            SeriesStatus `json:"status"`
}

// SeriesItemKind distinguishes an owned shelved book row from a synthetic missing integer slot.
type SeriesItemKind string

const (
	SeriesItemOwned   SeriesItemKind = "owned"
	SeriesItemMissing SeriesItemKind = "missing"
)

// SeriesDetailItem represents one row in an expanded series listing.
type SeriesDetailItem struct {
	Kind          SeriesItemKind           `json:"kind"`
	Sequence      seriesseq.ParsedSequence `json:"sequence,omitempty"`
	Book          *Book                    `json:"book,omitempty"`
	MissingNumber int                      `json:"missing_number,omitempty"`
	MissingLabel  string                   `json:"missing_label,omitempty"`
}

// SeriesDetail combines a series summary with its naturally ordered owned books
// interleaved with explicit synthetic missing-slot rows.
type SeriesDetail struct {
	Summary            SeriesSummary      `json:"summary"`
	IncludeNovellas    bool               `json:"include_novellas"`
	HiddenNovellaCount int                `json:"hidden_novella_count"`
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
}

// ListSeries aggregates active shelved books with a non-empty series field into
// offline SeriesSummary records with live chip counts, search, status filtering,
// sorting, and optional pagination.
func (s *Store) ListSeries(ctx context.Context, filter SeriesFilter) ([]SeriesSummary, SeriesCounts, int, error) {
	const q = `
SELECT author, title, subtitle, series, series_index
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
		if err := rows.Scan(&r.author, &r.title, &r.subtitle, &r.series, &r.seriesIndex); err != nil {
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

	var (
		all    = make([]SeriesSummary, 0, len(grouped))
		counts SeriesCounts
	)
	for key, items := range grouped {
		sum := buildSeriesSummaryFromRows(key, items)
		counts.AllSeries++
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
		if statusFilter != "" && statusFilter != "all" && string(sum.Status) != statusFilter {
			continue
		}
		if searchLower != "" && !seriesMatchesSearch(sum, searchLower) {
			continue
		}
		filtered = append(filtered, sum)
	}

	sortSeriesSummaries(filtered, filter.SortBy)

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

// GetSeriesDetail loads all shelved books belonging to seriesKeyOrParam, sorts them
// naturally by parsed sequence, and interleaves synthetic MissingSlot rows for each
// missing integer in 1..max_int. When includeNovellas is false, fractional novellas
// and 0-prequels are excluded from Items and counted in HiddenNovellaCount.
func (s *Store) GetSeriesDetail(ctx context.Context, seriesKeyOrParam string, includeNovellas bool) (SeriesDetail, error) {
	targetKey := DecodeSeriesURLKey(seriesKeyOrParam)
	if targetKey == "" {
		return SeriesDetail{}, fmt.Errorf("%w: series key is required", ErrInvalidInput)
	}

	// Fast indexed lookup using LOWER(TRIM(series)) = ?, then fallback scan if whitespace
	// differences exist (e.g. "Mistborn  Era 1" vs "mistborn era 1").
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
		}
	}
	summary := buildSeriesSummaryFromRows(targetKey, rows)

	type sortableItem struct {
		item       SeriesDetailItem
		unnumbered bool
		sortKey    float64
		subOrder   int
		isMissing  bool
		covLen     int
		titleLower string
		forgeID    string
	}

	entries := make([]sortableItem, 0, len(books)+len(summary.MissingSlots))
	hiddenNovellas := 0

	for i := range books {
		b := books[i]
		seq := seriesseq.ParseSeriesSequenceWithFallback(b.SeriesIndex, b.Title, b.Subtitle, b.Series)
		if !includeNovellas && seq.IsNovellaOrPrequel() {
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
			covLen:     len(seq.CoveredInts),
			titleLower: strings.ToLower(strings.TrimSpace(b.Title)),
			forgeID:    b.ForgeID,
		})
	}

	for _, slot := range summary.MissingSlots {
		entries = append(entries, sortableItem{
			item: SeriesDetailItem{
				Kind:          SeriesItemMissing,
				MissingNumber: slot,
				MissingLabel:  fmt.Sprintf("Missing: Book %d", slot),
			},
			unnumbered: false,
			sortKey:    float64(slot),
			isMissing:  true,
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
		if a.isMissing != b.isMissing {
			return !a.isMissing
		}
		if a.covLen != b.covLen {
			return a.covLen < b.covLen
		}
		if a.titleLower != b.titleLower {
			return a.titleLower < b.titleLower
		}
		return a.forgeID < b.forgeID
	})

	items := make([]SeriesDetailItem, len(entries))
	for i := range entries {
		items[i] = entries[i].item
	}

	return SeriesDetail{
		Summary:            summary,
		IncludeNovellas:    includeNovellas,
		HiddenNovellaCount: hiddenNovellas,
		Items:              items,
	}, nil
}

func (s *Store) queryShelvedBooksForSeriesKey(ctx context.Context, targetKey string) ([]Book, error) {
	// Query via case-insensitive LIKE on first token or exact lowercase match, then
	// verify NormalizeSeriesKey(b.Series) == targetKey in Go so double-spaced series
	// names like "The  Expanse" are always included alongside "The Expanse".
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

func sortSeriesSummaries(list []SeriesSummary, sortBy string) {
	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "gaps":
		sort.Slice(list, func(i, j int) bool {
			if list[i].GapCount != list[j].GapCount {
				return list[i].GapCount > list[j].GapCount
			}
			if list[i].OwnedCount != list[j].OwnedCount {
				return list[i].OwnedCount > list[j].OwnedCount
			}
			return strings.ToLower(list[i].DisplayName) < strings.ToLower(list[j].DisplayName)
		})
	case "owned":
		sort.Slice(list, func(i, j int) bool {
			if list[i].OwnedCount != list[j].OwnedCount {
				return list[i].OwnedCount > list[j].OwnedCount
			}
			if list[i].GapCount != list[j].GapCount {
				return list[i].GapCount > list[j].GapCount
			}
			return strings.ToLower(list[i].DisplayName) < strings.ToLower(list[j].DisplayName)
		})
	default:
		sort.Slice(list, func(i, j int) bool {
			li, lj := strings.ToLower(list[i].DisplayName), strings.ToLower(list[j].DisplayName)
			if li != lj {
				return li < lj
			}
			return list[i].SeriesKey < list[j].SeriesKey
		})
	}
}
