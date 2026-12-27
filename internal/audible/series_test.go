package audible_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestSeries_ResolveID_OverrideASINFirstAndSearchFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "series_resolve.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var relHits atomic.Int32
	var searchHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1.0/catalog/products/B00BOOK001":
			relHits.Add(1)
			// Product belongs to two series: a broad universe and the exact local series.
			_, _ = w.Write([]byte(`{
				"product": {
					"asin": "B00BOOK001",
					"title": "Unsouled",
					"series": [
						{"asin": "B00UNIV999", "title": "Willverse", "sequence": "1"},
						{"asin": "B07GVRN95T", "title": "Cradle", "sequence": "1"}
					]
				}
			}`))
		case "/1.0/catalog/products/B00NOSE001":
			relHits.Add(1)
			_, _ = w.Write([]byte(`{"product": {"asin": "B00NOSE001", "title": "Orphan Book"}}`))
		case "/1.0/catalog/products":
			searchHits.Add(1)
			kw := strings.ToLower(r.URL.Query().Get("keywords"))
			if strings.Contains(kw, "expanse") {
				_, _ = w.Write([]byte(`{
					"products": [
						{
							"asin": "B073H9PF2D",
							"title": "Leviathan Wakes",
							"authors": [{"name": "James S. A. Corey"}],
							"series": [{"asin": "B008Y45GCQ", "title": "The Expanse", "sequence": "1"}]
						}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{"products": []}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := audible.NewClient(audible.ClientOptions{
		Store:              st,
		DefaultRegion:      audible.RegionUS,
		MinRequestInterval: -1,
		BaseURLOverrides:   map[string]string{audible.RegionUS: srv.URL, audible.RegionUK: srv.URL},
	})

	// 1. Manual override returns immediately without HTTP requests.
	ov, err := client.ResolveSeriesID(ctx, "Cradle", "Will Wight", []string{"B00BOOK001"}, "b09custom1", audible.LookupOptions{Locale: "uk"})
	if err != nil {
		t.Fatalf("ResolveSeriesID override: %v", err)
	}
	if ov.SeriesID != "B09CUSTOM1" || ov.Source != "override" || ov.Region != "uk" {
		t.Fatalf("unexpected override resolution: %+v", ov)
	}
	if relHits.Load() != 0 || searchHits.Load() != 0 {
		t.Errorf("override should not hit HTTP, got rel=%d search=%d", relHits.Load(), searchHits.Load())
	}

	// Invalid override ASIN fails cleanly.
	if _, err := client.ResolveSeriesID(ctx, "Cradle", "Will Wight", nil, "NOT-AN-ASIN", audible.LookupOptions{}); !errors.Is(err, audible.ErrInvalidASIN) {
		t.Fatalf("expected ErrInvalidASIN on bad override, got %v", err)
	}

	// 2. ASIN-first resolution picks the best-matching series from multi-series product.
	resASIN, err := client.ResolveSeriesID(ctx, "Cradle", "Will Wight", []string{"B00BOOK001"}, "", audible.LookupOptions{})
	if err != nil {
		t.Fatalf("ResolveSeriesID ASIN-first: %v", err)
	}
	if resASIN.SeriesID != "B07GVRN95T" || resASIN.Source != "asin" {
		t.Fatalf("expected Cradle B07GVRN95T via asin, got %+v", resASIN)
	}
	if relHits.Load() != 1 || searchHits.Load() != 0 {
		t.Errorf("expected 1 rel hit and 0 search hits, got rel=%d search=%d", relHits.Load(), searchHits.Load())
	}

	// 3. Fallback search when owned ASIN has no series metadata.
	resSearch, err := client.ResolveSeriesID(ctx, "The Expanse", "James S. A. Corey", []string{"B00NOSE001"}, "", audible.LookupOptions{})
	if err != nil {
		t.Fatalf("ResolveSeriesID fallback search: %v", err)
	}
	if resSearch.SeriesID != "B008Y45GCQ" || resSearch.Source != "search" {
		t.Fatalf("expected The Expanse B008Y45GCQ via search, got %+v", resSearch)
	}
	if searchHits.Load() != 1 {
		t.Errorf("expected 1 search hit, got %d", searchHits.Load())
	}
}

func TestSeries_FetchCatalog_PaginationCacheFlagsAndRateLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "series_catalog.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Build a 25-entry long series (forcing 2 paginated hydration batches: 20 + 5)
	// including a prequel (#0), a novella (#2.5), an omnibus range ("1-3"), and a Publisher's Pack title.
	type relItem struct {
		ASIN     string `json:"asin"`
		RelType  string `json:"relationship_type"`
		RelTo    string `json:"relationship_to_product"`
		Sequence string `json:"sequence"`
	}
	rels := make([]relItem, 0, 25)
	catalogByASIN := make(map[string]map[string]any, 25)

	addChild := func(idx int, asin, title, subtitle, seq, relDate string, mins int) {
		rels = append(rels, relItem{
			ASIN:     asin,
			RelType:  "series",
			RelTo:    "child",
			Sequence: seq,
		})
		catalogByASIN[asin] = map[string]any{
			"asin":               asin,
			"title":              title,
			"subtitle":           subtitle,
			"narrators":          []map[string]string{{"name": "Travis Baldree"}},
			"series":             []map[string]string{{"asin": "B07LONG000", "title": "Long Epic", "sequence": seq}},
			"release_date":       relDate,
			"runtime_length_min": mins,
		}
	}

	addChild(0, "B07ITEM000", "Genesis", "A Prequel Story", "0", "2020-01-01", 120)
	addChild(1, "B07ITEM001", "Book One", "", "1", "2020-06-01", 600)
	addChild(2, "B07ITEM002", "Book Two", "", "2", "2021-01-01", 620)
	addChild(3, "B07ITEM025", "Side Quest", "A Novella", "2.5", "2021-06-01", 180)
	addChild(4, "B07OMNI123", "Long Epic: Books 1-3", "Box Set", "1-3", "2022-01-01", 1800)
	addChild(5, "B07PACK456", "Long Epic Publisher's Pack", "Books 4-5", "", "2023-01-01", 1200)
	for i := 3; i <= 21; i++ {
		asin := fmt.Sprintf("B07BOOK%03d", i)
		addChild(i+5, asin, fmt.Sprintf("Book %d", i), "", fmt.Sprintf("%d", i), fmt.Sprintf("202%d-03-15", (i%5)+1), 550+i)
	}

	var containerHits atomic.Int32
	var batchHits atomic.Int32
	var batchSizes []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1.0/catalog/products/B07LONG000":
			containerHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"product": map[string]any{
					"asin":          "B07LONG000",
					"title":         "Long Epic",
					"relationships": rels,
				},
			})
		case "/1.0/catalog/products":
			batchHits.Add(1)
			asinsParam := r.URL.Query().Get("asins")
			parts := strings.Split(asinsParam, ",")
			batchSizes = append(batchSizes, len(parts))
			prods := make([]map[string]any, 0, len(parts))
			for _, a := range parts {
				if p, ok := catalogByASIN[a]; ok {
					prods = append(prods, p)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"products": prods})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Exercise polite rate limiting (25ms between HTTP requests -> 3 HTTP calls >= 50ms).
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	client := audible.NewClient(audible.ClientOptions{
		Store:              st,
		DefaultRegion:      audible.RegionUS,
		SeriesCacheTTL:     6 * time.Hour,
		MinRequestInterval: 25 * time.Millisecond,
		NowFn:              func() time.Time { return now },
		BaseURLOverrides:   map[string]string{audible.RegionUS: srv.URL},
	})

	start := time.Now()
	items, region, fromCache, err := client.FetchSeriesCatalog(ctx, "B07LONG000", "Long Epic", audible.LookupOptions{})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("FetchSeriesCatalog 1: %v", err)
	}
	if fromCache || region != audible.RegionUS {
		t.Fatalf("expected live US fetch, got fromCache=%v region=%q", fromCache, region)
	}
	if len(items) != 25 {
		t.Fatalf("len(items) = %d, want 25", len(items))
	}
	if containerHits.Load() != 1 || batchHits.Load() != 2 {
		t.Fatalf("expected 1 container hit + 2 paginated batch hits, got container=%d batch=%d", containerHits.Load(), batchHits.Load())
	}
	if len(batchSizes) != 2 || batchSizes[0] != 20 || batchSizes[1] != 5 {
		t.Fatalf("unexpected pagination batch sizes: %v (want [20 5])", batchSizes)
	}
	// 3 HTTP requests spaced by 25ms => at least ~45ms elapsed (allowing tiny timer jitter).
	if elapsed < 40*time.Millisecond {
		t.Errorf("polite rate limiter did not pace requests: elapsed=%v, want >=40ms", elapsed)
	}

	// Verify sequence flags on special entries.
	byASIN := make(map[string]audible.SeriesCatalogItem, len(items))
	for _, it := range items {
		byASIN[it.ASIN] = it
	}
	if !byASIN["B07ITEM000"].IsPrequel {
		t.Errorf("expected #0 Genesis flagged as IsPrequel: %+v", byASIN["B07ITEM000"])
	}
	if !byASIN["B07ITEM025"].IsNovella {
		t.Errorf("expected #2.5 Side Quest flagged as IsNovella: %+v", byASIN["B07ITEM025"])
	}
	if !byASIN["B07OMNI123"].IsOmnibus {
		t.Errorf("expected 1-3 Box Set flagged as IsOmnibus: %+v", byASIN["B07OMNI123"])
	}
	if !byASIN["B07PACK456"].IsOmnibus {
		t.Errorf("expected Publisher's Pack flagged as IsOmnibus: %+v", byASIN["B07PACK456"])
	}

	// 2nd call within SeriesCacheTTL MUST hit SQLite cache with zero HTTP calls.
	items2, _, fromCache2, err := client.FetchSeriesCatalog(ctx, "B07LONG000", "Long Epic", audible.LookupOptions{})
	if err != nil {
		t.Fatalf("FetchSeriesCatalog cached: %v", err)
	}
	if !fromCache2 || len(items2) != 25 {
		t.Fatalf("expected cache hit with 25 items, got fromCache=%v len=%d", fromCache2, len(items2))
	}
	if containerHits.Load() != 1 || batchHits.Load() != 2 {
		t.Errorf("cache hit should not issue HTTP requests: container=%d batch=%d", containerHits.Load(), batchHits.Load())
	}

	// Advancing clock past SeriesCacheTTL refreshes live.
	now = now.Add(7 * time.Hour)
	_, _, fromCache3, err := client.FetchSeriesCatalog(ctx, "B07LONG000", "Long Epic", audible.LookupOptions{})
	if err != nil {
		t.Fatalf("FetchSeriesCatalog after TTL expiry: %v", err)
	}
	if fromCache3 {
		t.Error("expected cache miss after SeriesCacheTTL expiry")
	}
	if containerHits.Load() != 2 || batchHits.Load() != 4 {
		t.Errorf("expected fresh HTTP fetches after TTL expiry, got container=%d batch=%d", containerHits.Load(), batchHits.Load())
	}
}
