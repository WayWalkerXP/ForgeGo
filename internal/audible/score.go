package audible

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
)

const (
	// RuntimeGraceSeconds is the flat tolerance (3 minutes) within which Audible
	// whole-minute rounding and stripped intros/outros never penalize a match.
	RuntimeGraceSeconds = 180.0
	// RuntimeCleanPct is the relative tolerance (5%) treated as a clean match.
	RuntimeCleanPct = 0.05
	// RuntimeWarnPct is the relative difference (10%, combined with >3 min) that
	// flags a runtime variance warning so the book is held back for narrator/edition review.
	RuntimeWarnPct = 0.10
)

// RankedCandidate pairs an Audible Product with a deterministic confidence score
// and fuzzy runtime comparison against a local audiobook.
type RankedCandidate struct {
	Product         Product `json:"product"`
	Confidence      float64 `json:"confidence"`
	RuntimeDiffSec  float64 `json:"runtime_diff_sec"`
	RuntimeDiffPct  float64 `json:"runtime_diff_pct"`
	RuntimeWarning  string  `json:"runtime_warning,omitempty"`
	MissingCoreMeta bool    `json:"missing_core_meta,omitempty"`
}

// CheckRuntimeVariance compares local audiobook duration against Audible's reported
// duration using fuzzy tolerances (within ±3 min or ±5% is clean; >3 min AND >10%
// triggers a runtime warning).
func CheckRuntimeVariance(localSec, audibleSec float64) (diffSec float64, diffPct float64, warning string) {
	if localSec <= 0 || audibleSec <= 0 {
		return 0, 0, ""
	}
	diffSec = audibleSec - localSec
	absDiff := math.Abs(diffSec)
	diffPct = absDiff / localSec

	if absDiff <= RuntimeGraceSeconds || diffPct <= RuntimeCleanPct {
		return diffSec, diffPct, ""
	}
	if absDiff > RuntimeGraceSeconds && diffPct > RuntimeWarnPct {
		warning = fmt.Sprintf(
			"Runtime mismatch: local %s vs Audible %s (%.0f%% diff) — verify narrator/edition",
			formatDurCompact(localSec),
			formatDurCompact(audibleSec),
			diffPct*100,
		)
	}
	return diffSec, diffPct, warning
}

// ScoreCandidate evaluates how closely prod matches local metadata and duration.
func ScoreCandidate(localTitle, localAuthor, localASIN string, localDurationSec float64, prod Product) RankedCandidate {
	diffSec, diffPct, runtimeWarn := CheckRuntimeVariance(localDurationSec, prod.DurationSec)
	missingCore := strings.TrimSpace(prod.Title) == "" || strings.TrimSpace(prod.Author) == ""

	var score float64
	if asin := strings.ToUpper(strings.TrimSpace(localASIN)); asin != "" && strings.EqualFold(asin, prod.ASIN) {
		score = 0.98
	} else {
		titleSim := textSimilarity(CleanSearchQuery(localTitle), CleanSearchQuery(prod.Title))
		authorSim := textSimilarity(localAuthor, prod.Author)
		rtScore := runtimeMatchScore(localDurationSec, prod.DurationSec)

		hasTitle := strings.TrimSpace(localTitle) != ""
		hasAuthor := strings.TrimSpace(localAuthor) != ""
		hasDur := localDurationSec > 0 && prod.DurationSec > 0

		switch {
		case hasTitle && hasAuthor && hasDur:
			score = 0.50*titleSim + 0.35*authorSim + 0.15*rtScore
		case hasTitle && hasAuthor:
			score = 0.60*titleSim + 0.40*authorSim
		case hasTitle && hasDur:
			score = 0.80*titleSim + 0.20*rtScore
		case hasTitle:
			score = titleSim
		case hasAuthor && hasDur:
			score = 0.80*authorSim + 0.20*rtScore
		case hasAuthor:
			score = authorSim
		default:
			score = 0.50
		}
	}

	if runtimeWarn != "" && score > 0.75 {
		score = 0.75
	}
	if missingCore && score > 0.60 {
		score = 0.60
	}
	score = math.Round(min(1.0, max(0.0, score))*100) / 100

	return RankedCandidate{
		Product:         prod,
		Confidence:      score,
		RuntimeDiffSec:  diffSec,
		RuntimeDiffPct:  diffPct,
		RuntimeWarning:  runtimeWarn,
		MissingCoreMeta: missingCore,
	}
}

// RankCandidates scores products and sorts them from highest to lowest confidence.
func RankCandidates(localTitle, localAuthor, localASIN string, localDurationSec float64, products []Product) []RankedCandidate {
	ranked := make([]RankedCandidate, 0, len(products))
	for _, p := range products {
		ranked = append(ranked, ScoreCandidate(localTitle, localAuthor, localASIN, localDurationSec, p))
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Confidence != ranked[j].Confidence {
			return ranked[i].Confidence > ranked[j].Confidence
		}
		return math.Abs(ranked[i].RuntimeDiffSec) < math.Abs(ranked[j].RuntimeDiffSec)
	})
	return ranked
}

func runtimeMatchScore(localSec, audibleSec float64) float64 {
	if localSec <= 0 || audibleSec <= 0 {
		return 0.75
	}
	absDiff := math.Abs(audibleSec - localSec)
	pct := absDiff / localSec
	if absDiff <= RuntimeGraceSeconds || pct <= RuntimeCleanPct {
		return 1.0
	}
	if pct >= 0.30 {
		return 0.20
	}
	// Smooth linear decay between 5% and 30%.
	return 1.0 - 0.80*((pct-RuntimeCleanPct)/(0.30-RuntimeCleanPct))
}

func textSimilarity(a, b string) float64 {
	na := normalizeForMatch(a)
	nb := normalizeForMatch(b)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	if strings.Contains(na, nb) || strings.Contains(nb, na) {
		shorter := float64(min(len(na), len(nb)))
		longer := float64(max(len(na), len(nb)))
		return 0.75 + 0.20*(shorter/longer)
	}

	tokA := tokenSet(na)
	tokB := tokenSet(nb)
	if len(tokA) == 0 || len(tokB) == 0 {
		return 0
	}
	inter := 0
	for t := range tokA {
		if _, ok := tokB[t]; ok {
			inter++
		}
	}
	union := len(tokA) + len(tokB) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func normalizeForMatch(s string) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevSpace = false
		} else if !prevSpace {
			b.WriteByte(' ')
			prevSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func tokenSet(normalized string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, tok := range strings.Fields(normalized) {
		out[tok] = struct{}{}
	}
	return out
}

func formatDurCompact(sec float64) string {
	if sec <= 0 {
		return "—"
	}
	total := int(math.Round(sec))
	h := total / 3600
	m := (total % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm%02ds", m, total%60)
}
