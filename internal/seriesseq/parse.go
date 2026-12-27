// Package seriesseq parses real-world audiobook series sequence strings
// (standard integers, omnibus/box-set ranges, novellas, prequels, and unnumbered
// entries) and computes offline internal integer gaps without external lookups.
package seriesseq

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	// maxReasonableBookNum guards against publication years (e.g., 1999-2004)
	// accidentally stored in series_index being treated as book numbers.
	maxReasonableBookNum = 500
	// maxOmnibusSpan caps range expansion so malformed strings cannot allocate huge slices.
	maxOmnibusSpan = 100
)

// ParsedSequence describes the normalized meaning of one book's series position.
type ParsedSequence struct {
	Raw               string  `json:"raw"`
	Display           string  `json:"display"`
	SortKey           float64 `json:"sort_key"`
	SubOrder          int     `json:"sub_order,omitempty"`
	CoveredInts       []int   `json:"covered_ints,omitempty"`
	IsInteger         bool    `json:"is_integer"`
	IsOmnibus         bool    `json:"is_omnibus"`
	IsNovella         bool    `json:"is_novella"`
	IsPrequel         bool    `json:"is_prequel"`
	IsUnnumbered      bool    `json:"is_unnumbered"`
	FromTitleFallback bool    `json:"from_title_fallback,omitempty"`
}

// IsNovellaOrPrequel reports whether this entry is a fractional novella (.5, 1.5, ...)
// or 0-prequel that does not cover any main positive integer slot.
func (p ParsedSequence) IsNovellaOrPrequel() bool {
	return (p.IsNovella || p.IsPrequel) && len(p.CoveredInts) == 0
}

// NormalizeSeriesKey computes the canonical grouping key for a series name
// (trimmed, case-folded, internal whitespace collapsed).
func NormalizeSeriesKey(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
}

var (
	seqOfTotalRe         = regexp.MustCompile(`(?i)\s+of\s+\d+\s*$`)
	seqEmbeddedPartRe    = regexp.MustCompile(`(?i)(?:^|\s*,\s*|\s+)\b(?:parts?|pt\.?)\s*(\d+)\b`)
	seqLeadingLabelRe    = regexp.MustCompile(`(?i)^(?:box\s*set|omnibus|collection|collected|complete|books?|bk\.?|vols?\.?|volumes?|parts?|pt\.?|episodes?|ep\.?|no\.?|number|#)\s*[:.\-]?\s*`)
	seqListSplitRe       = regexp.MustCompile(`(?i)\s*(?:,|&|\band\b|\+|/)\s*`)
	seqRangeWordRe       = regexp.MustCompile(`(?i)\s+(?:to|through|thru)\s+`)
	seqInnerLabelRe      = regexp.MustCompile(`(?i)^(?:books?|bk\.?|vols?\.?|volumes?|parts?|pt\.?|episodes?|ep\.?|no\.?|#)\s*`)
	titleFallbackRangeRe  = regexp.MustCompile(`(?i)\b(?:books?|bk\.?|vols?\.?|volumes?|omnibus|box\s*set)\s*[:#]?\s*(\d+(?:\.\d+)?\s*(?:[-–—]|to|through|thru)\s*\d+(?:\.\d+)?(?:\s*,\s*\d+(?:\.\d+)?)*)\b`)
	titleFallbackSingleRe = regexp.MustCompile(`(?i)(?:\b(?:books?|bk\.?|vol(?:ume)?\.?)\s+|#)(\d+(?:\.\d+)?)\b`)
	omnibusTitleMarkerRe  = regexp.MustCompile(`(?i)\b(?:box\s*set|boxset|omnibus|publisher'?s?\s+pack|complete\s+(?:series|trilogy|collection|quartet|duology)|collection:\s*books?|books?\s+\d+\s*[-–—]\s*\d+|vols?\.?\s*\d+\s*[-–—]\s*\d+|volumes?\s+\d+\s*[-–—]\s*\d+)\b`)
	bookTitleEditionRe    = regexp.MustCompile(`(?i)[\(\[]\s*(?:unabridged|abridged|(?:a\s+)?dramati[sz]ed(?:\s+adaptation|\s+edition)?|graphic\s*audio|full[\s-]*cast[^\)\]]*|audiobook|audio\s*book|books?\s+\d+(?:\.\d+)?(?:\s+of\s+\d+)?|vol(?:ume)?\.?\s*\d+(?:\.\d+)?|#\d+(?:\.\d+)?)\s*[\)\]]`)
	bookTitleTrailVolRe   = regexp.MustCompile(`(?i)[\s,:\-–—]+(?:(?:books?|bk\.?|vol(?:ume)?\.?|parts?|pt\.?)\s*\d+(?:\.\d+)?(?:\s+of\s+\d+)?|#\d+(?:\.\d+)?|unabridged|abridged|dramati[sz]ed\s+adaptation|audiobook)\s*$`)
)

// HasOmnibusTitleMarker reports whether title or subtitle contains box-set,
// omnibus, collection, or publisher's pack markers.
func HasOmnibusTitleMarker(title, subtitle string) bool {
	for _, s := range []string{title, subtitle} {
		if strings.TrimSpace(s) != "" && omnibusTitleMarkerRe.MatchString(s) {
			return true
		}
	}
	return false
}

// NormalizeSeriesBookTitle strips edition markers, leading "<Series>[, Book N]:"
// prefixes, trailing volume labels, punctuation, and leading articles for matching
// local owned titles against Audible catalog entries.
func NormalizeSeriesBookTitle(title, seriesName string) string {
	s := strings.TrimSpace(title)
	if s == "" {
		return ""
	}
	s = bookTitleEditionRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)

	seriesNorm := cleanAlphaNumWords(seriesName)
	if seriesNorm != "" {
		for _, sep := range []string{":", " — ", " – ", " - "} {
			if left, right, ok := strings.Cut(s, sep); ok {
				leftClean := cleanAlphaNumWords(bookTitleTrailVolRe.ReplaceAllString(left, ""))
				rightClean := cleanAlphaNumWords(right)
				if leftClean == seriesNorm && len([]rune(rightClean)) >= 3 {
					s = strings.TrimSpace(right)
					break
				}
			}
		}
	}

	for {
		next := strings.TrimSpace(bookTitleTrailVolRe.ReplaceAllString(s, ""))
		if next == s {
			break
		}
		s = next
	}
	s = cleanAlphaNumWords(s)
	for _, art := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(s, art) && len([]rune(strings.TrimPrefix(s, art))) >= 3 {
			s = strings.TrimPrefix(s, art)
			break
		}
	}
	return strings.TrimSpace(s)
}

func cleanAlphaNumWords(raw string) string {
	repl := strings.NewReplacer("’", "'", "‘", "'", "`", "'", "–", " ", "—", " ", "&", " and ")
	s := repl.Replace(strings.ToLower(strings.TrimSpace(raw)))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\'':
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// ParseSeriesSequence parses a raw series_sequence / series_index string cleanly.
func ParseSeriesSequence(raw string) ParsedSequence {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return unnumberedSeq(raw)
	}

	s := trimmed
	// Normalize Unicode dashes and strip wrapping parens/brackets.
	s = strings.NewReplacer("–", "-", "—", "-", "−", "-").Replace(s)
	s = strings.TrimSpace(strings.Trim(s, "()[]"))
	if s == "" {
		return unnumberedSeq(raw)
	}

	// Strip trailing "of N" (e.g. "2 of 5" -> "2", "Books 1-3 of 6" -> "Books 1-3").
	s = strings.TrimSpace(seqOfTotalRe.ReplaceAllString(s, ""))

	// Check for an embedded "Part N" / "Pt. N" modifier when accompanied by an outer
	// Book/Vol number (e.g. "Book 2, Part 1" -> Book 2 with SubOrder=1, NOT omnibus [1,2]).
	subOrder := 0
	lowerS := strings.ToLower(s)
	if !strings.HasPrefix(lowerS, "part") && !strings.HasPrefix(lowerS, "pt") {
		if loc := seqEmbeddedPartRe.FindStringSubmatchIndex(s); loc != nil && loc[0] > 0 {
			if pNum, err := strconv.Atoi(s[loc[2]:loc[3]]); err == nil && pNum > 0 && pNum < 100 {
				subOrder = pNum
				s = strings.TrimSpace(s[:loc[0]] + " " + s[loc[1]:])
				s = strings.TrimRight(s, ",-:;")
				s = strings.TrimSpace(s)
			}
		}
	}

	// Remember whether an explicit label preceded the value (allows safe "Book I" Roman parsing).
	hadExplicitLabel := false
	for {
		next := strings.TrimSpace(seqLeadingLabelRe.ReplaceAllString(s, ""))
		if next == s {
			break
		}
		hadExplicitLabel = true
		s = next
	}
	if s == "" {
		return unnumberedSeq(raw)
	}

	// Replace range keywords ("1 to 3", "1 through 3") with "-".
	s = seqRangeWordRe.ReplaceAllString(s, "-")

	// Split comma / "&" / "and" / "+" / "/" segments.
	rawParts := seqListSplitRe.Split(s, -1)
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return unnumberedSeq(raw)
	}

	// Single non-range segment: parse as integer, prequel (0 / 0.x), or novella (1.5, 2.5).
	if len(parts) == 1 && !strings.Contains(parts[0], "-") {
		val, ok := parseSingleSeqNumber(parts[0], hadExplicitLabel)
		if !ok {
			return unnumberedSeq(raw)
		}
		return buildSingleParsedSeq(raw, val, subOrder)
	}

	// Range and/or multi-item list (omnibus / box set): e.g. "1-3", "1, 2, 3", "1-3, 4", "0.5-3".
	coveredSet := make(map[int]struct{})
	minSortVal := math.MaxFloat64
	hasNumericItem := false
	explicitMulti := len(parts) > 1

	for _, seg := range parts {
		seg = strings.TrimSpace(seqInnerLabelRe.ReplaceAllString(seg, ""))
		if seg == "" {
			return unnumberedSeq(raw)
		}
		if strings.Contains(seg, "-") {
			explicitMulti = true
			bounds := strings.Split(seg, "-")
			if len(bounds) != 2 {
				return unnumberedSeq(raw)
			}
			a, okA := parseSingleSeqNumber(strings.TrimSpace(bounds[0]), hadExplicitLabel)
			b, okB := parseSingleSeqNumber(strings.TrimSpace(bounds[1]), hadExplicitLabel)
			if !okA || !okB || b < a || (b-a) > maxOmnibusSpan {
				return unnumberedSeq(raw)
			}
			hasNumericItem = true
			if a < minSortVal {
				minSortVal = a
			}
			startInt := int(math.Ceil(a))
			if startInt < 1 {
				startInt = 1
			}
			endInt := int(math.Floor(b))
			for k := startInt; k <= endInt; k++ {
				coveredSet[k] = struct{}{}
			}
			continue
		}

		v, ok := parseSingleSeqNumber(seg, hadExplicitLabel)
		if !ok {
			return unnumberedSeq(raw)
		}
		hasNumericItem = true
		if v < minSortVal {
			minSortVal = v
		}
		if v >= 1 && v == math.Trunc(v) {
			coveredSet[int(v)] = struct{}{}
		}
	}

	if !hasNumericItem {
		return unnumberedSeq(raw)
	}

	covered := make([]int, 0, len(coveredSet))
	for k := range coveredSet {
		covered = append(covered, k)
	}
	sort.Ints(covered)

	if len(covered) == 0 {
		// Range/list contained only 0 / fractional prequels/novellas (e.g. "0, 0.5").
		return buildSingleParsedSeq(raw, minSortVal, subOrder)
	}
	if len(covered) == 1 && !explicitMulti {
		return buildSingleParsedSeq(raw, float64(covered[0]), subOrder)
	}

	sortKey := float64(covered[0])
	if minSortVal < sortKey {
		sortKey = minSortVal
	}
	return ParsedSequence{
		Raw:         raw,
		Display:     formatCoveredIntsDisplay(covered),
		SortKey:     sortKey,
		SubOrder:    subOrder,
		CoveredInts: covered,
		IsInteger:   len(covered) == 1 && !explicitMulti,
		IsOmnibus:   len(covered) >= 2 || explicitMulti,
	}
}

// ParseSeriesSequenceWithFallback parses rawSeq when non-empty; otherwise, if
// seriesName is non-empty, safely extracts unambiguous explicit numbering markers
// (e.g., "Books 1-3", "Book 2", "Vol. 4", "#5", or "<Series> <N>") from title/subtitle.
func ParseSeriesSequenceWithFallback(rawSeq, title, subtitle, seriesName string) ParsedSequence {
	if strings.TrimSpace(rawSeq) != "" {
		return ParseSeriesSequence(rawSeq)
	}
	seriesKey := NormalizeSeriesKey(seriesName)
	if seriesKey == "" {
		return unnumberedSeq("")
	}

	for _, text := range []string{title, subtitle} {
		t := strings.TrimSpace(text)
		if t == "" {
			continue
		}
		if m := titleFallbackRangeRe.FindStringSubmatch(t); len(m) >= 2 {
			parsed := ParseSeriesSequence(m[1])
			if !parsed.IsUnnumbered {
				parsed.FromTitleFallback = true
				return parsed
			}
		}
		if m := titleFallbackSingleRe.FindStringSubmatch(t); len(m) >= 2 {
			parsed := ParseSeriesSequence(m[1])
			if !parsed.IsUnnumbered {
				parsed.FromTitleFallback = true
				return parsed
			}
		}
	}

	// Safe trailing "<SeriesName> <N>" fallback (e.g. Series="Dungeon Crawler Carl",
	// Title="Dungeon Crawler Carl 2"), bounded to 1..200 to avoid years.
	titleNorm := NormalizeSeriesKey(title)
	if strings.HasPrefix(titleNorm, seriesKey+" ") {
		rest := strings.TrimSpace(strings.TrimPrefix(titleNorm, seriesKey))
		if n, err := strconv.Atoi(rest); err == nil && n >= 1 && n <= 200 {
			parsed := buildSingleParsedSeq(rest, float64(n), 0)
			parsed.FromTitleFallback = true
			return parsed
		}
	}

	return unnumberedSeq("")
}

// ComputeSeriesGaps computes minInt, maxInt (highest covered integer >= 1),
// distinct covered integer count, and all missing integer slots in 1..maxInt.
// Both leading gaps (e.g. [1], 2, 3) and middle gaps (e.g. 1, 2, [3], 4) are detected;
// novellas (.5), prequels (0), and unnumbered entries never create false gaps.
func ComputeSeriesGaps(entries []ParsedSequence) (minInt int, maxInt int, coveredCount int, missing []int) {
	covered := make(map[int]struct{})
	for _, e := range entries {
		for _, n := range e.CoveredInts {
			if n >= 1 {
				covered[n] = struct{}{}
				if minInt == 0 || n < minInt {
					minInt = n
				}
				if n > maxInt {
					maxInt = n
				}
			}
		}
	}
	if len(covered) == 0 {
		return 0, 0, 0, nil
	}
	for slot := 1; slot <= maxInt; slot++ {
		if _, ok := covered[slot]; !ok {
			missing = append(missing, slot)
		}
	}
	return minInt, maxInt, len(covered), missing
}

func unnumberedSeq(raw string) ParsedSequence {
	return ParsedSequence{
		Raw:          raw,
		Display:      "Unnumbered",
		SortKey:      math.MaxFloat64,
		IsUnnumbered: true,
	}
}

func buildSingleParsedSeq(raw string, val float64, subOrder int) ParsedSequence {
	if val < 0 || val > maxReasonableBookNum || math.IsNaN(val) || math.IsInf(val, 0) {
		return unnumberedSeq(raw)
	}
	if val == 0 {
		return ParsedSequence{
			Raw:       raw,
			Display:   "#0",
			SortKey:   0,
			SubOrder:  subOrder,
			IsPrequel: true,
		}
	}
	if val < 1 {
		return ParsedSequence{
			Raw:       raw,
			Display:   "#" + formatTrimmedFloat(val),
			SortKey:   val,
			SubOrder:  subOrder,
			IsNovella: true,
			IsPrequel: true,
		}
	}
	if val == math.Trunc(val) {
		n := int(val)
		return ParsedSequence{
			Raw:         raw,
			Display:     fmt.Sprintf("#%d", n),
			SortKey:     float64(n),
			SubOrder:    subOrder,
			CoveredInts: []int{n},
			IsInteger:   true,
		}
	}
	return ParsedSequence{
		Raw:       raw,
		Display:   "#" + formatTrimmedFloat(val),
		SortKey:   val,
		SubOrder:  subOrder,
		IsNovella: true,
	}
}

func parseSingleSeqNumber(raw string, allowSingleLetterRoman bool) (float64, bool) {
	s := strings.TrimSpace(seqInnerLabelRe.ReplaceAllString(strings.TrimSpace(raw), ""))
	if s == "" {
		return 0, false
	}
	// Accept leading-dot decimals like ".5" -> "0.5".
	if strings.HasPrefix(s, ".") {
		s = "0" + s
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		if v < 0 || v > maxReasonableBookNum || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	}

	lower := strings.ToLower(s)
	switch lower {
	case "zero":
		return 0, true
	case "one":
		return 1, true
	case "two":
		return 2, true
	case "three":
		return 3, true
	case "four":
		return 4, true
	case "five":
		return 5, true
	case "six":
		return 6, true
	case "seven":
		return 7, true
	case "eight":
		return 8, true
	case "nine":
		return 9, true
	case "ten":
		return 10, true
	}

	roman := map[string]float64{
		"ii": 2, "iii": 3, "iv": 4, "vi": 6, "vii": 7, "viii": 8, "ix": 9,
		"xi": 11, "xii": 12, "xiii": 13, "xiv": 14, "xv": 15,
		"xvi": 16, "xvii": 17, "xviii": 18, "xix": 19, "xx": 20,
	}
	if allowSingleLetterRoman {
		roman["i"] = 1
		roman["v"] = 5
		roman["x"] = 10
	}
	if v, ok := roman[lower]; ok {
		return v, true
	}
	return 0, false
}

func formatTrimmedFloat(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

func formatCoveredIntsDisplay(covered []int) string {
	if len(covered) == 0 {
		return "Unnumbered"
	}
	if len(covered) == 1 {
		return fmt.Sprintf("#%d", covered[0])
	}
	contiguous := true
	for i := 1; i < len(covered); i++ {
		if covered[i] != covered[i-1]+1 {
			contiguous = false
			break
		}
	}
	if contiguous {
		return fmt.Sprintf("#%d–%d", covered[0], covered[len(covered)-1])
	}
	parts := make([]string, len(covered))
	for i, n := range covered {
		parts[i] = strconv.Itoa(n)
	}
	return "#" + strings.Join(parts, ", ")
}
