package audible_test

import (
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/audible"
)

func TestCheckRuntimeVariance_FuzzyTolerance(t *testing.T) {
	t.Parallel()

	// 2 minutes off on a 10h book (intro/outro stripped) -> clean match, no warning.
	_, _, warn := audible.CheckRuntimeVariance(10*3600, 10*3600+120)
	if warn != "" {
		t.Errorf("expected no warning for 2-min diff, got %q", warn)
	}

	// 2.5 minutes off on a 20-min short story (within 3-min flat grace) -> clean match.
	_, _, warn = audible.CheckRuntimeVariance(20*60, 22*60+30)
	if warn != "" {
		t.Errorf("expected no warning within 3-min grace, got %q", warn)
	}

	// 25% off on a 10h book (different narrator / abridged) -> runtime warning.
	_, pct, warn := audible.CheckRuntimeVariance(10*3600, 7.5*3600)
	if warn == "" || !strings.Contains(warn, "Runtime mismatch") {
		t.Errorf("expected Runtime mismatch warning, got %q (pct=%.2f)", warn, pct)
	}
}

func TestRankCandidates_OrderingAndCaps(t *testing.T) {
	t.Parallel()

	products := []audible.Product{
		{
			ASIN:        "B000000001",
			Title:       "Dune",
			Author:      "Frank Herbert",
			DurationSec: 12 * 3600, // very different runtime (abridged)
		},
		{
			ASIN:        "B000000002",
			Title:       "Dune",
			Author:      "Frank Herbert",
			DurationSec: 21*3600 + 60, // 1 min off from 21h
		},
		{
			ASIN:        "B000000003",
			Title:       "Dune",
			Author:      "", // missing author
			DurationSec: 21 * 3600,
		},
	}

	ranked := audible.RankCandidates("Dune", "Frank Herbert", "", 21*3600, products)
	if len(ranked) != 3 {
		t.Fatalf("len(ranked) = %d, want 3", len(ranked))
	}
	if ranked[0].Product.ASIN != "B000000002" {
		t.Errorf("top match = %s, want B000000002", ranked[0].Product.ASIN)
	}
	if ranked[0].RuntimeWarning != "" {
		t.Errorf("top match unexpected RuntimeWarning = %q", ranked[0].RuntimeWarning)
	}
	if ranked[0].Confidence < 0.90 {
		t.Errorf("top match confidence = %.2f, want >= 0.90", ranked[0].Confidence)
	}

	// Runtime mismatch candidate should be capped <= 0.75 and have RuntimeWarning.
	for _, r := range ranked {
		if r.Product.ASIN == "B000000001" {
			if r.RuntimeWarning == "" {
				t.Error("expected RuntimeWarning on abridged edition")
			}
			if r.Confidence > 0.75 {
				t.Errorf("runtime mismatch confidence = %.2f, want <= 0.75", r.Confidence)
			}
		}
		if r.Product.ASIN == "B000000003" {
			if !r.MissingCoreMeta {
				t.Error("expected MissingCoreMeta=true when Author is blank")
			}
			if r.Confidence > 0.60 {
				t.Errorf("missing core meta confidence = %.2f, want <= 0.60", r.Confidence)
			}
		}
	}
}
