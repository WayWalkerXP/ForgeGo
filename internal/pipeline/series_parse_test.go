package pipeline_test

import (
	"reflect"
	"testing"

	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStage5_ParseSeriesSequenceTableDriven(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		raw          string
		wantCovered  []int
		wantSortKey  float64
		wantInt      bool
		wantOmnibus  bool
		wantNovella  bool
		wantPrequel  bool
		wantUnnum    bool
		wantDisplay  string
		wantSubOrder int
	}{
		{
			name:        "plain integer 1",
			raw:         "1",
			wantCovered: []int{1},
			wantSortKey: 1,
			wantInt:     true,
			wantDisplay: "#1",
		},
		{
			name:        "leading zero 03",
			raw:         "03",
			wantCovered: []int{3},
			wantSortKey: 3,
			wantInt:     true,
			wantDisplay: "#3",
		},
		{
			name:        "integer formatted with trailing .0",
			raw:         "3.0",
			wantCovered: []int{3},
			wantSortKey: 3,
			wantInt:     true,
			wantDisplay: "#3",
		},
		{
			name:        "Book 2 prefix",
			raw:         "Book 2",
			wantCovered: []int{2},
			wantSortKey: 2,
			wantInt:     true,
			wantDisplay: "#2",
		},
		{
			name:        "Vol. 4 prefix",
			raw:         "Vol. 4",
			wantCovered: []int{4},
			wantSortKey: 4,
			wantInt:     true,
			wantDisplay: "#4",
		},
		{
			name:        "hash #5",
			raw:         "#5",
			wantCovered: []int{5},
			wantSortKey: 5,
			wantInt:     true,
			wantDisplay: "#5",
		},
		{
			name:        "2 of 5",
			raw:         "2 of 5",
			wantCovered: []int{2},
			wantSortKey: 2,
			wantInt:     true,
			wantDisplay: "#2",
		},
		{
			name:        "Book 2 of 5",
			raw:         "Book 2 of 5",
			wantCovered: []int{2},
			wantSortKey: 2,
			wantInt:     true,
			wantDisplay: "#2",
		},
		{
			name:        "Roman numeral Vol. IV",
			raw:         "Vol. IV",
			wantCovered: []int{4},
			wantSortKey: 4,
			wantInt:     true,
			wantDisplay: "#4",
		},
		{
			name:         "Book 2 Part 1 keeps single book slot 2 with suborder",
			raw:          "Book 2, Part 1",
			wantCovered:  []int{2},
			wantSortKey:  2,
			wantInt:      true,
			wantDisplay:  "#2",
			wantSubOrder: 1,
		},
		{
			name:        "omnibus hyphen 1-3",
			raw:         "1-3",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "omnibus en-dash 1–3",
			raw:         "1–3",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "omnibus Books 1-3",
			raw:         "Books 1-3",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "omnibus 1 to 3",
			raw:         "1 to 3",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "omnibus comma list 1, 2, 3",
			raw:         "1, 2, 3",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "omnibus combined 1-3, 4",
			raw:         "1-3, 4",
			wantCovered: []int{1, 2, 3, 4},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–4",
		},
		{
			name:        "omnibus Books 1-3 of 6",
			raw:         "Books 1-3 of 6",
			wantCovered: []int{1, 2, 3},
			wantSortKey: 1,
			wantOmnibus: true,
			wantDisplay: "#1–3",
		},
		{
			name:        "prequel 0",
			raw:         "0",
			wantSortKey: 0,
			wantPrequel: true,
			wantDisplay: "#0",
		},
		{
			name:        "prequel novella 0.5",
			raw:         "0.5",
			wantSortKey: 0.5,
			wantNovella: true,
			wantPrequel: true,
			wantDisplay: "#0.5",
		},
		{
			name:        "prequel novella .5",
			raw:         ".5",
			wantSortKey: 0.5,
			wantNovella: true,
			wantPrequel: true,
			wantDisplay: "#0.5",
		},
		{
			name:        "mid-series novella 1.5",
			raw:         "1.5",
			wantSortKey: 1.5,
			wantNovella: true,
			wantDisplay: "#1.5",
		},
		{
			name:        "mid-series novella Book 2.5",
			raw:         "Book 2.5",
			wantSortKey: 2.5,
			wantNovella: true,
			wantDisplay: "#2.5",
		},
		{
			name:        "empty string",
			raw:         "",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
		{
			name:        "non-numeric Prequel",
			raw:         "Prequel",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
		{
			name:        "non-numeric Companion",
			raw:         "Companion",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
		{
			name:        "non-numeric Anthology",
			raw:         "Anthology",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
		{
			name:        "year range rejected as unnumbered",
			raw:         "1999-2004",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
		{
			name:        "inverted range rejected as unnumbered",
			raw:         "5-2",
			wantUnnum:   true,
			wantDisplay: "Unnumbered",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := pipeline.ParseSeriesSequence(tc.raw)
			if !reflect.DeepEqual(got.CoveredInts, tc.wantCovered) {
				t.Errorf("CoveredInts = %v, want %v (full=%+v)", got.CoveredInts, tc.wantCovered, got)
			}
			if !tc.wantUnnum && got.SortKey != tc.wantSortKey {
				t.Errorf("SortKey = %v, want %v", got.SortKey, tc.wantSortKey)
			}
			if got.IsInteger != tc.wantInt || got.IsOmnibus != tc.wantOmnibus ||
				got.IsNovella != tc.wantNovella || got.IsPrequel != tc.wantPrequel ||
				got.IsUnnumbered != tc.wantUnnum {
				t.Errorf("flags mismatch: got=(int:%v omn:%v nov:%v preq:%v unnum:%v), want=(int:%v omn:%v nov:%v preq:%v unnum:%v)",
					got.IsInteger, got.IsOmnibus, got.IsNovella, got.IsPrequel, got.IsUnnumbered,
					tc.wantInt, tc.wantOmnibus, tc.wantNovella, tc.wantPrequel, tc.wantUnnum)
			}
			if got.Display != tc.wantDisplay {
				t.Errorf("Display = %q, want %q", got.Display, tc.wantDisplay)
			}
			if got.SubOrder != tc.wantSubOrder {
				t.Errorf("SubOrder = %d, want %d", got.SubOrder, tc.wantSubOrder)
			}
		})
	}
}

func TestStage5_ComputeSeriesGapsTableDriven(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		seqs        []string
		wantMin     int
		wantMax     int
		wantCovered int
		wantMissing []int
	}{
		{
			name:        "complete run 1..4",
			seqs:        []string{"1", "2", "3", "4"},
			wantMin:     1,
			wantMax:     4,
			wantCovered: 4,
			wantMissing: nil,
		},
		{
			name:        "middle gaps 1, 2, [3], 4, [5], 6",
			seqs:        []string{"1", "2", "4", "6"},
			wantMin:     1,
			wantMax:     6,
			wantCovered: 4,
			wantMissing: []int{3, 5},
		},
		{
			name:        "leading gap [1], 2, 3",
			seqs:        []string{"2", "3"},
			wantMin:     2,
			wantMax:     3,
			wantCovered: 2,
			wantMissing: []int{1},
		},
		{
			name:        "omnibus 1-3 + 4 satisfies 1..4 with zero gaps",
			seqs:        []string{"Books 1-3", "4"},
			wantMin:     1,
			wantMax:     4,
			wantCovered: 4,
			wantMissing: nil,
		},
		{
			name:        "novellas and prequels including 3.5 above max never invent gaps",
			seqs:        []string{"0", "0.5", "1", "1.5", "2", "3", "3.5"},
			wantMin:     1,
			wantMax:     3,
			wantCovered: 3,
			wantMissing: nil,
		},
		{
			name:        "duplicate sequence numbers (e.g. dramatized + standard Book 2) do not distort gaps",
			seqs:        []string{"1", "2", "Book 2", "4"},
			wantMin:     1,
			wantMax:     4,
			wantCovered: 3,
			wantMissing: []int{3},
		},
		{
			name:        "unnumbered and prequel-only series yield zero gaps",
			seqs:        []string{"", "Prequel", "0", "0.5"},
			wantMin:     0,
			wantMax:     0,
			wantCovered: 0,
			wantMissing: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed := make([]pipeline.ParsedSequence, len(tc.seqs))
			for i, raw := range tc.seqs {
				parsed[i] = pipeline.ParseSeriesSequence(raw)
			}
			minInt, maxInt, covered, missing := pipeline.ComputeSeriesGaps(parsed)
			if minInt != tc.wantMin || maxInt != tc.wantMax || covered != tc.wantCovered || !reflect.DeepEqual(missing, tc.wantMissing) {
				t.Errorf("ComputeSeriesGaps(%v) = (min=%d max=%d cov=%d missing=%v), want (min=%d max=%d cov=%d missing=%v)",
					tc.seqs, minInt, maxInt, covered, missing, tc.wantMin, tc.wantMax, tc.wantCovered, tc.wantMissing)
			}
		})
	}
}

func TestStage5_ParseBookSeriesSequenceFallback(t *testing.T) {
	t.Parallel()

	// Fallback extracts "Books 1-3" from title when series_index is blank.
	omn := pipeline.ParseBookSeriesSequence(store.Book{
		Series: "Cradle",
		Title:  "Cradle: Foundation (Books 1-3)",
	})
	if !omn.IsOmnibus || !omn.FromTitleFallback || !reflect.DeepEqual(omn.CoveredInts, []int{1, 2, 3}) {
		t.Errorf("title omnibus fallback = %+v, want omnibus [1,2,3] with FromTitleFallback=true", omn)
	}

	// Fallback extracts "<Series> 2" when series_index is blank.
	seq2 := pipeline.ParseBookSeriesSequence(store.Book{
		Series: "He Who Fights with Monsters",
		Title:  "He Who Fights with Monsters 2",
	})
	if !seq2.IsInteger || !seq2.FromTitleFallback || !reflect.DeepEqual(seq2.CoveredInts, []int{2}) {
		t.Errorf("trailing series number fallback = %+v, want [2]", seq2)
	}

	// Non-series title numbers like "1984" must NOT be falsely extracted.
	noSeq := pipeline.ParseBookSeriesSequence(store.Book{
		Series: "Dystopian Classics",
		Title:  "1984",
	})
	if !noSeq.IsUnnumbered {
		t.Errorf("expected 1984 to stay unnumbered, got %+v", noSeq)
	}
}
