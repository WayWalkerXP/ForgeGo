package audible

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/seriesseq"
	"github.com/waywalkerxp/forgego/internal/store"
)

const (
	seriesRelResponseGroups     = "contributors,product_attrs,series,relationships"
	seriesHydrateResponseGroups = "contributors,media,product_attrs,product_details,product_extended_attrs,series,relationships"
	seriesHydrateBatchSize      = 20
	maxSeriesSearchPages        = 6
)

var audibleURLASINRe = regexp.MustCompile(`/([A-Z0-9]{10})(?:[/?#]|$)`)

// SeriesResolution describes how a local series was mapped to a canonical Audible series ASIN.
type SeriesResolution struct {
	SeriesID    string `json:"series_id"`
	SeriesTitle string `json:"series_title"`
	Region      string `json:"region"`
	Source      string `json:"source"` // "override" | "asin" | "search"
}

// SeriesCatalogItem holds one parsed Audible catalog entry for a series.
type SeriesCatalogItem struct {
	ASIN           string   `json:"asin"`
	Title          string   `json:"title"`
	Subtitle       string   `json:"subtitle,omitempty"`
	SequenceRaw    string   `json:"sequence_raw,omitempty"`
	SequenceNum    *float64 `json:"sequence_num,omitempty"`
	IsNovella      bool     `json:"is_novella"`
	IsPrequel      bool     `json:"is_prequel"`
	IsOmnibus      bool     `json:"is_omnibus"`
	ReleaseDate    string   `json:"release_date,omitempty"`
	Narrator       string   `json:"narrator,omitempty"`
	RuntimeMinutes int      `json:"runtime_minutes"`
}

// WebBaseURL returns the public storefront base URL for region (for outbound links).
func WebBaseURL(region string) string {
	norm, ok := NormalizeRegion(region)
	if !ok {
		norm = RegionUS
	}
	switch norm {
	case RegionUK:
		return "https://www.audible.co.uk"
	case RegionAU:
		return "https://www.audible.com.au"
	case RegionCA:
		return "https://www.audible.ca"
	default:
		return "https://www.audible.com"
	}
}

// ProductWebURL builds an outbound Audible product/series storefront URL.
func ProductWebURL(region, asin string) string {
	a := strings.ToUpper(strings.TrimSpace(asin))
	if a == "" {
		return ""
	}
	return WebBaseURL(region) + "/pd/" + url.PathEscape(a)
}

// ResolveSeriesID resolves a series's canonical Audible series ASIN via:
//  1. Explicit manual override (if overrideID != "")
//  2. ASIN-first resolution from owned books' Audible series/relationships metadata
//  3. Fallback search by seriesName + authorHint using high-confidence similarity scoring.
func (c *Client) ResolveSeriesID(
	ctx context.Context,
	seriesName, authorHint string,
	ownedASINs []string,
	overrideID string,
	opts LookupOptions,
) (SeriesResolution, error) {
	res, err := ResolveRegion(opts.Locale, c.defaultRegion, opts.AllowUSFallback)
	if err != nil {
		return SeriesResolution{}, err
	}

	if ov := strings.ToUpper(strings.TrimSpace(overrideID)); ov != "" {
		if !asinRe.MatchString(ov) {
			return SeriesResolution{}, fmt.Errorf("%w: series override %q", ErrInvalidASIN, overrideID)
		}
		return SeriesResolution{
			SeriesID:    ov,
			SeriesTitle: strings.TrimSpace(seriesName),
			Region:      res.Region,
			Source:      "override",
		}, nil
	}

	// 1. ASIN-first resolution: inspect up to 5 distinct valid owned ASINs.
	tried := 0
	for _, rawASIN := range ownedASINs {
		if tried >= 5 {
			break
		}
		a := strings.ToUpper(strings.TrimSpace(rawASIN))
		if !asinRe.MatchString(a) {
			continue
		}
		tried++
		refs, fetchErr := c.fetchProductSeriesRefs(ctx, a, res.Region, opts.BypassCache)
		if fetchErr != nil || len(refs) == 0 {
			continue
		}
		if best, ok := pickBestSeriesRef(refs, seriesName); ok {
			return SeriesResolution{
				SeriesID:    best.ASIN,
				SeriesTitle: best.Title,
				Region:      res.Region,
				Source:      "asin",
			}, nil
		}
	}

	// 2. Fallback search by seriesName + authorHint (then seriesName alone if needed).
	queries := make([]string, 0, 2)
	if strings.TrimSpace(seriesName) != "" && strings.TrimSpace(authorHint) != "" {
		queries = append(queries, strings.TrimSpace(seriesName+" "+authorHint))
	}
	if strings.TrimSpace(seriesName) != "" {
		queries = append(queries, strings.TrimSpace(seriesName))
	}

	var (
		bestRef   SeriesRef
		bestScore float64
	)
	for _, q := range queries {
		prods, searchErr := c.searchWithSeriesRefs(ctx, q, res.Region, 15, opts.BypassCache)
		if searchErr != nil {
			continue
		}
		for _, prod := range prods {
			authorSim := 0.5
			if strings.TrimSpace(authorHint) != "" && strings.TrimSpace(prod.Author) != "" {
				authorSim = textSimilarity(authorHint, prod.Author)
			}
			for _, ref := range prod.SeriesRefs {
				if !asinRe.MatchString(ref.ASIN) {
					continue
				}
				seriesSim := textSimilarity(seriesName, ref.Title)
				if seriesSim < 0.70 {
					continue
				}
				score := seriesSim
				if strings.TrimSpace(authorHint) != "" {
					score = 0.75*seriesSim + 0.25*authorSim
				}
				if score > bestScore {
					bestScore = score
					bestRef = ref
				}
			}
		}
		if bestScore >= 0.72 && bestRef.ASIN != "" {
			break
		}
	}

	if bestScore >= 0.68 && bestRef.ASIN != "" {
		return SeriesResolution{
			SeriesID:    bestRef.ASIN,
			SeriesTitle: bestRef.Title,
			Region:      res.Region,
			Source:      "search",
		}, nil
	}

	return SeriesResolution{}, fmt.Errorf(
		"%w: could not resolve Audible series ID for %q (set Audible Series ID manually to link)",
		ErrNotFound,
		seriesName,
	)
}

// FetchSeriesCatalog fetches all catalog entries belonging to a canonical Audible series ASIN,
// handling pagination for long series (20+ books), SQLite caching, and sequence parsing.
func (c *Client) FetchSeriesCatalog(
	ctx context.Context,
	seriesID, seriesName string,
	opts LookupOptions,
) ([]SeriesCatalogItem, string, bool, error) {
	sid := strings.ToUpper(strings.TrimSpace(seriesID))
	if !asinRe.MatchString(sid) {
		return nil, "", false, fmt.Errorf("%w: %q", ErrInvalidASIN, seriesID)
	}
	res, err := ResolveRegion(opts.Locale, c.defaultRegion, opts.AllowUSFallback)
	if err != nil {
		return nil, "", false, err
	}

	cacheKey := fmt.Sprintf("series_cat:%s:%s", res.Region, sid)
	if !opts.BypassCache && c.store != nil {
		if entry, cErr := c.store.GetAudibleCache(ctx, cacheKey, c.nowFn()); cErr == nil {
			var cached []SeriesCatalogItem
			if unmErr := json.Unmarshal([]byte(entry.PayloadJSON), &cached); unmErr == nil {
				return cached, res.Region, true, nil
			}
		}
	}

	// Step 1: Fetch the series container product and its child relationships.
	containerEndpoint := fmt.Sprintf(
		"%s/1.0/catalog/products/%s?response_groups=%s",
		c.baseURLs[res.Region],
		url.PathEscape(sid),
		url.QueryEscape(seriesRelResponseGroups),
	)
	body, status, err := c.getWithRetry(ctx, containerEndpoint)
	if err != nil {
		return nil, res.Region, false, err
	}
	if status == http.StatusNotFound {
		return nil, res.Region, false, fmt.Errorf("%w: Audible series %s (%s)", ErrNotFound, sid, res.Region)
	}

	var containerEnv struct {
		Product *rawAudibleProduct `json:"product"`
	}
	if err := json.Unmarshal(body, &containerEnv); err != nil {
		return nil, res.Region, false, fmt.Errorf("decoding audible series container: %w", err)
	}

	type childRef struct {
		asin     string
		sequence string
		title    string
	}
	var (
		children  []childRef
		seenChild = make(map[string]struct{})
	)
	effectiveSeriesName := strings.TrimSpace(seriesName)
	if containerEnv.Product != nil {
		if effectiveSeriesName == "" {
			effectiveSeriesName = strings.TrimSpace(containerEnv.Product.Title)
		}
		for _, rel := range containerEnv.Product.Relationships {
			rt := strings.ToLower(strings.TrimSpace(rel.RelationshipType))
			rtp := strings.ToLower(strings.TrimSpace(rel.RelationshipToProduct))
			if rt != "" && rt != "series" && rt != "component" {
				continue
			}
			if rtp != "" && rtp != "child" {
				continue
			}
			childASIN := extractASINFromStringOrURL(rel.ASIN, rel.URL)
			if !asinRe.MatchString(childASIN) || childASIN == sid {
				continue
			}
			if _, dup := seenChild[childASIN]; dup {
				continue
			}
			seenChild[childASIN] = struct{}{}
			children = append(children, childRef{
				asin:     childASIN,
				sequence: strings.TrimSpace(rel.Sequence),
				title:    strings.TrimSpace(rel.Title),
			})
		}
	}

	items := make([]SeriesCatalogItem, 0, len(children))

	if len(children) > 0 {
		// Step 2: Paginated batch hydration (seriesHydrateBatchSize ASINs per page)
		// to retrieve full titles, narrators, runtimes, and release dates for long series.
		hydrated := make(map[string]rawAudibleProduct, len(children))
		for start := 0; start < len(children); start += seriesHydrateBatchSize {
			end := min(len(children), start+seriesHydrateBatchSize)
			batchASINs := make([]string, 0, end-start)
			for _, ch := range children[start:end] {
				batchASINs = append(batchASINs, ch.asin)
			}
			prods, batchErr := c.fetchProductsByASINBatch(ctx, res.Region, batchASINs)
			if batchErr != nil {
				return nil, res.Region, false, batchErr
			}
			for _, p := range prods {
				if a := strings.ToUpper(strings.TrimSpace(p.ASIN)); a != "" {
					hydrated[a] = p
				}
			}
		}

		for _, ch := range children {
			if raw, ok := hydrated[ch.asin]; ok {
				items = append(items, buildSeriesCatalogItem(raw, sid, effectiveSeriesName, ch.sequence))
			} else if ch.title != "" {
				items = append(items, buildSeriesCatalogItemFromStub(ch.asin, ch.title, ch.sequence, effectiveSeriesName))
			}
		}
	} else if effectiveSeriesName != "" {
		// Fallback paginated keyword search when series container returned no child relationships.
		rawMatches, pageErr := c.searchSeriesPaginatedFallback(ctx, res.Region, sid, effectiveSeriesName)
		if pageErr != nil {
			return nil, res.Region, false, pageErr
		}
		for _, raw := range rawMatches {
			items = append(items, buildSeriesCatalogItem(raw, sid, effectiveSeriesName, ""))
		}
	}

	if c.store != nil {
		if payload, mErr := json.Marshal(items); mErr == nil {
			now := c.nowFn()
			_ = c.store.PutAudibleCache(ctx, store.AudibleCacheEntry{
				CacheKey:    cacheKey,
				Kind:        "asin",
				Region:      res.Region,
				PayloadJSON: string(payload),
				FetchedAt:   now,
				ExpiresAt:   now.Add(c.seriesCacheTTL),
			})
		}
	}

	return items, res.Region, false, nil
}

func (c *Client) fetchProductSeriesRefs(ctx context.Context, asin, region string, bypassCache bool) ([]SeriesRef, error) {
	cacheKey := fmt.Sprintf("series_rel:%s:%s", region, asin)
	if !bypassCache && c.store != nil {
		if entry, err := c.store.GetAudibleCache(ctx, cacheKey, c.nowFn()); err == nil {
			var cached []SeriesRef
			if json.Unmarshal([]byte(entry.PayloadJSON), &cached) == nil {
				return cached, nil
			}
		}
	}

	endpoint := fmt.Sprintf(
		"%s/1.0/catalog/products/%s?response_groups=%s",
		c.baseURLs[region],
		url.PathEscape(asin),
		url.QueryEscape(seriesRelResponseGroups),
	)
	body, status, err := c.getWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, ErrNotFound
	}
	var env struct {
		Product *rawAudibleProduct `json:"product"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, err
	}
	if env.Product == nil {
		return nil, nil
	}
	refs := extractParentSeriesRefs(*env.Product)
	if c.store != nil {
		if payload, mErr := json.Marshal(refs); mErr == nil {
			now := c.nowFn()
			_ = c.store.PutAudibleCache(ctx, store.AudibleCacheEntry{
				CacheKey:    cacheKey,
				Kind:        "asin",
				Region:      region,
				PayloadJSON: string(payload),
				FetchedAt:   now,
				ExpiresAt:   now.Add(c.cacheTTL),
			})
		}
	}
	return refs, nil
}

func (c *Client) searchWithSeriesRefs(ctx context.Context, query, region string, limit int, bypassCache bool) ([]Product, error) {
	cleaned := CleanSearchQuery(query)
	if cleaned == "" {
		return nil, nil
	}
	cacheKey := fmt.Sprintf("series_search:%s:%d:%s", region, limit, strings.ToLower(cleaned))
	if !bypassCache && c.store != nil {
		if entry, err := c.store.GetAudibleCache(ctx, cacheKey, c.nowFn()); err == nil {
			var cached []Product
			if json.Unmarshal([]byte(entry.PayloadJSON), &cached) == nil {
				return cached, nil
			}
		}
	}

	params := url.Values{}
	params.Set("keywords", cleaned)
	params.Set("num_results", strconv.Itoa(limit))
	params.Set("response_groups", seriesRelResponseGroups)
	endpoint := fmt.Sprintf("%s/1.0/catalog/products?%s", c.baseURLs[region], params.Encode())

	body, _, err := c.getWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var env struct {
		Products []rawAudibleProduct `json:"products"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, err
	}
	prods := make([]Product, 0, len(env.Products))
	for _, raw := range env.Products {
		if strings.TrimSpace(raw.ASIN) == "" {
			continue
		}
		prods = append(prods, normalizeProduct(raw, region))
	}
	if c.store != nil {
		if payload, mErr := json.Marshal(prods); mErr == nil {
			now := c.nowFn()
			_ = c.store.PutAudibleCache(ctx, store.AudibleCacheEntry{
				CacheKey:    cacheKey,
				Kind:        "search",
				Region:      region,
				PayloadJSON: string(payload),
				FetchedAt:   now,
				ExpiresAt:   now.Add(c.seriesCacheTTL),
			})
		}
	}
	return prods, nil
}

func (c *Client) fetchProductsByASINBatch(ctx context.Context, region string, asins []string) ([]rawAudibleProduct, error) {
	if len(asins) == 0 {
		return nil, nil
	}
	params := url.Values{}
	params.Set("asins", strings.Join(asins, ","))
	params.Set("num_results", strconv.Itoa(len(asins)))
	params.Set("response_groups", seriesHydrateResponseGroups)
	endpoint := fmt.Sprintf("%s/1.0/catalog/products?%s", c.baseURLs[region], params.Encode())

	body, _, err := c.getWithRetry(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var env struct {
		Products []rawAudibleProduct `json:"products"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("decoding audible batch products: %w", err)
	}
	return env.Products, nil
}

func (c *Client) searchSeriesPaginatedFallback(ctx context.Context, region, seriesID, seriesName string) ([]rawAudibleProduct, error) {
	const pageSize = 25
	seen := make(map[string]struct{})
	var matched []rawAudibleProduct

	for page := 0; page < maxSeriesSearchPages; page++ {
		params := url.Values{}
		params.Set("keywords", CleanSearchQuery(seriesName))
		params.Set("num_results", strconv.Itoa(pageSize))
		params.Set("page", strconv.Itoa(page))
		params.Set("response_groups", seriesHydrateResponseGroups)
		endpoint := fmt.Sprintf("%s/1.0/catalog/products?%s", c.baseURLs[region], params.Encode())

		body, _, err := c.getWithRetry(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		var env struct {
			Products []rawAudibleProduct `json:"products"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return nil, err
		}
		for _, raw := range env.Products {
			a := strings.ToUpper(strings.TrimSpace(raw.ASIN))
			if a == "" || a == seriesID {
				continue
			}
			if _, dup := seen[a]; dup {
				continue
			}
			if productBelongsToSeries(raw, seriesID) {
				seen[a] = struct{}{}
				matched = append(matched, raw)
			}
		}
		if len(env.Products) < pageSize {
			break
		}
	}
	return matched, nil
}

func productBelongsToSeries(raw rawAudibleProduct, seriesID string) bool {
	for _, ref := range extractParentSeriesRefs(raw) {
		if strings.EqualFold(ref.ASIN, seriesID) {
			return true
		}
	}
	return false
}

func extractParentSeriesRefs(raw rawAudibleProduct) []SeriesRef {
	seen := make(map[string]int)
	var out []SeriesRef

	addRef := func(asin, title, seq string) {
		a := strings.ToUpper(strings.TrimSpace(asin))
		t := strings.TrimSpace(title)
		s := strings.TrimSpace(seq)
		if a == "" && t == "" {
			return
		}
		key := a
		if key == "" {
			key = "title:" + strings.ToLower(t)
		}
		if idx, exists := seen[key]; exists {
			if out[idx].Title == "" && t != "" {
				out[idx].Title = t
			}
			if out[idx].Sequence == "" && s != "" {
				out[idx].Sequence = s
			}
			return
		}
		seen[key] = len(out)
		out = append(out, SeriesRef{ASIN: a, Title: t, Sequence: s})
	}

	for _, sr := range raw.Series {
		addRef(extractASINFromStringOrURL(sr.ASIN, sr.URL), sr.Title, sr.Sequence)
	}
	for _, rel := range raw.Relationships {
		if strings.EqualFold(strings.TrimSpace(rel.RelationshipType), "series") &&
			(strings.EqualFold(strings.TrimSpace(rel.RelationshipToProduct), "parent") || strings.TrimSpace(rel.RelationshipToProduct) == "") {
			addRef(extractASINFromStringOrURL(rel.ASIN, rel.URL), rel.Title, rel.Sequence)
		}
	}
	return out
}

func extractASINFromStringOrURL(rawASIN, rawURL string) string {
	if a := strings.ToUpper(strings.TrimSpace(rawASIN)); asinRe.MatchString(a) {
		return a
	}
	if m := audibleURLASINRe.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(rawURL))); len(m) >= 2 && asinRe.MatchString(m[1]) {
		return m[1]
	}
	return ""
}

func pickBestSeriesRef(refs []SeriesRef, seriesName string) (SeriesRef, bool) {
	valid := make([]SeriesRef, 0, len(refs))
	for _, r := range refs {
		if asinRe.MatchString(r.ASIN) {
			valid = append(valid, r)
		}
	}
	if len(valid) == 0 {
		return SeriesRef{}, false
	}
	if len(valid) == 1 || strings.TrimSpace(seriesName) == "" {
		return valid[0], true
	}
	best := valid[0]
	bestSim := textSimilarity(seriesName, best.Title)
	for _, r := range valid[1:] {
		if sim := textSimilarity(seriesName, r.Title); sim > bestSim {
			best = r
			bestSim = sim
		}
	}
	return best, true
}

func buildSeriesCatalogItem(raw rawAudibleProduct, seriesID, seriesName, relSeq string) SeriesCatalogItem {
	seqRaw := strings.TrimSpace(relSeq)
	if seqRaw == "" {
		for _, sr := range raw.Series {
			if strings.EqualFold(extractASINFromStringOrURL(sr.ASIN, sr.URL), seriesID) && strings.TrimSpace(sr.Sequence) != "" {
				seqRaw = strings.TrimSpace(sr.Sequence)
				break
			}
		}
	}
	if seqRaw == "" && strings.TrimSpace(seriesName) != "" {
		for _, sr := range raw.Series {
			if textSimilarity(seriesName, sr.Title) >= 0.70 && strings.TrimSpace(sr.Sequence) != "" {
				seqRaw = strings.TrimSpace(sr.Sequence)
				break
			}
		}
	}
	if seqRaw == "" && len(raw.Series) > 0 {
		seqRaw = strings.TrimSpace(raw.Series[0].Sequence)
	}

	var narrators []string
	for _, n := range raw.Narrators {
		if name := strings.TrimSpace(n.Name); name != "" {
			narrators = append(narrators, name)
		}
	}

	title := strings.TrimSpace(raw.Title)
	subtitle := strings.TrimSpace(raw.Subtitle)
	parsed := seriesseq.ParseSeriesSequenceWithFallback(seqRaw, title, subtitle, seriesName)

	var seqNum *float64
	if !parsed.IsUnnumbered {
		v := parsed.SortKey
		seqNum = &v
	}
	isOmnibus := parsed.IsOmnibus || seriesseq.HasOmnibusTitleMarker(title, subtitle)
	isPrequel := parsed.IsPrequel || strings.EqualFold(seqRaw, "prequel") || strings.Contains(strings.ToLower(subtitle), "prequel")
	isNovella := parsed.IsNovella && !isOmnibus

	return SeriesCatalogItem{
		ASIN:           strings.ToUpper(strings.TrimSpace(raw.ASIN)),
		Title:          title,
		Subtitle:       subtitle,
		SequenceRaw:    seqRaw,
		SequenceNum:    seqNum,
		IsNovella:      isNovella,
		IsPrequel:      isPrequel,
		IsOmnibus:      isOmnibus,
		ReleaseDate:    normalizeReleaseDate(raw.ReleaseDate, raw.IssueDate),
		Narrator:       strings.Join(narrators, ", "),
		RuntimeMinutes: max(0, raw.RuntimeLengthMin),
	}
}

func buildSeriesCatalogItemFromStub(asin, title, seqRaw, seriesName string) SeriesCatalogItem {
	parsed := seriesseq.ParseSeriesSequenceWithFallback(seqRaw, title, "", seriesName)
	var seqNum *float64
	if !parsed.IsUnnumbered {
		v := parsed.SortKey
		seqNum = &v
	}
	isOmnibus := parsed.IsOmnibus || seriesseq.HasOmnibusTitleMarker(title, "")
	return SeriesCatalogItem{
		ASIN:        strings.ToUpper(strings.TrimSpace(asin)),
		Title:       strings.TrimSpace(title),
		SequenceRaw: strings.TrimSpace(seqRaw),
		SequenceNum: seqNum,
		IsNovella:   parsed.IsNovella && !isOmnibus,
		IsPrequel:   parsed.IsPrequel || strings.EqualFold(strings.TrimSpace(seqRaw), "prequel"),
		IsOmnibus:   isOmnibus,
	}
}
