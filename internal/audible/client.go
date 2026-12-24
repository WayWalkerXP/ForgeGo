package audible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/store"
)

const (
	defaultCacheTTL       = 30 * 24 * time.Hour
	defaultRequestTimeout = 15 * time.Second
	defaultMaxRetries     = 3

	asinResponseGroups   = "category_ladders,contributors,media,product_desc,product_attrs,product_extended_attrs,rating,series,product_details"
	searchResponseGroups = "contributors,media,product_desc,product_attrs,product_extended_attrs,series"
)

var (
	asinRe         = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	htmlTagRe      = regexp.MustCompile(`<[^>]+>`)
	whitespaceRe   = regexp.MustCompile(`\s+`)
	trailingPartRe = regexp.MustCompile(`(?i)[\s\-_,(\[]*\b(?:cd|disc|disk|part|pt|vol|volume|book|tape)\b[\s.\-_#]*\d+\s*[)\]]*\s*$`)
	narratedByRe   = regexp.MustCompile(`(?i)\s*[\(\[]\s*narrated by[^)\]]*[\)\]]\s*$`)
	unabridgedRe   = regexp.MustCompile(`(?i)\s*[\(\[]\s*(?:un)?abridged\s*[\)\]]\s*$`)
)

// Product holds normalized audiobook metadata returned by Audible's catalogue API.
type Product struct {
	ASIN        string   `json:"asin"`
	Region      string   `json:"region"`
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle,omitempty"`
	Author      string   `json:"author,omitempty"`
	Narrator    string   `json:"narrator,omitempty"`
	Series      string   `json:"series,omitempty"`
	SeriesIndex string   `json:"series_index,omitempty"`
	Publisher   string   `json:"publisher,omitempty"`
	Year        *int     `json:"year,omitempty"`
	Language    string   `json:"language,omitempty"`
	Description string   `json:"description,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	CoverURL    string   `json:"cover_url,omitempty"`
	DurationSec float64  `json:"duration_sec,omitempty"`
}

// LookupOptions customizes region selection and caching for an Audible lookup.
type LookupOptions struct {
	// Locale optionally specifies a book's AUDIBLE_LOCALE (e.g. "uk", "au", "ca", "germany").
	Locale string
	// AllowUSFallback permits falling back to US when Locale is outside (us, uk, au, ca).
	AllowUSFallback bool
	// BypassCache skips reading cached results when true (still writes fresh results to cache).
	BypassCache bool
	// Limit caps Search result count (default 5, max 25).
	Limit int
}

// ClientOptions configures an Audible API Client.
type ClientOptions struct {
	Store            *store.Store
	DefaultRegion    string
	CacheTTL         time.Duration
	RequestTimeout   time.Duration
	MaxRetries       int
	HTTPClient       *http.Client
	BaseURLOverrides map[string]string
}

// Client queries Audible's public catalogue API with SQLite caching and rate-limit backoff.
type Client struct {
	store         *store.Store
	defaultRegion string
	cacheTTL      time.Duration
	maxRetries    int
	httpClient    *http.Client
	baseURLs      map[string]string
	nowFn         func() time.Time
}

// NewClient constructs a configured Audible Client.
func NewClient(opts ClientOptions) *Client {
	defRegion, ok := NormalizeRegion(opts.DefaultRegion)
	if !ok {
		defRegion = RegionUS
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	timeout := opts.RequestTimeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = defaultMaxRetries
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}

	baseURLs := make(map[string]string, len(SupportedRegions))
	for k, v := range SupportedRegions {
		baseURLs[k] = v
	}
	for k, v := range opts.BaseURLOverrides {
		if norm, valid := NormalizeRegion(k); valid && strings.TrimSpace(v) != "" {
			baseURLs[norm] = strings.TrimRight(strings.TrimSpace(v), "/")
		}
	}

	return &Client{
		store:         opts.Store,
		defaultRegion: defRegion,
		cacheTTL:      ttl,
		maxRetries:    maxRetries,
		httpClient:    httpClient,
		baseURLs:      baseURLs,
		nowFn:         func() time.Time { return time.Now().UTC() },
	}
}

// LookupASIN fetches detailed product metadata for an ASIN from SQLite cache or Audible.
func (c *Client) LookupASIN(ctx context.Context, asin string, opts LookupOptions) (Product, bool, error) {
	asin = strings.ToUpper(strings.TrimSpace(asin))
	if !asinRe.MatchString(asin) {
		return Product{}, false, fmt.Errorf("%w: %q", ErrInvalidASIN, asin)
	}

	res, err := ResolveRegion(opts.Locale, c.defaultRegion, opts.AllowUSFallback)
	if err != nil {
		return Product{}, false, err
	}

	cacheKey := fmt.Sprintf("asin:%s:%s", res.Region, asin)
	if !opts.BypassCache && c.store != nil {
		if entry, err := c.store.GetAudibleCache(ctx, cacheKey, c.nowFn()); err == nil {
			var cached Product
			if unmarshalErr := json.Unmarshal([]byte(entry.PayloadJSON), &cached); unmarshalErr == nil {
				return cached, true, nil
			}
		}
	}

	endpoint := fmt.Sprintf(
		"%s/1.0/catalog/products/%s?response_groups=%s",
		c.baseURLs[res.Region],
		url.PathEscape(asin),
		url.QueryEscape(asinResponseGroups),
	)

	body, status, err := c.getWithRetry(ctx, endpoint)
	if err != nil {
		return Product{}, false, err
	}
	if status == http.StatusNotFound {
		return Product{}, false, fmt.Errorf("%w: ASIN %s (%s)", ErrNotFound, asin, res.Region)
	}

	var envelope struct {
		Product *rawAudibleProduct `json:"product"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return Product{}, false, fmt.Errorf("decoding audible ASIN response: %w", err)
	}
	if envelope.Product == nil || strings.TrimSpace(envelope.Product.ASIN) == "" {
		return Product{}, false, fmt.Errorf("%w: ASIN %s (%s)", ErrNotFound, asin, res.Region)
	}

	product := normalizeProduct(*envelope.Product, res.Region)
	if c.store != nil {
		if payload, err := json.Marshal(product); err == nil {
			now := c.nowFn()
			_ = c.store.PutAudibleCache(ctx, store.AudibleCacheEntry{
				CacheKey:    cacheKey,
				Kind:        "asin",
				Region:      res.Region,
				PayloadJSON: string(payload),
				FetchedAt:   now,
				ExpiresAt:   now.Add(c.cacheTTL),
			})
		}
	}

	return product, false, nil
}

// Search performs a keyword search on Audible's catalogue API with SQLite caching.
func (c *Client) Search(ctx context.Context, query string, opts LookupOptions) ([]Product, bool, error) {
	cleaned := CleanSearchQuery(query)
	if cleaned == "" {
		return nil, false, nil
	}

	res, err := ResolveRegion(opts.Locale, c.defaultRegion, opts.AllowUSFallback)
	if err != nil {
		return nil, false, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 25 {
		limit = 25
	}

	cacheKey := fmt.Sprintf("search:%s:%d:%s", res.Region, limit, strings.ToLower(cleaned))
	if !opts.BypassCache && c.store != nil {
		if entry, err := c.store.GetAudibleCache(ctx, cacheKey, c.nowFn()); err == nil {
			var cached []Product
			if unmarshalErr := json.Unmarshal([]byte(entry.PayloadJSON), &cached); unmarshalErr == nil {
				return cached, true, nil
			}
		}
	}

	params := url.Values{}
	params.Set("keywords", cleaned)
	params.Set("num_results", strconv.Itoa(limit))
	params.Set("response_groups", searchResponseGroups)
	endpoint := fmt.Sprintf("%s/1.0/catalog/products?%s", c.baseURLs[res.Region], params.Encode())

	body, _, err := c.getWithRetry(ctx, endpoint)
	if err != nil {
		return nil, false, err
	}

	var envelope struct {
		Products []rawAudibleProduct `json:"products"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, false, fmt.Errorf("decoding audible search response: %w", err)
	}

	products := make([]Product, 0, len(envelope.Products))
	for _, raw := range envelope.Products {
		if strings.TrimSpace(raw.ASIN) == "" {
			continue
		}
		products = append(products, normalizeProduct(raw, res.Region))
	}

	if c.store != nil {
		if payload, err := json.Marshal(products); err == nil {
			now := c.nowFn()
			_ = c.store.PutAudibleCache(ctx, store.AudibleCacheEntry{
				CacheKey:    cacheKey,
				Kind:        "search",
				Region:      res.Region,
				PayloadJSON: string(payload),
				FetchedAt:   now,
				ExpiresAt:   now.Add(c.cacheTTL),
			})
		}
	}

	return products, false, nil
}

// CleanSearchQuery strips trailing part/edition noise that harms Audible keyword searches.
func CleanSearchQuery(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		next := unabridgedRe.ReplaceAllString(s, "")
		next = narratedByRe.ReplaceAllString(next, "")
		next = trailingPartRe.ReplaceAllString(next, "")
		next = strings.TrimSpace(whitespaceRe.ReplaceAllString(next, " "))
		if next == s {
			return s
		}
		s = next
	}
}

func (c *Client) getWithRetry(ctx context.Context, endpoint string) ([]byte, int, error) {
	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, 0, fmt.Errorf("building audible request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "forge-audiobook-manager/1.0")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			lastErr = fmt.Errorf("audible HTTP request failed: %w", err)
		} else {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			_ = resp.Body.Close()
			if readErr != nil {
				lastErr = fmt.Errorf("reading audible response: %w", readErr)
			} else if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
				return body, resp.StatusCode, nil
			} else if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
				lastErr = fmt.Errorf("audible API returned HTTP %d", resp.StatusCode)
				if attempt < c.maxRetries {
					delay := retryDelay(resp.Header.Get("Retry-After"), attempt)
					if sleepErr := sleepContext(ctx, delay); sleepErr != nil {
						return nil, resp.StatusCode, sleepErr
					}
					continue
				}
			} else {
				return nil, resp.StatusCode, fmt.Errorf("audible API returned HTTP %d", resp.StatusCode)
			}
		}

		if attempt < c.maxRetries {
			delay := time.Duration(1<<attempt) * 200 * time.Millisecond
			if sleepErr := sleepContext(ctx, delay); sleepErr != nil {
				return nil, 0, sleepErr
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("audible request failed")
	}
	return nil, 0, lastErr
}

func retryDelay(retryAfter string, attempt int) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		return min(time.Duration(secs)*time.Second, 30*time.Second)
	}
	return min(time.Duration(1<<attempt)*300*time.Millisecond, 5*time.Second)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type rawAudibleProduct struct {
	ASIN             string `json:"asin"`
	Title            string `json:"title"`
	Subtitle         string `json:"subtitle"`
	PublisherName    string `json:"publisher_name"`
	PublisherSummary string `json:"publisher_summary"`
	ReleaseDate      string `json:"release_date"`
	IssueDate        string `json:"issue_date"`
	Language         string `json:"language"`
	RuntimeLengthMin int    `json:"runtime_length_min"`
	Authors          []struct {
		Name string `json:"name"`
	} `json:"authors"`
	Narrators []struct {
		Name string `json:"name"`
	} `json:"narrators"`
	Series []struct {
		Title    string `json:"title"`
		Sequence string `json:"sequence"`
	} `json:"series"`
	CategoryLadders []struct {
		Ladder []struct {
			Name string `json:"name"`
		} `json:"ladder"`
	} `json:"category_ladders"`
	ProductImages map[string]string `json:"product_images"`
}

func normalizeProduct(raw rawAudibleProduct, region string) Product {
	var authors []string
	for _, a := range raw.Authors {
		if n := strings.TrimSpace(a.Name); n != "" {
			authors = append(authors, n)
		}
	}
	var narrators []string
	for _, n := range raw.Narrators {
		if name := strings.TrimSpace(n.Name); name != "" {
			narrators = append(narrators, name)
		}
	}

	var series, seq string
	if len(raw.Series) > 0 {
		series = strings.TrimSpace(raw.Series[0].Title)
		seq = strings.TrimSpace(raw.Series[0].Sequence)
	}

	seenGenre := make(map[string]struct{})
	var genres []string
	for _, cat := range raw.CategoryLadders {
		for _, node := range cat.Ladder {
			name := strings.TrimSpace(node.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seenGenre[key]; !ok {
				seenGenre[key] = struct{}{}
				genres = append(genres, name)
			}
		}
	}

	coverURL := bestCoverURL(raw.ProductImages)
	year := parseReleaseYear(raw.ReleaseDate, raw.IssueDate)

	return Product{
		ASIN:        strings.ToUpper(strings.TrimSpace(raw.ASIN)),
		Region:      region,
		Title:       strings.TrimSpace(raw.Title),
		Subtitle:    strings.TrimSpace(raw.Subtitle),
		Author:      strings.Join(authors, ", "),
		Narrator:    strings.Join(narrators, ", "),
		Series:      series,
		SeriesIndex: seq,
		Publisher:   strings.TrimSpace(raw.PublisherName),
		Year:        year,
		Language:    strings.TrimSpace(raw.Language),
		Description: stripHTML(raw.PublisherSummary),
		Genres:      genres,
		CoverURL:    coverURL,
		DurationSec: float64(raw.RuntimeLengthMin * 60),
	}
}

func bestCoverURL(images map[string]string) string {
	bestSize := -1
	var bestURL string
	for k, u := range images {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		size, _ := strconv.Atoi(k)
		if size > bestSize {
			bestSize = size
			bestURL = u
		}
	}
	return bestURL
}

func parseReleaseYear(dates ...string) *int {
	for _, raw := range dates {
		raw = strings.TrimSpace(raw)
		if len(raw) >= 4 {
			if y, err := strconv.Atoi(raw[:4]); err == nil && y >= 1800 && y <= 2100 {
				return &y
			}
		}
	}
	return nil
}

func stripHTML(raw string) string {
	noTags := htmlTagRe.ReplaceAllString(raw, " ")
	unescaped := html.UnescapeString(noTags)
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(unescaped, " "))
}
