package pipeline_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func seedShelvedBook(t *testing.T, st *store.Store, b store.Book) string {
	t.Helper()
	if b.ForgeID == "" {
		id, err := identity.NewForgeID()
		if err != nil {
			t.Fatalf("NewForgeID: %v", err)
		}
		b.ForgeID = id
	}
	b.Disposition = store.DispositionShelved
	if b.RelativePath == "" {
		b.RelativePath = b.Author + "/" + b.Title + "/" + b.ForgeID + "." + b.Format
	}
	if _, err := st.CreateBook(context.Background(), b); err != nil {
		t.Fatalf("CreateBook(%s): %v", b.Title, err)
	}
	return b.ForgeID
}

func TestStage4A_Tier1DeterministicMatching(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	// 1. Fingerprint match (identical fingerprint despite different titles/no ASIN).
	fpA := seedShelvedBook(t, st, store.Book{
		Author:       "Author FP",
		Title:        "Copy Alpha",
		Fingerprint:  "sha256:identical-fp-001",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  36000,
		ChapterCount: intPtr(20),
		HasCover:     boolPtr(true),
	})
	fpB := seedShelvedBook(t, st, store.Book{
		Author:       "Author FP",
		Title:        "Copy Beta Rip",
		Fingerprint:  "sha256:identical-fp-001",
		Format:       "mp3",
		BitrateKbps:  192,
		DurationSec:  36000,
		TrackCount:   intPtr(12),
	})

	// 2. ASIN match (same ASIN, different filenames/formats).
	asinA := seedShelvedBook(t, st, store.Book{
		Author:       "Frank Herbert",
		Title:        "Dune",
		AudibleASIN:  "B002V1OF70",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  75600,
		ChapterCount: intPtr(48),
	})
	asinB := seedShelvedBook(t, st, store.Book{
		Author:       "Herbert, Frank",
		Title:        "Dune (2007 Edition)",
		AudibleASIN:  "b002v1of70",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  75610,
		ChapterCount: intPtr(0),
	})

	// 3. Exact normalized Author + Title match (different punctuation/spacing).
	atA := seedShelvedBook(t, st, store.Book{
		Author:       "J.R.R. Tolkien",
		Title:        "The Hobbit",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  40000,
		ChapterCount: intPtr(19),
	})
	atB := seedShelvedBook(t, st, store.Book{
		Author:       "J. R. R. Tolkien",
		Title:        "The Hobbit!",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  40050,
		ChapterCount: intPtr(19),
	})

	// 4. Unrelated book that must not be grouped.
	seedShelvedBook(t, st, store.Book{
		Author:      "Ursula K. Le Guin",
		Title:       "A Wizard of Earthsea",
		Format:      "m4b",
		DurationSec: 25000,
	})

	sum, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil {
		t.Fatalf("ScanLibraryDuplicates: %v", err)
	}
	if sum.TotalGroups != 3 || sum.ExactGroups != 3 || sum.FuzzyGroups != 0 {
		t.Fatalf("unexpected scan summary: %+v", sum)
	}

	groups, total, err := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "exact"})
	if err != nil || total != 3 || len(groups) != 3 {
		t.Fatalf("ListDuplicateGroups(exact) = (%d, %d, %v), want 3", len(groups), total, err)
	}

	// Groups are ordered exact_fingerprint -> exact_asin -> exact_author_title.
	if groups[0].MatchTier != store.DupTierExactFingerprint || groups[0].RecommendedBookID != fpA {
		t.Errorf("group[0] = (tier=%s, rec=%s), want (exact_fingerprint, %s) [members=%d, fpB=%s]", groups[0].MatchTier, groups[0].RecommendedBookID, fpA, len(groups[0].Members), fpB)
	}
	if groups[1].MatchTier != store.DupTierExactASIN || groups[1].RecommendedBookID != asinA {
		t.Errorf("group[1] = (tier=%s, rec=%s), want (exact_asin, %s) [asinB=%s]", groups[1].MatchTier, groups[1].RecommendedBookID, asinA, asinB)
	}
	if groups[2].MatchTier != store.DupTierExactAuthorTitle || groups[2].RecommendedBookID != atA {
		t.Errorf("group[2] = (tier=%s, rec=%s), want (exact_author_title, %s) [atB=%s]", groups[2].MatchTier, groups[2].RecommendedBookID, atA, atB)
	}
}

func TestStage4A_Tier2FuzzyDurationDeltaAndSeriesVolumeGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	// 1. High-confidence Tier 2 fuzzy match (subtitle + "(Unabridged)" stripped, 0.5% runtime delta <= 2%).
	seedShelvedBook(t, st, store.Book{
		Author:       "Andy Weir",
		Title:        "Project Hail Mary",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  58000,
		ChapterCount: intPtr(30),
		HasCover:     boolPtr(true),
	})
	seedShelvedBook(t, st, store.Book{
		Author:       "Andy Weir",
		Title:        "Project Hail Mary: A Novel (Unabridged)",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  58290, // +0.5% delta
		ChapterCount: intPtr(30),
	})

	// 2. Large runtime delta fuzzy match (abridged vs unabridged: ~40% runtime delta -> lower confidence + warning).
	seedShelvedBook(t, st, store.Book{
		Author:       "Stephen King",
		Title:        "The Stand",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  172000,
		ChapterCount: intPtr(78),
	})
	seedShelvedBook(t, st, store.Book{
		Author:       "Stephen King",
		Title:        "The Stand (Abridged)",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  103200, // -40% delta
		ChapterCount: intPtr(40),
	})

	// 3. Series-volume false-positive guard: Book 1 vs Book 2 in the SAME series MUST NOT fuzzy-match!
	seedShelvedBook(t, st, store.Book{
		Author:      "Aveline Starling-Snow",
		Title:       "Symbiosis: The Benevolent Parasite Book 1",
		Series:      "Symbiosis",
		SeriesIndex: "1",
		AudibleASIN: "B0HNV25FYD",
		Format:      "m4b",
		DurationSec: 23000,
	})
	seedShelvedBook(t, st, store.Book{
		Author:      "Aveline Starling-Snow",
		Title:       "Symbiosis: The Benevolent Parasite Book 2",
		Series:      "Symbiosis",
		SeriesIndex: "2",
		AudibleASIN: "B0HNV25FYE",
		Format:      "m4b",
		DurationSec: 23100,
	})

	// 4. Compatible volume numbers ("Dune" #1 vs "Dune, Book 1 (Unabridged)" with blank series_index) SHOULD match!
	seedShelvedBook(t, st, store.Book{
		Author:       "Will Wight",
		Title:        "Unsouled",
		Series:       "Cradle",
		SeriesIndex:  "1",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  31000,
		ChapterCount: intPtr(22),
	})
	seedShelvedBook(t, st, store.Book{
		Author:       "Will Wight",
		Title:        "Cradle, Book 1: Unsouled (Unabridged)",
		Series:       "Cradle",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  31100,
		ChapterCount: intPtr(22),
	})

	sum, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil {
		t.Fatalf("ScanLibraryDuplicates: %v", err)
	}
	if sum.TotalGroups != 3 || sum.FuzzyGroups != 3 {
		t.Fatalf("expected 3 fuzzy groups (PHM, Stand, Unsouled) and 0 false positives on Symbiosis #1/#2, got %+v", sum)
	}

	groups, _, err := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "fuzzy"})
	if err != nil || len(groups) != 3 {
		t.Fatalf("ListDuplicateGroups(fuzzy) = (%d, %v), want 3", len(groups), err)
	}

	var foundPHM, foundStand bool
	for _, g := range groups {
		title0 := g.Members[0].Book.Title
		if strings.Contains(title0, "Project Hail Mary") {
			foundPHM = true
			if g.Confidence < pipeline.DupFuzzyHighConfFloor {
				t.Errorf("PHM same-recording confidence = %.2f, want >= %.2f", g.Confidence, pipeline.DupFuzzyHighConfFloor)
			}
			if !strings.Contains(strings.ToLower(g.MatchReason), "same recording") {
				t.Errorf("PHM match_reason = %q, expected same recording note", g.MatchReason)
			}
			if math.Abs(g.Members[1].DurationDeltaPct) > pipeline.DupSameRecordingMaxDeltaPct {
				t.Errorf("PHM member[1] delta = %.2f%%, want <= 2%%", g.Members[1].DurationDeltaPct)
			}
		}
		if strings.Contains(title0, "Stand") {
			foundStand = true
			if g.Confidence > pipeline.DupFuzzyLargeDeltaMaxConf {
				t.Errorf("Stand large-delta confidence = %.2f, want <= %.2f", g.Confidence, pipeline.DupFuzzyLargeDeltaMaxConf)
			}
			if g.Members[1].DurationDeltaPct >= -10.0 {
				t.Errorf("Stand abridged member delta = %.2f%%, want < -10%%", g.Members[1].DurationDeltaPct)
			}
		}
	}
	if !foundPHM || !foundStand {
		t.Fatalf("missing expected fuzzy groups (foundPHM=%v, foundStand=%v)", foundPHM, foundStand)
	}
}

func TestStage4A_TransitiveGroupingIgnoredPairsAndStaleCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	// 3 copies of the same book linked transitively:
	// Copy 1 & Copy 2 share ASIN; Copy 2 & Copy 3 share Fingerprint -> must form ONE group of 3.
	c1 := seedShelvedBook(t, st, store.Book{
		Author:       "Brandon Sanderson",
		Title:        "Mistborn",
		AudibleASIN:  "B002V0QCYU",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  88000,
		ChapterCount: intPtr(38),
		HasCover:     boolPtr(true),
	})
	c2 := seedShelvedBook(t, st, store.Book{
		Author:       "Brandon Sanderson",
		Title:        "The Final Empire",
		AudibleASIN:  "B002V0QCYU",
		Fingerprint:  "sha256:mistborn-fp",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  88050,
		ChapterCount: intPtr(38),
	})
	c3 := seedShelvedBook(t, st, store.Book{
		Author:      "Sanderson, Brandon",
		Title:       "Mistborn Book 1 Rip",
		Fingerprint: "sha256:mistborn-fp",
		Format:      "mp3",
		BitrateKbps: 192,
		DurationSec: 88100,
		TrackCount:  intPtr(25),
	})

	sum, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil {
		t.Fatalf("ScanLibraryDuplicates: %v", err)
	}
	if sum.TotalGroups != 1 {
		t.Fatalf("expected 1 transitive group of 3, got %+v", sum)
	}
	groups, _, err := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{})
	if err != nil || len(groups) != 1 || len(groups[0].Members) != 3 {
		t.Fatalf("expected 1 group with 3 members, got %+v (err=%v)", groups, err)
	}
	if groups[0].RecommendedBookID != c1 || !groups[0].Members[0].IsRecommended {
		t.Errorf("expected c1 (%s) recommended first, got %s", c1, groups[0].RecommendedBookID)
	}

	// Mark (c1, c3) ignored -> next scan must NOT place c1 and c3 in the same group even transitively via c2!
	if err := st.AddIgnoredDuplicatePair(ctx, c3, c1); err != nil {
		t.Fatalf("AddIgnoredDuplicatePair: %v", err)
	}
	if ignored, err := st.IsDuplicatePairIgnored(ctx, c1, c3); err != nil || !ignored {
		t.Fatalf("IsDuplicatePairIgnored = (%v, %v), want (true, nil)", ignored, err)
	}

	if _, err := p.ScanLibraryDuplicates(ctx, nil); err != nil {
		t.Fatalf("rescan with ignored pair: %v", err)
	}
	groupsAfterIgnore, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{})
	for _, g := range groupsAfterIgnore {
		has1, has3 := false, false
		for _, m := range g.Members {
			if m.Book.ForgeID == c1 {
				has1 = true
			}
			if m.Book.ForgeID == c3 {
				has3 = true
			}
		}
		if has1 && has3 {
			t.Fatalf("ignored pair (c1, c3) was transitively merged into group %d!", g.ID)
		}
	}

	// Delete c2 from SQLite: the remaining 2-book group loses c2 and must auto-prune cleanly via trigger!
	if err := st.DeleteBook(ctx, c2); err != nil {
		t.Fatalf("DeleteBook(c2): %v", err)
	}
	counts, err := st.CountDuplicateGroups(ctx)
	if err != nil {
		t.Fatalf("CountDuplicateGroups: %v", err)
	}
	if counts.TotalOpen != 0 {
		t.Errorf("expected singleton group pruned after deleting c2, got counts=%+v", counts)
	}
}

func TestStage4A_RecommendedKeepStrictPriority(t *testing.T) {
	t.Parallel()

	// 1. Single-file M4B beats MP3 even when MP3 has higher bitrate & cover.
	m4bLow := store.Book{ForgeID: "id-m4b", Format: "m4b", BitrateKbps: 64, ChapterCount: intPtr(0)}
	mp3High := store.Book{ForgeID: "id-mp3", Format: "mp3", BitrateKbps: 320, TrackCount: intPtr(10), HasCover: boolPtr(true), AudibleASIN: "B000000001"}
	if pipeline.ScoreBookForKeep(m4bLow) <= pipeline.ScoreBookForKeep(mp3High) {
		t.Errorf("M4B (%d) must beat MP3/multi-file (%d)", pipeline.ScoreBookForKeep(m4bLow), pipeline.ScoreBookForKeep(mp3High))
	}

	// 2. Chaptered M4B beats unchaptered M4B even when unchaptered has higher bitrate.
	m4bCh := store.Book{ForgeID: "id-ch", Format: "m4b", BitrateKbps: 64, ChapterCount: intPtr(15)}
	m4bNoCh := store.Book{ForgeID: "id-noch", Format: "m4b", BitrateKbps: 256, ChapterCount: intPtr(0), HasCover: boolPtr(true)}
	if pipeline.ScoreBookForKeep(m4bCh) <= pipeline.ScoreBookForKeep(m4bNoCh) {
		t.Errorf("chaptered M4B (%d) must beat unchaptered M4B (%d)", pipeline.ScoreBookForKeep(m4bCh), pipeline.ScoreBookForKeep(m4bNoCh))
	}

	// 3. Higher bitrate beats lower bitrate when both are chaptered M4B.
	m4b128 := store.Book{ForgeID: "id-128", Format: "m4b", BitrateKbps: 128, ChapterCount: intPtr(15)}
	m4b64 := store.Book{ForgeID: "id-64", Format: "m4b", BitrateKbps: 64, ChapterCount: intPtr(15), HasCover: boolPtr(true), AudibleASIN: "B000000002"}
	if pipeline.ScoreBookForKeep(m4b128) <= pipeline.ScoreBookForKeep(m4b64) {
		t.Errorf("128k M4B (%d) must beat 64k M4B (%d)", pipeline.ScoreBookForKeep(m4b128), pipeline.ScoreBookForKeep(m4b64))
	}

	// 4. Cover + metadata completeness breaks ties at identical format, chapters, and bitrate.
	m4bRich := store.Book{ForgeID: "id-rich", Format: "m4b", BitrateKbps: 64, ChapterCount: intPtr(15), HasCover: boolPtr(true), AudibleASIN: "B000000003", Narrator: "Ray Porter"}
	m4bBare := store.Book{ForgeID: "id-bare", Format: "m4b", BitrateKbps: 64, ChapterCount: intPtr(15), HasCover: boolPtr(false)}
	if pipeline.ScoreBookForKeep(m4bRich) <= pipeline.ScoreBookForKeep(m4bBare) {
		t.Errorf("rich-metadata M4B (%d) must beat bare M4B (%d)", pipeline.ScoreBookForKeep(m4bRich), pipeline.ScoreBookForKeep(m4bBare))
	}

	reason := pipeline.BuildRecommendReason(m4b128, []store.Book{mp3High, m4b64})
	if !strings.Contains(reason, "M4B") || !strings.Contains(reason, "128 kbps") {
		t.Errorf("BuildRecommendReason = %q, expected M4B and bitrate explanation", reason)
	}
}
