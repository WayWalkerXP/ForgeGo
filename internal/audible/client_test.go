package audible_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestClient_LookupASINSearchCacheAndRetry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "audible.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var asinHits atomic.Int32
	var searchHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1.0/catalog/products/B002V0QUOA":
			// Simulate one 429 rate limit followed by 200 OK.
			if asinHits.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{
				"product": {
					"asin": "B002V0QUOA",
					"title": "Pawn of Prophecy",
					"subtitle": "The Belgariad, Book 1",
					"authors": [{"name": "David Eddings"}],
					"narrators": [{"name": "Cameron Beierle"}],
					"series": [{"title": "The Belgariad", "sequence": "1"}],
					"publisher_name": "Random House Audio",
					"release_date": "2009-10-15",
					"language": "english",
					"runtime_length_min": 540,
					"publisher_summary": "<p>Young <b>Garion</b> begins his quest.</p>",
					"category_ladders": [{"ladder": [{"name": "Fantasy"}, {"name": "Epic"}]}],
					"product_images": {"500": "https://img/500.jpg", "1000": "https://img/1000.jpg"}
				}
			}`))
		case "/1.0/catalog/products":
			searchHits.Add(1)
			_, _ = w.Write([]byte(`{
				"products": [{
					"asin": "B0HK1B4BBF",
					"title": "The Rise of the Mech Smith",
					"authors": [{"name": "Matthew Kent"}]
				}]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := audible.NewClient(audible.ClientOptions{
		Store:          st,
		DefaultRegion:  audible.RegionUS,
		CacheTTL:       24 * time.Hour,
		RequestTimeout: 5 * time.Second,
		BaseURLOverrides: map[string]string{
			audible.RegionUS: srv.URL,
			audible.RegionUK: srv.URL,
		},
	})

	// First ASIN lookup retries past 429, parses HTML/fields, and caches in SQLite.
	prod, fromCache, err := client.LookupASIN(ctx, "B002V0QUOA", audible.LookupOptions{Locale: "uk"})
	if err != nil {
		t.Fatalf("LookupASIN 1: %v", err)
	}
	if fromCache {
		t.Error("expected first lookup not to come from cache")
	}
	if prod.Region != "uk" || prod.Author != "David Eddings" || prod.Series != "The Belgariad" || prod.SeriesIndex != "1" {
		t.Fatalf("unexpected product: %+v", prod)
	}
	if prod.Description != "Young Garion begins his quest." {
		t.Errorf("Description HTML not stripped cleanly: %q", prod.Description)
	}
	if prod.CoverURL != "https://img/1000.jpg" {
		t.Errorf("CoverURL = %q, want highest-res 1000.jpg", prod.CoverURL)
	}
	if asinHits.Load() != 2 {
		t.Errorf("asinHits = %d, want 2 (1 retry + 1 success)", asinHits.Load())
	}

	// Second lookup MUST hit SQLite cache without making an HTTP call.
	prodCached, fromCache2, err := client.LookupASIN(ctx, "B002V0QUOA", audible.LookupOptions{Locale: "uk"})
	if err != nil {
		t.Fatalf("LookupASIN 2: %v", err)
	}
	if !fromCache2 || prodCached.Title != "Pawn of Prophecy" {
		t.Fatalf("expected cached product, got fromCache=%v prod=%+v", fromCache2, prodCached)
	}
	if asinHits.Load() != 2 {
		t.Errorf("expected zero new HTTP hits on cache hit, got %d", asinHits.Load())
	}

	// Unsupported locale fails cleanly unless AllowUSFallback is true.
	if _, _, err := client.LookupASIN(ctx, "B002V0QUOA", audible.LookupOptions{Locale: "germany"}); !errors.Is(err, audible.ErrUnsupportedLocale) {
		t.Fatalf("germany locale err = %v, want ErrUnsupportedLocale", err)
	}
	if _, _, err := client.LookupASIN(ctx, "BAD", audible.LookupOptions{}); !errors.Is(err, audible.ErrInvalidASIN) {
		t.Fatalf("invalid ASIN err = %v, want ErrInvalidASIN", err)
	}

	// Search cleans query noise and caches.
	if got := audible.CleanSearchQuery("The Rise of the Mech Smith (Unabridged) Book 1"); got != "The Rise of the Mech Smith" {
		t.Errorf("CleanSearchQuery = %q, want cleaned title", got)
	}
	results, _, err := client.Search(ctx, "The Rise of the Mech Smith (Unabridged)", audible.LookupOptions{})
	if err != nil {
		t.Fatalf("Search 1: %v", err)
	}
	if len(results) != 1 || results[0].ASIN != "B0HK1B4BBF" {
		t.Fatalf("Search results = %+v", results)
	}
	_, cachedSearch, err := client.Search(ctx, "The Rise of the Mech Smith (Unabridged)", audible.LookupOptions{})
	if err != nil || !cachedSearch || searchHits.Load() != 1 {
		t.Fatalf("expected cached search on second call (cached=%v hits=%d err=%v)", cachedSearch, searchHits.Load(), err)
	}
}
