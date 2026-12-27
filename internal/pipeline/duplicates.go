package pipeline

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/waywalkerxp/forgego/internal/store"
)

// Tunable thresholds for Stage 4A retroactive duplicate detection.
// Kept as top-level constants so matching accuracy can be tuned cleanly after
// scanning a live library before Stage 4B disposition controls are enabled.
const (
	// DupFuzzyAuthorMinSimilarity is the minimum normalized similarity (0..1)
	// between two books' authors required for a Tier 2 fuzzy duplicate match.
	DupFuzzyAuthorMinSimilarity = 0.82

	// DupFuzzyTitleMinSimilarity is the minimum stripped-title similarity (0..1)
	// required for a Tier 2 fuzzy duplicate match.
	DupFuzzyTitleMinSimilarity = 0.86

	// DupSameRecordingMaxDeltaPct is the runtime delta percentage (<= 2.0%)
	// treated as a high-confidence match for the same recording.
	DupSameRecordingMaxDeltaPct = 2.0

	// DupModerateDeltaMaxPct is the runtime delta percentage (<= 10.0%) treated
	// as moderate variance (e.g., intro/outro credits or chapter padding).
	DupModerateDeltaMaxPct = 10.0

	// DupFuzzyHighConfFloor is the minimum confidence assigned when a Tier 2
	// fuzzy match also has runtime delta <= DupSameRecordingMaxDeltaPct.
	DupFuzzyHighConfFloor = 0.88

	// DupFuzzyLargeDeltaMaxConf caps confidence when runtime delta exceeds
	// DupModerateDeltaMaxPct (> 10%), surfacing likely abridged, alternate-narrator,
	// or omnibus pairs lower in the list with a clear runtime-delta warning.
	DupFuzzyLargeDeltaMaxConf = 0.68

	// DupMinStrippedTitleRunes guards against short stripped stems (e.g., "It")
	// falsely fuzzy-matching unrelated books.
	DupMinStrippedTitleRunes = 4
)

// DuplicateScanSummary reports the result of one retroactive library duplicate scan.
type DuplicateScanSummary struct {
	ShelvedScanned int `json:"shelved_scanned"`
	TotalGroups    int `json:"total_groups"`
	ExactGroups    int `json:"exact_groups"`
	FuzzyGroups    int `json:"fuzzy_groups"`
}

var (
	dupDramatizedRe   = regexp.MustCompile(`(?i)\b(?:dramati[sz]ed|graphic\s*audio|full[\s-]*cast|soundbooth\s*theat(?:er|re)|radio\s*drama|audio\s*drama)\b`)
	dupEditionParenRe = regexp.MustCompile(`(?i)[\(\[]\s*(?:unabridged|abridged|(?:a\s+)?dramati[sz]ed(?:\s+adaptation|\s+edition)?|graphic\s*audio|full[\s-]*cast(?:\s+production|\s+edition|\s+audio)?|soundbooth\s*theat(?:er|re)|radio\s*drama|audio\s*drama|audiobook|audio\s*book|retail|m4b|mp3|narrated\s+by[^\)\]]*|read\s+by[^\)\]]*|books?\s+\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?(?:\s+of\s+\d+)?|vol(?:ume)?\.?\s*\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?(?:\s+of\s+\d+)?|parts?\s+\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?(?:\s+of\s+\d+)?|pt\.?\s*\d+(?:\.\d+)?(?:\s+of\s+\d+)?|#\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?)\s*[\)\]]`)
	dupEditionTailRe  = regexp.MustCompile(`(?i)(?:[\s,\-–—:]+(?:unabridged|abridged|(?:a\s+)?dramati[sz]ed(?:\s+adaptation|\s+edition)?|graphic\s*audio|full[\s-]*cast(?:\s+production|\s+edition|\s+audio)?|soundbooth\s*theat(?:er|re)|radio\s*drama|audio\s*drama|audiobook|audio\s*book))+\s*$`)
	dupLeadingBookRe  = regexp.MustCompile(`(?i)^(?:books?|bk\.?|vol(?:ume)?\.?|parts?|pt\.?|#)\s*(\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?)\s*[:\-–—,]+\s*(.+)$`)
	dupVolumeTokenRe  = regexp.MustCompile(`(?i)(?:\b(?:books?|bk\.?|vol(?:ume)?\.?)\s+|#)(\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?|\b(?:one|two|three|four|five|six|seven|eight|nine|ten|xx|xix|xviii|xvii|xvi|xv|xiv|xiii|xii|xi|x|ix|viii|vii|vi|v|iv|iii|ii|i)\b)`)
	dupPartTokenRe    = regexp.MustCompile(`(?i)\b(?:parts?|pt\.?)\s+(\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?|(?:one|two|three|four|five|six|seven|eight|nine|ten|x|ix|viii|vii|vi|v|iv|iii|ii|i)\b)`)
	dupTrailingVolRe  = regexp.MustCompile(`(?i)[\s,:\-–—]+(?:(?:books?|bk\.?|vol(?:ume)?\.?|parts?|pt\.?)\s*(?:\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?|(?:one|two|three|four|five|six|seven|eight|nine|ten|xx|xix|xviii|xvii|xvi|xv|xiv|xiii|xii|xi|x|ix|viii|vii|vi|v|iv|iii|ii|i)\b)(?:\s+of\s+\d+)?|#\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?)\s*$`)
	dupTrailingNumRe  = regexp.MustCompile(`\s+(\d{1,3})\s*$`)
	dupGenericSubRe   = regexp.MustCompile(`(?i)\b(?:a\s+novel|a\s+novella|a\s+memoir|a\s+thriller|a\s+mystery|a\s+romance|a\s+biography|an\s+autobiography|short\s+stories|stories|unabridged|abridged|(?:a\s+)?dramati[sz]ed(?:\s+adaptation|\s+edition)?|graphic\s*audio|full[\s-]*cast(?:\s+production|\s+edition|\s+audio)?|soundbooth\s*theat(?:er|re)|radio\s*drama|audio\s*drama|audiobook|audio\s*book|special\s+edition|anniversary\s+edition|complete\s+edition|collector'?s?\s+edition|illustrated\s+edition|definitive\s+edition|original\s+recording)\b`)
	dupSubVolStripRe  = regexp.MustCompile(`(?i)(?:\b(?:books?|bk\.?|vol(?:ume)?\.?|parts?|pt\.?)\s*(?:\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?|(?:one|two|three|four|five|six|seven|eight|nine|ten|xx|xix|xviii|xvii|xvi|xv|xiv|xiii|xii|xi|x|ix|viii|vii|vi|v|iv|iii|ii|i)\b)(?:\s+of\s+\d+)?|#\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?|\bof\s+\d+\b)`)
	dupSeriesSeqOfRe  = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?(?:\s*[-–—]\s*\d+(?:\.\d+)?)?)\s+of\s+\d+$`)
	dupAuthorSplitRe  = regexp.MustCompile(`(?i)\s*(?:,|;|&|\band\b|\bwith\b)\s*`)
)

// IsDramatizedEdition reports whether book metadata contains dramatized, full-cast,
// GraphicAudio, Soundbooth Theater, or radio/audio drama markers.
func IsDramatizedEdition(b store.Book) bool {
	for _, field := range []string{b.Title, b.Subtitle, b.Narrator, b.ShelfSuffix} {
		if strings.TrimSpace(field) != "" && dupDramatizedRe.MatchString(field) {
			return true
		}
	}
	return false
}

// HasMixedDramatizedAndStandard reports whether books mixes at least one dramatized/full-cast
// edition with at least one standard narration copy.
func HasMixedDramatizedAndStandard(books []store.Book) bool {
	hasDram, hasStd := false, false
	for _, b := range books {
		if IsDramatizedEdition(b) {
			hasDram = true
		} else {
			hasStd = true
		}
		if hasDram && hasStd {
			return true
		}
	}
	return false
}

type dupBookIndex struct {
	idx           int
	book          store.Book
	authorNorm    string
	authorParts   []string
	exactTitle    string
	fuzzyTitle    string // base title stem (left of colon / subtitle)
	subStem       string // substantive normalized subtitle (empty if none/generic noise)
	fullStem      string // baseStem + " " + subStem (or baseStem if subStem == "")
	subColonDepth int    // number of substantive colon-separated subtitle levels
	titleTokens   []string
	titleVol      string // explicit Vol/Volume/Book/# number from title/subtitle
	partNum       string // explicit Part/Pt number from title/subtitle/series_index
	trailingNum   string // standalone trailing book number (< 1000) in title
	seriesNorm    string
	seriesSeqNorm string
	asinUpper     string
	fingerprint   string
	isDramatized  bool
}

type dupCandidateEdge struct {
	aIdx       int
	bIdx       int
	tier       store.DuplicateMatchTier
	confidence float64
	reason     string
}

// ScanLibraryDuplicates runs a read-only two-tier duplicate scan across all
// shelved books in SQLite, excludes duplicate_ignored_pairs, groups transitive
// matches, scores Recommended Keep per group, and atomically replaces open
// duplicate_groups in SQLite.
func (p *Pipeline) ScanLibraryDuplicates(ctx context.Context, onProgress func(pct float64, stage string)) (DuplicateScanSummary, error) {
	p.dupScanMu.Lock()
	defer p.dupScanMu.Unlock()

	report := func(pct float64, stage string) {
		if onProgress != nil {
			onProgress(pct, stage)
		}
	}

	report(5, "Loading shelved library books")
	books, err := p.store.ListBooks(ctx, store.BookFilter{
		Disposition: store.DispositionShelved,
		Limit:       0,
	})
	if err != nil {
		return DuplicateScanSummary{}, fmt.Errorf("loading shelved books for duplicate scan: %w", err)
	}

	ignoredPairs, err := p.store.ListIgnoredDuplicatePairs(ctx)
	if err != nil {
		return DuplicateScanSummary{}, fmt.Errorf("loading ignored duplicate pairs: %w", err)
	}
	for _, b := range books {
		if other := strings.TrimSpace(b.DuplicateIgnoredOf); other != "" && other != b.ForgeID {
			ignoredPairs[canonicalPairKey(b.ForgeID, other)] = struct{}{}
		}
	}

	summary := DuplicateScanSummary{
		ShelvedScanned: len(books),
	}
	if len(books) < 2 {
		if err := p.store.ReplaceOpenDuplicateGroups(ctx, nil); err != nil {
			return summary, err
		}
		report(100, "Scan complete")
		return summary, nil
	}

	if err := ctx.Err(); err != nil {
		return summary, err
	}

	report(15, "Normalizing catalog metadata")
	indexed := make([]dupBookIndex, len(books))
	for i, b := range books {
		indexed[i] = buildDupBookIndex(i, b)
	}

	isIgnored := func(i, j int) bool {
		_, ok := ignoredPairs[canonicalPairKey(indexed[i].book.ForgeID, indexed[j].book.ForgeID)]
		return ok
	}

	// Track best edge per unordered pair (i < j) so Tier 1 always dominates Tier 2.
	bestEdges := make(map[[2]int]dupCandidateEdge)
	addEdge := func(i, j int, tier store.DuplicateMatchTier, conf float64, reason string) {
		if i == j {
			return
		}
		if i > j {
			i, j = j, i
		}
		if isIgnored(i, j) {
			return
		}
		key := [2]int{i, j}
		cand := dupCandidateEdge{
			aIdx:       i,
			bIdx:       j,
			tier:       tier,
			confidence: round2(min(1.0, max(0.0, conf))),
			reason:     reason,
		}
		if prev, exists := bestEdges[key]; exists {
			if tierRank(cand.tier) > tierRank(prev.tier) || (tierRank(cand.tier) == tierRank(prev.tier) && cand.confidence <= prev.confidence) {
				return
			}
		}
		bestEdges[key] = cand
	}

	// --- Tier 1: Deterministic matching (Fingerprint, ASIN, Exact Normalized Author+Title) ---
	report(30, "Running Tier 1 deterministic matching")
	fpBuckets := make(map[string][]int)
	asinBuckets := make(map[string][]int)
	exactATBuckets := make(map[string][]int)

	for i := range indexed {
		it := &indexed[i]
		if it.fingerprint != "" {
			fpBuckets[it.fingerprint] = append(fpBuckets[it.fingerprint], i)
		}
		if it.asinUpper != "" {
			asinBuckets[it.asinUpper] = append(asinBuckets[it.asinUpper], i)
		}
		if it.authorNorm != "" && it.exactTitle != "" && HasValidCoreMetadata(it.book.Author, it.book.Title) {
			atKey := it.authorNorm + "\x00" + it.exactTitle
			exactATBuckets[atKey] = append(exactATBuckets[atKey], i)
		}
	}

	for _, idxs := range fpBuckets {
		if len(idxs) < 2 {
			continue
		}
		for a := 0; a < len(idxs); a++ {
			for b := a + 1; b < len(idxs); b++ {
				addEdge(idxs[a], idxs[b], store.DupTierExactFingerprint, 1.00, "Identical Audio Fingerprint")
			}
		}
	}
	for asin, idxs := range asinBuckets {
		if len(idxs) < 2 {
			continue
		}
		reason := fmt.Sprintf("Matching ASIN %s", asin)
		for a := 0; a < len(idxs); a++ {
			for b := a + 1; b < len(idxs); b++ {
				addEdge(idxs[a], idxs[b], store.DupTierExactASIN, 0.99, reason)
			}
		}
	}
	for _, idxs := range exactATBuckets {
		if len(idxs) < 2 {
			continue
		}
		for a := 0; a < len(idxs); a++ {
			for b := a + 1; b < len(idxs); b++ {
				ia, ib := idxs[a], idxs[b]
				if hasConflictingSeriesVolume(indexed[ia], indexed[ib]) || hasConflictingSubtitles(indexed[ia], indexed[ib]) {
					continue
				}
				conf := 0.96
				reason := "Exact Author + Title"
				if delta, hasDur := pairwiseDurationDeltaPct(indexed[ia].book.DurationSec, indexed[ib].book.DurationSec); hasDur && delta > DupModerateDeltaMaxPct {
					conf = 0.94
					reason = fmt.Sprintf("Exact Author + Title (%.1f%% runtime delta)", delta)
				}
				addEdge(ia, ib, store.DupTierExactAuthorTitle, conf, reason)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return summary, err
	}

	// --- Tier 2: Blocked Fuzzy Title + Author + Runtime Delta Matching ---
	report(50, "Running Tier 2 fuzzy and runtime matching")
	blocks := make(map[string][]int)
	for i := range indexed {
		it := &indexed[i]
		if len([]rune(it.fuzzyTitle)) < DupMinStrippedTitleRunes {
			continue
		}
		// Block by exact stripped base title stem (catches author spelling variants).
		blocks["t:"+it.fuzzyTitle] = append(blocks["t:"+it.fuzzyTitle], i)
		if it.fullStem != "" && it.fullStem != it.fuzzyTitle {
			blocks["tf:"+it.fullStem] = append(blocks["tf:"+it.fullStem], i)
		}

		// Block by author surname/significant tokens (>= 3 runes) to compare only same/similar authors.
		seenTok := make(map[string]struct{}, 4)
		for _, part := range it.authorParts {
			for _, tok := range strings.Fields(part) {
				if len([]rune(tok)) < 3 {
					continue
				}
				if _, dup := seenTok[tok]; dup {
					continue
				}
				seenTok[tok] = struct{}{}
				blocks["a:"+tok] = append(blocks["a:"+tok], i)
			}
		}
	}

	evaluated := make(map[[2]int]struct{})
	blockKeys := make([]string, 0, len(blocks))
	for k := range blocks {
		if len(blocks[k]) >= 2 {
			blockKeys = append(blockKeys, k)
		}
	}
	sort.Strings(blockKeys)

	totalBlocks := len(blockKeys)
	for bi, bk := range blockKeys {
		if bi%200 == 0 {
			if err := ctx.Err(); err != nil {
				return summary, err
			}
			if totalBlocks > 0 {
				report(50.0+(float64(bi)/float64(totalBlocks))*30.0, "Running Tier 2 fuzzy and runtime matching")
			}
		}
		idxs := blocks[bk]
		// Skip pathological mega-blocks (e.g. a placeholder/generic token > 400 books)
		// to keep scanning bounded; exact title blocks still catch those matches.
		if strings.HasPrefix(bk, "a:") && len(idxs) > 400 {
			continue
		}
		for a := 0; a < len(idxs); a++ {
			for b := a + 1; b < len(idxs); b++ {
				i, j := idxs[a], idxs[b]
				if i > j {
					i, j = j, i
				}
				pairKey := [2]int{i, j}
				if _, alreadyExact := bestEdges[pairKey]; alreadyExact {
					continue
				}
				if _, seen := evaluated[pairKey]; seen {
					continue
				}
				evaluated[pairKey] = struct{}{}
				if isIgnored(i, j) {
					continue
				}

				if conf, reason, ok := matchFuzzyPair(indexed[i], indexed[j]); ok {
					addEdge(i, j, store.DupTierFuzzy, conf, reason)
				}
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return summary, err
	}

	// --- Ambiguous Fuzzy Hub Pruning (Transitive Hub Protection) ---
	// If a bare/unnumbered book fuzzy-matches two or more neighbors that conflict
	// with each other on explicit volume/part or substantive subtitle, prune the
	// ambiguous missing-info fallback edges from that hub so it cannot glue or
	// arbitrarily attach to one sibling in a multi-volume franchise.
	fuzzyAdj := make(map[int][]int)
	for _, e := range bestEdges {
		if e.tier == store.DupTierFuzzy {
			fuzzyAdj[e.aIdx] = append(fuzzyAdj[e.aIdx], e.bIdx)
			fuzzyAdj[e.bIdx] = append(fuzzyAdj[e.bIdx], e.aIdx)
		}
	}
	for u, nbrs := range fuzzyAdj {
		if len(nbrs) < 2 {
			continue
		}
		hasConflictingNeighbors := false
		for i := 0; i < len(nbrs) && !hasConflictingNeighbors; i++ {
			for j := i + 1; j < len(nbrs); j++ {
				if hasConflictingSeriesVolume(indexed[nbrs[i]], indexed[nbrs[j]]) ||
					hasConflictingSubtitles(indexed[nbrs[i]], indexed[nbrs[j]]) {
					hasConflictingNeighbors = true
					break
				}
			}
		}
		if !hasConflictingNeighbors {
			continue
		}
		uIdx := indexed[u]
		uHasVol := hasExplicitSequence(uIdx)
		for _, v := range nbrs {
			vIdx := indexed[v]
			// Prune fallback edges where u lacked a volume or subtitle that v carried.
			if (!uHasVol && hasExplicitSequence(vIdx)) || (uIdx.subStem == "" && vIdx.subStem != "") {
				a, b := u, v
				if a > b {
					a, b = b, a
				}
				if edge, ok := bestEdges[[2]int{a, b}]; ok && edge.tier == store.DupTierFuzzy {
					delete(bestEdges, [2]int{a, b})
				}
			}
		}
	}

	// --- Compatibility-Safe Transitive Clustering ---
	report(85, "Clustering matches and scoring Recommended Keep")
	edges := make([]dupCandidateEdge, 0, len(bestEdges))
	for _, e := range bestEdges {
		edges = append(edges, e)
	}
	sort.Slice(edges, func(i, j int) bool {
		ri, rj := tierRank(edges[i].tier), tierRank(edges[j].tier)
		if ri != rj {
			return ri < rj
		}
		if edges[i].confidence != edges[j].confidence {
			return edges[i].confidence > edges[j].confidence
		}
		if edges[i].aIdx != edges[j].aIdx {
			return edges[i].aIdx < edges[j].aIdx
		}
		return edges[i].bIdx < edges[j].bIdx
	})

	clusterOf := make([]int, len(indexed))
	clusters := make(map[int][]int)
	clusterBestEdge := make(map[int]dupCandidateEdge)
	for i := range indexed {
		clusterOf[i] = i
		clusters[i] = []int{i}
	}

	isDeterministicLink := func(i, j int) bool {
		if i > j {
			i, j = j, i
		}
		e, ok := bestEdges[[2]int{i, j}]
		return ok && (e.tier == store.DupTierExactFingerprint || e.tier == store.DupTierExactASIN)
	}

	for _, e := range edges {
		ca, cb := clusterOf[e.aIdx], clusterOf[e.bIdx]
		if ca == cb {
			continue
		}
		membersA := clusters[ca]
		membersB := clusters[cb]

		// Enforce pairwise compatibility across every cross-pair (membersA x membersB):
		// never merge across ignored pairs, conflicting explicit volume/part numbers,
		// conflicting substantive subtitles, or wildly incompatible titles unless a
		// deterministic Tier 1 fingerprint/ASIN edge links those specific copies.
		conflict := false
		for _, ma := range membersA {
			for _, mb := range membersB {
				if isIgnored(ma, mb) {
					conflict = true
					break
				}
				if isDeterministicLink(ma, mb) {
					continue
				}
				if hasConflictingSeriesVolume(indexed[ma], indexed[mb]) ||
					hasConflictingSubtitles(indexed[ma], indexed[mb]) {
					conflict = true
					break
				}
				if e.tier == store.DupTierFuzzy {
					if combinedStringSimilarity(indexed[ma].fuzzyTitle, indexed[mb].fuzzyTitle) < DupFuzzyTitleMinSimilarity ||
						authorPairSimilarity(indexed[ma], indexed[mb]) < DupFuzzyAuthorMinSimilarity {
						conflict = true
						break
					}
				}
			}
			if conflict {
				break
			}
		}
		if conflict {
			continue
		}

		// Merge smaller cluster into larger (or lower root ID) for stability.
		if len(membersA) < len(membersB) {
			ca, cb = cb, ca
			membersA, membersB = membersB, membersA
		}
		merged := append(membersA, membersB...)
		clusters[ca] = merged
		delete(clusters, cb)
		for _, m := range membersB {
			clusterOf[m] = ca
		}

		// Keep the highest-precedence / highest-confidence edge as the group's primary match metadata.
		best := e
		if prevA, ok := clusterBestEdge[ca]; ok && edgeBetter(prevA, best) {
			best = prevA
		}
		if prevB, ok := clusterBestEdge[cb]; ok && edgeBetter(prevB, best) {
			best = prevB
		}
		delete(clusterBestEdge, cb)
		clusterBestEdge[ca] = best
	}

	// Build final DuplicateGroupInput records with Recommended Keep + duration deltas.
	groupInputs := make([]store.DuplicateGroupInput, 0)
	for rootID, memberIdxs := range clusters {
		if len(memberIdxs) < 2 {
			continue
		}
		primaryEdge := clusterBestEdge[rootID]

		type scoredMember struct {
			book  store.Book
			score int
		}
		scored := make([]scoredMember, len(memberIdxs))
		groupBooks := make([]store.Book, len(memberIdxs))
		for k, idx := range memberIdxs {
			b := indexed[idx].book
			groupBooks[k] = b
			scored[k] = scoredMember{
				book:  b,
				score: ScoreBookForKeep(b),
			}
		}
		sort.Slice(scored, func(i, j int) bool {
			if scored[i].score != scored[j].score {
				return scored[i].score > scored[j].score
			}
			if scored[i].book.FileSize != scored[j].book.FileSize {
				return scored[i].book.FileSize > scored[j].book.FileSize
			}
			return scored[i].book.ForgeID < scored[j].book.ForgeID
		})

		matchReason := primaryEdge.reason
		if HasMixedDramatizedAndStandard(groupBooks) && !strings.Contains(strings.ToLower(matchReason), "dramatized") {
			matchReason += " · Dramatized vs. Standard"
		}

		winner := scored[0].book
		runners := make([]store.Book, 0, len(scored)-1)
		for _, sm := range scored[1:] {
			runners = append(runners, sm.book)
		}
		recReason := BuildRecommendReason(winner, runners)

		memberInputs := make([]store.DuplicateGroupMemberInput, 0, len(scored))
		for k, sm := range scored {
			deltaPct := 0.0
			if k > 0 && winner.DurationSec > 0 && sm.book.DurationSec > 0 {
				deltaPct = round2(((sm.book.DurationSec - winner.DurationSec) / winner.DurationSec) * 100.0)
			}
			memberInputs = append(memberInputs, store.DuplicateGroupMemberInput{
				BookID:           sm.book.ForgeID,
				DurationDeltaPct: deltaPct,
				KeepScore:        sm.score,
			})
		}

		groupInputs = append(groupInputs, store.DuplicateGroupInput{
			MatchTier:         primaryEdge.tier,
			MatchReason:       matchReason,
			Confidence:        primaryEdge.confidence,
			RecommendedBookID: winner.ForgeID,
			RecommendReason:   recReason,
			Members:           memberInputs,
		})
	}

	sort.Slice(groupInputs, func(i, j int) bool {
		ri, rj := tierRank(groupInputs[i].MatchTier), tierRank(groupInputs[j].MatchTier)
		if ri != rj {
			return ri < rj
		}
		if groupInputs[i].Confidence != groupInputs[j].Confidence {
			return groupInputs[i].Confidence > groupInputs[j].Confidence
		}
		return groupInputs[i].RecommendedBookID < groupInputs[j].RecommendedBookID
	})

	report(92, "Saving duplicate groups to SQLite")
	if err := p.store.ReplaceOpenDuplicateGroups(ctx, groupInputs); err != nil {
		return summary, fmt.Errorf("persisting duplicate groups: %w", err)
	}

	summary.TotalGroups = len(groupInputs)
	for _, g := range groupInputs {
		if g.MatchTier.IsExact() {
			summary.ExactGroups++
		} else {
			summary.FuzzyGroups++
		}
	}

	report(100, "Scan complete")
	return summary, nil
}

type parsedDupTitle struct {
	baseStem      string
	subStem       string
	fullStem      string
	subColonDepth int
	volNum        string
	partNum       string
	trailingNum   string
}

// FuzzyTitleStem strips edition suffixes, leading series/book prefixes, subtitles,
// punctuation, and leading articles for Tier 2 fuzzy duplicate matching, while also
// returning any explicit volume/book number detected in the raw title.
func FuzzyTitleStem(rawTitle, rawSeries string) (stem string, titleVol string) {
	parsed := parseDupTitle(rawTitle, "", rawSeries)
	vol := parsed.volNum
	if vol == "" {
		vol = parsed.partNum
	}
	return parsed.baseStem, vol
}

func parseDupTitle(rawTitle, rawSubtitle, rawSeries string) parsedDupTitle {
	var out parsedDupTitle
	s := strings.TrimSpace(rawTitle)
	subField := strings.TrimSpace(rawSubtitle)
	if s == "" {
		return out
	}

	// 1. Capture explicit Volume/Book/# and Part numbers from BOTH title and subtitle before stripping.
	combinedText := s
	if subField != "" {
		combinedText = s + " " + subField
	}
	if m := dupVolumeTokenRe.FindStringSubmatch(combinedText); len(m) >= 2 {
		out.volNum = normalizeVolumeNumber(m[1])
	}
	if m := dupPartTokenRe.FindStringSubmatch(combinedText); len(m) >= 2 {
		out.partNum = normalizeVolumeNumber(m[1])
	}

	// 2. Strip parenthetical/bracketed and trailing edition/format markers.
	s = dupEditionParenRe.ReplaceAllString(s, " ")
	s = dupEditionTailRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)

	// 3. Strip leading "<Series>[, Book N / #N]: <Title>" prefix when series is known.
	seriesClean := normalizeBasicTitle(rawSeries)
	if seriesClean != "" {
		if stripped, ok := stripLeadingSeriesPrefix(s, seriesClean); ok {
			s = stripped
		}
	}

	// 4. Strip leading "Book N: <Title>" / "#N - <Title>" prefix.
	if m := dupLeadingBookRe.FindStringSubmatch(strings.TrimSpace(s)); len(m) >= 3 {
		if out.volNum == "" && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "part") && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "pt") {
			out.volNum = normalizeVolumeNumber(m[1])
		}
		if len([]rune(normalizeBasicTitle(m[2]))) >= DupMinStrippedTitleRunes {
			s = strings.TrimSpace(m[2])
		}
	}

	// 5. Split base title vs subtitle on the first separator without blindly discarding
	// substantive subtitles (needed for light novels, spin-offs, and multi-subseries titles).
	basePart := s
	inlineSub := ""
	for _, sep := range []string{":", " — ", " – ", " - "} {
		if left, right, found := strings.Cut(s, sep); found {
			leftClean := normalizeBasicTitle(dupTrailingVolRe.ReplaceAllString(left, ""))
			if len([]rune(leftClean)) >= DupMinStrippedTitleRunes {
				basePart = strings.TrimSpace(left)
				inlineSub = strings.TrimSpace(right)
				break
			}
		}
	}

	// Combine inline subtitle and DB subtitle field (avoiding duplicates).
	rawSub := inlineSub
	if subField != "" {
		subFieldNorm := normalizeBasicTitle(subField)
		inlineNorm := normalizeBasicTitle(inlineSub)
		if rawSub == "" {
			rawSub = subField
		} else if subFieldNorm != "" && !strings.Contains(inlineNorm, subFieldNorm) {
			rawSub = rawSub + ": " + subField
		}
	}

	// Count substantive colon levels inside rawSub (e.g. "Jobless Reincarnation: Recollections" -> 2).
	if rawSub != "" {
		for _, seg := range strings.Split(rawSub, ":") {
			if cleanSubstantiveSubtitle(seg) != "" {
				out.subColonDepth++
			}
		}
		out.subStem = cleanSubstantiveSubtitle(rawSub)
	}

	// 6. Strip trailing ", Book N" / ", Vol. N" / "#N" suffix from basePart, and detect
	// standalone trailing edition/book numbers (e.g., "He Who Fights with Monsters 2").
	basePart = dupTrailingVolRe.ReplaceAllString(basePart, "")
	basePart = strings.TrimSpace(basePart)
	if out.volNum == "" && out.partNum == "" {
		if m := dupTrailingNumRe.FindStringSubmatch(basePart); len(m) >= 2 {
			prefixBeforeNum := strings.TrimSpace(basePart[:len(basePart)-len(m[0])])
			if len([]rune(normalizeBasicTitle(prefixBeforeNum))) >= DupMinStrippedTitleRunes {
				out.trailingNum = normalizeVolumeNumber(m[1])
				basePart = prefixBeforeNum
			}
		}
	}

	// 7. Normalize punctuation/case/whitespace and strip leading English articles.
	baseNorm := stripLeadingArticle(normalizeBasicTitle(basePart))
	out.baseStem = strings.TrimSpace(baseNorm)
	if out.subStem != "" {
		out.fullStem = strings.TrimSpace(out.baseStem + " " + out.subStem)
	} else {
		out.fullStem = out.baseStem
	}
	return out
}

func cleanSubstantiveSubtitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = dupEditionParenRe.ReplaceAllString(s, " ")
	s = dupEditionTailRe.ReplaceAllString(s, "")
	s = dupSubVolStripRe.ReplaceAllString(s, " ")
	s = dupGenericSubRe.ReplaceAllString(s, " ")
	s = normalizeBasicTitle(s)
	s = stripLeadingArticle(s)
	// Strip standalone leftover connector words if nothing substantive remains.
	if len([]rune(s)) < 3 {
		return ""
	}
	return s
}

func stripLeadingArticle(s string) string {
	for _, art := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(s, art) && len([]rune(strings.TrimPrefix(s, art))) >= DupMinStrippedTitleRunes {
			return strings.TrimPrefix(s, art)
		}
	}
	return s
}

func stripLeadingSeriesPrefix(rawTitle, seriesNorm string) (string, bool) {
	// Split on ":", " - ", " — ", or " – " and check if the prefix starts with the series name.
	for _, sep := range []string{":", " — ", " – ", " - "} {
		left, right, found := strings.Cut(rawTitle, sep)
		if !found {
			continue
		}
		leftNoVol := normalizeBasicTitle(dupTrailingVolRe.ReplaceAllString(left, ""))
		rightClean := normalizeBasicTitle(right)
		if leftNoVol == seriesNorm && len([]rune(rightClean)) >= DupMinStrippedTitleRunes {
			return strings.TrimSpace(right), true
		}
	}
	return rawTitle, false
}

// ScoreBookForKeep computes a deterministic integer score implementing the strict
// Recommended Keep hierarchy:
//   Single-file M4B > multi-file M4B/M4A > MP3/non-M4B/multi-file
//   > chaptered > unchaptered
//   > higher bitrate
//   > cover & metadata completeness.
func ScoreBookForKeep(b store.Book) int {
	score := 0

	fmtLower := strings.ToLower(strings.TrimSpace(b.Format))
	multiFile := b.TrackCount != nil && *b.TrackCount > 1

	// 1. Format & single-file M4B tier (* 1_000_000).
	switch {
	case fmtLower == "m4b" && !multiFile:
		score += 2_000_000
	case (fmtLower == "m4b" || fmtLower == "m4a") && !multiFile:
		score += 1_500_000
	case fmtLower == "m4b" || fmtLower == "m4a":
		score += 1_000_000
	}

	// 2. Chapters tier (* 100_000).
	switch {
	case b.ChapterCount != nil && *b.ChapterCount >= 2:
		score += 200_000
	case b.ChapterCount != nil && *b.ChapterCount == 1:
		score += 100_000
	case b.ChapterCount == nil:
		score += 50_000
	}

	// 3. Bitrate tier (* 100, capped to avoid overflowing into chapter tier).
	if b.BitrateKbps > 0 {
		score += min(999, b.BitrateKbps) * 100
	}

	// 4. Cover & metadata completeness tier (0..99).
	metaScore := 0
	if b.HasCover != nil && *b.HasCover {
		metaScore += 30
	}
	if strings.TrimSpace(b.AudibleASIN) != "" {
		metaScore += 20
	}
	if strings.TrimSpace(b.Narrator) != "" {
		metaScore += 15
	}
	if strings.TrimSpace(b.Series) != "" && strings.TrimSpace(b.SeriesIndex) != "" {
		metaScore += 15
	} else if strings.TrimSpace(b.Series) != "" {
		metaScore += 8
	}
	if b.Year != nil && *b.Year > 0 {
		metaScore += 10
	}
	if strings.TrimSpace(b.Subtitle) != "" {
		metaScore += 3
	}
	if strings.TrimSpace(b.Publisher) != "" {
		metaScore += 3
	}
	if strings.TrimSpace(b.Comment) != "" {
		metaScore += 3
	}
	score += min(99, metaScore)

	return score
}

// BuildRecommendReason produces a concise human-readable explanation of why winner
// was chosen as the Recommended Keep copy over runners.
func BuildRecommendReason(winner store.Book, runners []store.Book) string {
	wFmt := strings.ToLower(strings.TrimSpace(winner.Format))
	wMulti := winner.TrackCount != nil && *winner.TrackCount > 1
	wCh := -1
	if winner.ChapterCount != nil {
		wCh = *winner.ChapterCount
	}
	wCover := winner.HasCover != nil && *winner.HasCover

	var (
		beatsFormat   bool
		beatsChapters bool
		beatsBitrate  bool
		beatsCover    bool
		beatsMeta     bool
	)
	wMeta := metadataCompletenessPoints(winner)
	for _, r := range runners {
		rFmt := strings.ToLower(strings.TrimSpace(r.Format))
		rMulti := r.TrackCount != nil && *r.TrackCount > 1
		if wFmt == "m4b" && !wMulti && (rFmt != "m4b" || rMulti) {
			beatsFormat = true
		}
		rCh := -1
		if r.ChapterCount != nil {
			rCh = *r.ChapterCount
		}
		if wCh > 0 && (rCh == 0 || (wCh >= 2 && rCh < 2)) {
			beatsChapters = true
		}
		if winner.BitrateKbps > r.BitrateKbps && r.BitrateKbps > 0 {
			beatsBitrate = true
		}
		rCover := r.HasCover != nil && *r.HasCover
		if wCover && !rCover {
			beatsCover = true
		}
		if wMeta > metadataCompletenessPoints(r) {
			beatsMeta = true
		}
	}

	reasons := make([]string, 0, 3)
	if beatsFormat {
		if wCh > 0 {
			reasons = append(reasons, fmt.Sprintf("M4B with chapters (%d ch)", wCh))
			beatsChapters = false
		} else {
			reasons = append(reasons, "Single-file M4B")
		}
	}
	if beatsChapters {
		reasons = append(reasons, fmt.Sprintf("chaptered (%d ch)", wCh))
	}
	if beatsBitrate {
		reasons = append(reasons, fmt.Sprintf("higher bitrate (%d kbps)", winner.BitrateKbps))
	}
	if beatsCover && len(reasons) < 3 {
		reasons = append(reasons, "has cover art")
	}
	if beatsMeta && len(reasons) < 3 {
		reasons = append(reasons, "fuller metadata")
	}
	if len(reasons) == 0 {
		if wFmt == "m4b" && !wMulti && wCh > 0 {
			return fmt.Sprintf("M4B with %d chapters (tied quality; kept primary)", wCh)
		}
		return "Equivalent quality metrics (kept primary)"
	}
	return strings.Join(reasons, ", ")
}

func metadataCompletenessPoints(b store.Book) int {
	pts := 0
	if strings.TrimSpace(b.AudibleASIN) != "" {
		pts += 20
	}
	if strings.TrimSpace(b.Narrator) != "" {
		pts += 15
	}
	if strings.TrimSpace(b.Series) != "" && strings.TrimSpace(b.SeriesIndex) != "" {
		pts += 15
	} else if strings.TrimSpace(b.Series) != "" {
		pts += 8
	}
	if b.Year != nil && *b.Year > 0 {
		pts += 10
	}
	if strings.TrimSpace(b.Subtitle) != "" {
		pts += 3
	}
	if strings.TrimSpace(b.Publisher) != "" {
		pts += 3
	}
	if strings.TrimSpace(b.Comment) != "" {
		pts += 3
	}
	return pts
}

func buildDupBookIndex(idx int, b store.Book) dupBookIndex {
	authorNorm := EntitySimilarityKey(b.Author)
	parts := splitNormalizedAuthors(b.Author)
	exactTitle := normalizeBasicTitle(b.Title)
	parsed := parseDupTitle(b.Title, b.Subtitle, b.Series)

	seriesSeq, seriesPart := parseSeriesIndexField(b.SeriesIndex)
	partNum := parsed.partNum
	if partNum == "" {
		partNum = seriesPart
	}

	return dupBookIndex{
		idx:           idx,
		book:          b,
		authorNorm:    authorNorm,
		authorParts:   parts,
		exactTitle:    exactTitle,
		fuzzyTitle:    parsed.baseStem,
		subStem:       parsed.subStem,
		fullStem:      parsed.fullStem,
		subColonDepth: parsed.subColonDepth,
		titleTokens:   strings.Fields(parsed.baseStem),
		titleVol:      parsed.volNum,
		partNum:       partNum,
		trailingNum:   parsed.trailingNum,
		seriesNorm:    EntitySimilarityKey(b.Series),
		seriesSeqNorm: seriesSeq,
		asinUpper:     strings.ToUpper(strings.TrimSpace(b.AudibleASIN)),
		fingerprint:   strings.TrimSpace(b.Fingerprint),
		isDramatized:  IsDramatizedEdition(b),
	}
}

func splitNormalizedAuthors(raw string) []string {
	parts := dupAuthorSplitRe.Split(strings.TrimSpace(raw), -1)
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		k := EntitySimilarityKey(p)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	if len(out) == 0 {
		if k := EntitySimilarityKey(raw); k != "" {
			out = append(out, k)
		}
	}
	return out
}

func normalizeBasicTitle(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	repl := strings.NewReplacer(
		"’", "'",
		"‘", "'",
		"`", "'",
		"“", `"`,
		"”", `"`,
		"–", " ",
		"—", " ",
		"&", " and ",
	)
	s = repl.Replace(s)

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

func parseSeriesIndexField(raw string) (seq string, part string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if m := dupPartTokenRe.FindStringSubmatch(s); len(m) >= 2 {
		part = normalizeVolumeNumber(m[1])
		// If the entire field is just "Part 2", treat as part number only so it doesn't collide with Book/Vol.
		if strings.TrimSpace(dupPartTokenRe.ReplaceAllString(s, "")) == "" {
			return "", part
		}
	}
	if m := dupVolumeTokenRe.FindStringSubmatch(s); len(m) >= 2 {
		return normalizeVolumeNumber(m[1]), part
	}
	if m := dupSeriesSeqOfRe.FindStringSubmatch(s); len(m) >= 2 {
		return normalizeVolumeNumber(m[1]), part
	}
	return normalizeVolumeNumber(s), part
}

func normalizeVolumeNumber(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Normalize range separators ("1 – 3" -> "1-3").
	s = strings.NewReplacer("–", "-", "—", "-").Replace(s)
	if left, right, ok := strings.Cut(s, "-"); ok {
		ln := normalizeVolumeNumber(left)
		rn := normalizeVolumeNumber(right)
		if ln != "" && rn != "" {
			return ln + "-" + rn
		}
	}
	lower := strings.ToLower(s)
	switch lower {
	case "one", "i":
		return "1"
	case "two", "ii":
		return "2"
	case "three", "iii":
		return "3"
	case "four", "iv":
		return "4"
	case "five", "v":
		return "5"
	case "six", "vi":
		return "6"
	case "seven", "vii":
		return "7"
	case "eight", "viii":
		return "8"
	case "nine", "ix":
		return "9"
	case "ten", "x":
		return "10"
	case "xi":
		return "11"
	case "xii":
		return "12"
	case "xiii":
		return "13"
	case "xiv":
		return "14"
	case "xv":
		return "15"
	case "xvi":
		return "16"
	case "xvii":
		return "17"
	case "xviii":
		return "18"
	case "xix":
		return "19"
	case "xx":
		return "20"
	}
	// Strip leading zeros on numeric volume tokens ("01" -> "1", "01.5" -> "1.5").
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return strconv.Itoa(n)
	}
	if whole, frac, ok := strings.Cut(s, "."); ok {
		if n, err := strconv.Atoi(whole); err == nil && n >= 0 {
			frac = strings.TrimRight(frac, "0")
			if frac == "" {
				return strconv.Itoa(n)
			}
			return strconv.Itoa(n) + "." + frac
		}
	}
	return lower
}

func hasExplicitSequence(b dupBookIndex) bool {
	return b.titleVol != "" || b.seriesSeqNorm != "" || b.partNum != "" || b.trailingNum != ""
}

func hasConflictingSeriesVolume(a, b dupBookIndex) bool {
	// 1. Conflicting explicit Part numbers (e.g., "Part 1" vs "Part 2", even inside the same volume).
	if a.partNum != "" && b.partNum != "" && a.partNum != b.partNum {
		return true
	}
	// 2. Both have explicit title volume/book numbers that disagree (e.g., "Vol. 1" vs "Vol. 2").
	if a.titleVol != "" && b.titleVol != "" && a.titleVol != b.titleVol {
		return true
	}
	// 3. Both have explicit SeriesIndex that disagree within the same/similar series (or blank series).
	if a.seriesSeqNorm != "" && b.seriesSeqNorm != "" && a.seriesSeqNorm != b.seriesSeqNorm {
		sameSeries := a.seriesNorm == "" || b.seriesNorm == "" ||
			a.seriesNorm == b.seriesNorm ||
			combinedStringSimilarity(a.seriesNorm, b.seriesNorm) >= 0.75
		if sameSeries {
			return true
		}
	}
	// 4. Cross-check explicit title volume against the other book's SeriesIndex.
	if a.titleVol != "" && b.seriesSeqNorm != "" && a.titleVol != b.seriesSeqNorm {
		return true
	}
	if b.titleVol != "" && a.seriesSeqNorm != "" && b.titleVol != a.seriesSeqNorm {
		return true
	}
	// 5. Standalone trailing edition/book numbers (e.g., "He Who Fights with Monsters 2" vs "... 3" or bare "...").
	if a.trailingNum != "" && b.trailingNum != "" && a.trailingNum != b.trailingNum {
		return true
	}
	if a.trailingNum != "" {
		otherExplicit := b.titleVol
		if otherExplicit == "" {
			otherExplicit = b.seriesSeqNorm
		}
		if otherExplicit != "" && a.trailingNum != otherExplicit {
			return true
		}
		if otherExplicit == "" && b.trailingNum == "" && a.trailingNum != "1" {
			return true
		}
	}
	if b.trailingNum != "" {
		otherExplicit := a.titleVol
		if otherExplicit == "" {
			otherExplicit = a.seriesSeqNorm
		}
		if otherExplicit != "" && b.trailingNum != otherExplicit {
			return true
		}
		if otherExplicit == "" && a.trailingNum == "" && b.trailingNum != "1" {
			return true
		}
	}
	// 6. Part >= 2 on one side against a bare unnumbered copy on the other side.
	if a.partNum != "" && a.partNum != "1" && b.partNum == "" && b.seriesSeqNorm == "" {
		return true
	}
	if b.partNum != "" && b.partNum != "1" && a.partNum == "" && a.seriesSeqNorm == "" {
		return true
	}
	return false
}

func hasConflictingSubtitles(a, b dupBookIndex) bool {
	// 1. Both books have substantive subtitles: require high subtitle similarity so
	// "Mushoku Tensei: Jobless Reincarnation" never collapses into "Redundant Reincarnation" or "Recollections".
	if a.subStem != "" && b.subStem != "" {
		return combinedStringSimilarity(a.subStem, b.subStem) < DupFuzzyTitleMinSimilarity
	}
	// 2. Asymmetric colon-prefix fallback guard:
	// When one book has NO substantive subtitle and the other DOES, allow colon-prefix
	// fallback for plain standalone books (e.g., "Sapiens" vs "Sapiens: A Brief History of Humankind"),
	// but veto multi-level colon titles ("A: B: C" vs bare "A") and asymmetric numbered/unnumbered
	// pairs (bare "Mushoku Tensei" vs "Mushoku Tensei: Jobless Reincarnation, Vol. 1", or
	// "Jobless Reincarnation, Vol. 1" vs "Jobless Reincarnation: Recollections").
	if a.subStem != "" || b.subStem != "" {
		subSide := a
		if b.subStem != "" {
			subSide = b
		}
		if subSide.subColonDepth >= 2 {
			return true
		}
		if hasExplicitSequence(a) != hasExplicitSequence(b) {
			return true
		}
	}
	return false
}

func matchFuzzyPair(a, b dupBookIndex) (confidence float64, reason string, ok bool) {
	if len([]rune(a.fuzzyTitle)) < DupMinStrippedTitleRunes || len([]rune(b.fuzzyTitle)) < DupMinStrippedTitleRunes {
		return 0, "", false
	}
	if !HasValidCoreMetadata(a.book.Author, a.book.Title) || !HasValidCoreMetadata(b.book.Author, b.book.Title) {
		return 0, "", false
	}
	if hasConflictingSeriesVolume(a, b) {
		return 0, "", false
	}
	if hasConflictingSubtitles(a, b) {
		return 0, "", false
	}

	authorSim := authorPairSimilarity(a, b)
	if authorSim < DupFuzzyAuthorMinSimilarity {
		return 0, "", false
	}

	baseSim := combinedStringSimilarity(a.fuzzyTitle, b.fuzzyTitle)
	if baseSim < DupFuzzyTitleMinSimilarity {
		return 0, "", false
	}

	titleSim := baseSim
	if a.subStem != "" && b.subStem != "" {
		subSim := combinedStringSimilarity(a.subStem, b.subStem)
		titleSim = 0.55*baseSim + 0.45*subSim
	}

	baseSimWeighted := 0.65*titleSim + 0.35*authorSim
	deltaPct, hasDur := pairwiseDurationDeltaPct(a.book.DurationSec, b.book.DurationSec)
	if !hasDur {
		return min(0.82, max(0.70, baseSimWeighted*0.84)), "Fuzzy Title + Author (duration unprobed)", true
	}

	switch {
	case deltaPct <= DupSameRecordingMaxDeltaPct:
		conf := max(DupFuzzyHighConfFloor, min(0.95, baseSimWeighted*0.92+0.08))
		return conf, fmt.Sprintf("Fuzzy Title + Author (%.1f%% runtime delta - same recording)", deltaPct), true
	case deltaPct <= DupModerateDeltaMaxPct:
		conf := min(0.85, max(0.72, baseSimWeighted*0.85))
		return conf, fmt.Sprintf("Fuzzy Title + Author (%.1f%% runtime delta)", deltaPct), true
	default:
		conf := min(DupFuzzyLargeDeltaMaxConf, max(0.52, baseSimWeighted*0.70))
		return conf, fmt.Sprintf("Fuzzy Title + Author (%.1f%% runtime delta - check abridged/narrator/omnibus)", deltaPct), true
	}
}

func authorPairSimilarity(a, b dupBookIndex) float64 {
	if a.authorNorm == "" || b.authorNorm == "" {
		return 0
	}
	if a.authorNorm == b.authorNorm {
		return 1.0
	}
	best := combinedStringSimilarity(a.authorNorm, b.authorNorm)
	// Compare individual authors when one book includes co-authors (e.g. "Christopher Hall, Maxlex" vs "Christopher Hall").
	for _, pa := range a.authorParts {
		for _, pb := range b.authorParts {
			if pa == pb {
				if 0.90 > best {
					best = 0.90
				}
				continue
			}
			sim := combinedStringSimilarity(pa, pb) * 0.92
			if sim > best {
				best = sim
			}
		}
	}
	return best
}

func combinedStringSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1.0
	}
	levSim := levenshteinSimilarity(a, b)
	tokSim := tokenDiceSimilarity(strings.Fields(a), strings.Fields(b))
	if tokSim > levSim {
		return 0.60*tokSim + 0.40*levSim
	}
	return 0.70*levSim + 0.30*tokSim
}

func tokenDiceSimilarity(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	setA := make(map[string]struct{}, len(a))
	for _, t := range a {
		setA[t] = struct{}{}
	}
	setB := make(map[string]struct{}, len(b))
	for _, t := range b {
		setB[t] = struct{}{}
	}
	inter := 0
	for t := range setA {
		if _, ok := setB[t]; ok {
			inter++
		}
	}
	return (2.0 * float64(inter)) / float64(len(setA)+len(setB))
}

func levenshteinSimilarity(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	maxLen := max(la, lb)
	if maxLen == 0 {
		return 1.0
	}
	// Quick length-ratio bound: if even zero substitutions couldn't reach 0.50, skip DP.
	if absInt(la-lb)*2 > maxLen {
		return float64(maxLen-absInt(la-lb)) / float64(maxLen) * 0.5
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			curr[j] = min(del, min(ins, sub))
		}
		prev, curr = curr, prev
	}
	return 1.0 - float64(prev[lb])/float64(maxLen)
}

func pairwiseDurationDeltaPct(durA, durB float64) (float64, bool) {
	if durA <= 0 || durB <= 0 {
		return 0, false
	}
	hi := max(durA, durB)
	return (math.Abs(durA-durB) / hi) * 100.0, true
}

func canonicalPairKey(idA, idB string) [2]string {
	if idA > idB {
		return [2]string{idB, idA}
	}
	return [2]string{idA, idB}
}

func tierRank(t store.DuplicateMatchTier) int {
	switch t {
	case store.DupTierExactFingerprint:
		return 1
	case store.DupTierExactASIN:
		return 2
	case store.DupTierExactAuthorTitle:
		return 3
	default:
		return 4
	}
}

func edgeBetter(a, b dupCandidateEdge) bool {
	ra, rb := tierRank(a.tier), tierRank(b.tier)
	if ra != rb {
		return ra < rb
	}
	return a.confidence > b.confidence
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
