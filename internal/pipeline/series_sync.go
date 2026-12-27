package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/seriesseq"
	"github.com/waywalkerxp/forgego/internal/store"
)

// DefaultSeriesSyncTTL skips recently synced watched series during batch runs
// unless explicitly forced via single-series "Check Now".
const DefaultSeriesSyncTTL = 12 * time.Hour

// SeriesSyncResult reports the outcome of syncing one series against Audible.
type SeriesSyncResult struct {
	SeriesKey       string `json:"series_key"`
	SeriesName      string `json:"series_name"`
	AudibleSeriesID string `json:"audible_series_id,omitempty"`
	Region          string `json:"region,omitempty"`
	EntriesFetched  int    `json:"entries_fetched"`
	SkippedFresh    bool   `json:"skipped_fresh,omitempty"`
	Error           string `json:"error,omitempty"`
}

// BatchSeriesSyncSummary reports outcomes across a batch "Check Watched" run.
type BatchSeriesSyncSummary struct {
	TotalWatched int                `json:"total_watched"`
	Checked      int                `json:"checked"`
	SkippedFresh int                `json:"skipped_fresh"`
	Failed       int                `json:"failed"`
	Results      []SeriesSyncResult `json:"results"`
}

// SyncSingleSeries resolves and refreshes Audible catalog entries for one series_key
// (works whether watched is true or false). When force is true, bypasses TTL and cache.
func (p *Pipeline) SyncSingleSeries(
	ctx context.Context,
	client *audible.Client,
	seriesKeyOrParam string,
	force bool,
	ttl time.Duration,
) (SeriesSyncResult, error) {
	p.seriesMu.Lock()
	defer p.seriesMu.Unlock()

	if client == nil {
		client = p.audible
	}
	if client == nil {
		return SeriesSyncResult{}, errors.New("audible client is disabled or unavailable")
	}
	if ttl <= 0 {
		ttl = DefaultSeriesSyncTTL
	}

	key := store.DecodeSeriesURLKey(seriesKeyOrParam)
	if key == "" {
		return SeriesSyncResult{}, fmt.Errorf("%w: series_key is required", store.ErrInvalidInput)
	}

	watch, watchErr := p.store.GetSeriesWatch(ctx, key)
	ownedASINs, displayName, authorHint, err := p.store.OwnedASINsForSeries(ctx, key)
	if err != nil {
		return SeriesSyncResult{}, err
	}
	if displayName == "" && watchErr == nil {
		displayName = watch.SeriesName
	}
	if displayName == "" {
		return SeriesSyncResult{}, fmt.Errorf("series %q: %w", key, store.ErrNotFound)
	}
	if authorHint == "" && watchErr == nil {
		authorHint = watch.AuthorHint
	}

	now := time.Now().UTC()
	if !force && watchErr == nil && watch.LastCheckedAt != nil && watch.LastError == "" && now.Sub(*watch.LastCheckedAt) < ttl {
		return SeriesSyncResult{
			SeriesKey:       key,
			SeriesName:      displayName,
			AudibleSeriesID: watch.AudibleSeriesID,
			Region:          watch.AudibleRegion,
			SkippedFresh:    true,
		}, nil
	}

	lookupOpts := audible.LookupOptions{
		Locale:          watch.AudibleRegion,
		AllowUSFallback: true,
		BypassCache:     force,
	}

	resolved, resErr := client.ResolveSeriesID(ctx, displayName, authorHint, ownedASINs, watch.AudibleSeriesID, lookupOpts)
	if resErr != nil {
		_ = p.store.RecordSeriesSyncError(ctx, key, displayName, authorHint, now, resErr.Error())
		return SeriesSyncResult{
			SeriesKey:  key,
			SeriesName: displayName,
			Error:      resErr.Error(),
		}, resErr
	}

	fetchOpts := audible.LookupOptions{
		Locale:          resolved.Region,
		AllowUSFallback: true,
		BypassCache:     force,
	}
	items, region, _, fetchErr := client.FetchSeriesCatalog(ctx, resolved.SeriesID, displayName, fetchOpts)
	if fetchErr != nil {
		_ = p.store.RecordSeriesSyncError(ctx, key, displayName, authorHint, now, fetchErr.Error())
		return SeriesSyncResult{
			SeriesKey:       key,
			SeriesName:      displayName,
			AudibleSeriesID: resolved.SeriesID,
			Region:          resolved.Region,
			Error:           fetchErr.Error(),
		}, fetchErr
	}

	entries := make([]store.SeriesCatalogEntry, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.ASIN) == "" {
			continue
		}
		entries = append(entries, store.SeriesCatalogEntry{
			SeriesKey:      key,
			ASIN:           it.ASIN,
			Title:          it.Title,
			Subtitle:       it.Subtitle,
			SequenceRaw:    it.SequenceRaw,
			SequenceNum:    it.SequenceNum,
			IsNovella:      it.IsNovella,
			IsPrequel:      it.IsPrequel,
			IsOmnibus:      it.IsOmnibus,
			ReleaseDate:    it.ReleaseDate,
			Narrator:       it.Narrator,
			RuntimeMinutes: it.RuntimeMinutes,
			FetchedAt:      now,
		})
	}

	if err := p.store.RecordSeriesSyncSuccess(ctx, key, displayName, authorHint, resolved.SeriesID, region, now, entries); err != nil {
		return SeriesSyncResult{}, err
	}

	return SeriesSyncResult{
		SeriesKey:       key,
		SeriesName:      displayName,
		AudibleSeriesID: resolved.SeriesID,
		Region:          region,
		EntriesFetched:  len(entries),
	}, nil
}

// SyncWatchedSeries checks ONLY watched series (watched = 1), honoring TTL freshness
// unless force is true, with per-series fault isolation so one failing series records
// last_error and never halts the remaining watched series.
func (p *Pipeline) SyncWatchedSeries(
	ctx context.Context,
	client *audible.Client,
	force bool,
	ttl time.Duration,
	onProgress func(idx, total int, seriesName string),
) (BatchSeriesSyncSummary, error) {
	if client == nil {
		client = p.audible
	}
	if client == nil {
		return BatchSeriesSyncSummary{}, errors.New("audible client is disabled or unavailable")
	}
	if ttl <= 0 {
		ttl = DefaultSeriesSyncTTL
	}

	watched, err := p.store.ListWatchedSeries(ctx)
	if err != nil {
		return BatchSeriesSyncSummary{}, err
	}

	summary := BatchSeriesSyncSummary{
		TotalWatched: len(watched),
		Results:      make([]SeriesSyncResult, 0, len(watched)),
	}

	for i, w := range watched {
		if err := ctx.Err(); err != nil {
			return summary, err
		}
		name := strings.TrimSpace(w.SeriesName)
		if name == "" {
			name = w.SeriesKey
		}
		if onProgress != nil {
			onProgress(i+1, len(watched), name)
		}
		res, syncErr := p.SyncSingleSeries(ctx, client, seriesseq.NormalizeSeriesKey(w.SeriesKey), force, ttl)
		if syncErr != nil {
			summary.Failed++
			if res.SeriesKey == "" {
				res.SeriesKey = w.SeriesKey
				res.SeriesName = name
				res.Error = syncErr.Error()
			}
			if p.logger != nil {
				p.logger.Warn("watched series catalog sync failed", "series_key", w.SeriesKey, "err", syncErr)
			}
		} else if res.SkippedFresh {
			summary.SkippedFresh++
		} else {
			summary.Checked++
		}
		summary.Results = append(summary.Results, res)
	}

	return summary, nil
}
