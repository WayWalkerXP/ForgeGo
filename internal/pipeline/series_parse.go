package pipeline

import (
	"github.com/waywalkerxp/forgego/internal/seriesseq"
	"github.com/waywalkerxp/forgego/internal/store"
)

// ParsedSequence describes the parsed series position for an audiobook entry.
type ParsedSequence = seriesseq.ParsedSequence

// NormalizeSeriesKey computes the canonical trimmed, case-folded, whitespace-collapsed
// key used for offline series grouping.
func NormalizeSeriesKey(raw string) string {
	return seriesseq.NormalizeSeriesKey(raw)
}

// ParseSeriesSequence parses a raw series_sequence / series_index string into
// structured integer, omnibus range, novella/prequel, or unnumbered metadata.
func ParseSeriesSequence(raw string) ParsedSequence {
	return seriesseq.ParseSeriesSequence(raw)
}

// ParseSeriesSequenceWithFallback parses rawSeq when present, or safely infers
// unambiguous explicit sequence markers from title/subtitle when rawSeq is blank.
func ParseSeriesSequenceWithFallback(rawSeq, title, subtitle, seriesName string) ParsedSequence {
	return seriesseq.ParseSeriesSequenceWithFallback(rawSeq, title, subtitle, seriesName)
}

// ParseBookSeriesSequence parses a store.Book's series position using its SeriesIndex
// with safe fallback extraction from Title/Subtitle when SeriesIndex is empty.
func ParseBookSeriesSequence(b store.Book) ParsedSequence {
	return seriesseq.ParseSeriesSequenceWithFallback(b.SeriesIndex, b.Title, b.Subtitle, b.Series)
}

// ComputeSeriesGaps computes minInt, maxInt (highest covered integer >= 1),
// distinct covered integer count, and missing integer slots in 1..maxInt.
func ComputeSeriesGaps(entries []ParsedSequence) (minInt int, maxInt int, coveredCount int, missing []int) {
	return seriesseq.ComputeSeriesGaps(entries)
}
