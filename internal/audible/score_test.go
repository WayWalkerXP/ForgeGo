package audible_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestBestUnattendedMatch_FallsBackWhenASINMissingTitleOrAuthor(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/1.0/catalog/products/B00GOOD001"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"product": map[string]any{
					"asin":               "B00GOOD001",
					"title":              "Dune",
					"authors":            []map[string]string{{"name": "Frank Herbert"}},
					"runtime_length_min": 1260,
				},
			})
		case strings.HasPrefix(r.URL.Path, "/1.0/catalog/products/B00STUB001"):
			// Retired ASIN returns stub with missing author.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"product": map[string]any{
					"asin":               "B00STUB001",
					"title":              "Dune",
					"authors":            []map[string]string{},
					"runtime_length_min": 1260,
				},
			})
		case strings.HasPrefix(r.URL.Path, "/1.0/catalog/products/B00MISS001"):
			w.WriteHeader(http.StatusNotFound)
		default:
			// Fallback keyword search returns the replacement edition with full metadata.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []map[string]any{
					{
						"asin":               "B00NEWED01",
						"title":              "Dune",
						"authors":            []map[string]string{{"name": "Frank Herbert"}},
						"runtime_length_min": 1261,
					},
				},
			})
		}
	}))
	defer ts.Close()

	client := audible.NewClient(audible.ClientOptions{
		DefaultRegion:    "us",
		BaseURLOverrides: map[string]string{"us": ts.URL},
	})
	ctx := context.Background()

	// 1. Complete ASIN hit returns directly without searching.
	got := client.BestUnattendedMatch(ctx, "Dune", "Frank Herbert", "B00GOOD001", 1260*60, audible.LookupOptions{})
	if got == nil || got.Product.ASIN != "B00GOOD001" {
		t.Fatalf("complete ASIN match = %+v, want B00GOOD001", got)
	}

	// 2. Stub ASIN (missing author) falls back to Title+Author search and finds replacement ASIN.
	got = client.BestUnattendedMatch(ctx, "Dune", "Frank Herbert", "B00STUB001", 1260*60, audible.LookupOptions{})
	if got == nil || got.Product.ASIN != "B00NEWED01" || got.Product.Author != "Frank Herbert" {
		t.Fatalf("stub ASIN fallback = %+v, want B00NEWED01 with author", got)
	}

	// 3. 404 ASIN falls back to Title+Author search.
	got = client.BestUnattendedMatch(ctx, "Dune", "Frank Herbert", "B00MISS001", 1260*60, audible.LookupOptions{})
	if got == nil || got.Product.ASIN != "B00NEWED01" {
		t.Fatalf("404 ASIN fallback = %+v, want B00NEWED01", got)
	}
}
