package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AudibleCacheEntry stores a cached Audible API lookup payload with expiration.
type AudibleCacheEntry struct {
	CacheKey    string
	Kind        string // "asin" or "search"
	Region      string
	PayloadJSON string
	FetchedAt   time.Time
	ExpiresAt   time.Time
}

// GetAudibleCache retrieves an unexpired cache entry by key.
// Returns ErrNotFound if absent or expired relative to now.
func (s *Store) GetAudibleCache(ctx context.Context, cacheKey string, now time.Time) (AudibleCacheEntry, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		e          AudibleCacheEntry
		fetchedRaw string
		expiresRaw string
	)
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT cache_key, kind, region, payload_json, fetched_at, expires_at
		FROM audible_cache
		WHERE cache_key = ? AND expires_at > ?`,
		cacheKey,
		formatTime(now),
	).Scan(&e.CacheKey, &e.Kind, &e.Region, &e.PayloadJSON, &fetchedRaw, &expiresRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AudibleCacheEntry{}, fmt.Errorf("audible cache %q: %w", cacheKey, ErrNotFound)
		}
		return AudibleCacheEntry{}, fmt.Errorf("reading audible cache %q: %w", cacheKey, err)
	}
	if e.FetchedAt, err = parseTime(fetchedRaw); err != nil {
		return AudibleCacheEntry{}, err
	}
	if e.ExpiresAt, err = parseTime(expiresRaw); err != nil {
		return AudibleCacheEntry{}, err
	}
	return e, nil
}

// PutAudibleCache inserts or replaces a cached Audible response.
func (s *Store) PutAudibleCache(ctx context.Context, entry AudibleCacheEntry) error {
	if strings.TrimSpace(entry.CacheKey) == "" {
		return fmt.Errorf("%w: cache_key is required", ErrInvalidInput)
	}
	if entry.Kind != "asin" && entry.Kind != "search" {
		return fmt.Errorf("%w: kind must be asin or search", ErrInvalidInput)
	}
	if strings.TrimSpace(entry.Region) == "" {
		return fmt.Errorf("%w: region is required", ErrInvalidInput)
	}
	if entry.FetchedAt.IsZero() {
		entry.FetchedAt = time.Now().UTC()
	}
	if entry.ExpiresAt.IsZero() {
		entry.ExpiresAt = entry.FetchedAt.Add(30 * 24 * time.Hour)
	}

	_, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO audible_cache (cache_key, kind, region, payload_json, fetched_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			kind = excluded.kind,
			region = excluded.region,
			payload_json = excluded.payload_json,
			fetched_at = excluded.fetched_at,
			expires_at = excluded.expires_at`,
		entry.CacheKey,
		entry.Kind,
		strings.ToLower(strings.TrimSpace(entry.Region)),
		entry.PayloadJSON,
		formatTime(entry.FetchedAt),
		formatTime(entry.ExpiresAt),
	)
	if err != nil {
		return fmt.Errorf("writing audible cache %q: %w", entry.CacheKey, mapWriteError(err))
	}
	return nil
}

// PruneExpiredAudibleCache removes expired entries and returns how many rows were deleted.
func (s *Store) PruneExpiredAudibleCache(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM audible_cache WHERE expires_at <= ?`, formatTime(now))
	if err != nil {
		return 0, fmt.Errorf("pruning audible cache: %w", err)
	}
	return res.RowsAffected()
}
