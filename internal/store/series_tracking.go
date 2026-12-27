package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/seriesseq"
)

// SeriesWatch persists per-series Audible watchlist state, manual or resolved
// Audible series ID linkage, last check timestamp, and last sync error.
type SeriesWatch struct {
	SeriesKey       string     `json:"series_key"`
	SeriesName      string     `json:"series_name"`
	AuthorHint      string     `json:"author_hint"`
	AudibleSeriesID string     `json:"audible_series_id"`
	AudibleRegion   string     `json:"audible_region"`
	Watched         bool       `json:"watched"`
	LastCheckedAt   *time.Time `json:"last_checked_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// SeriesCatalogEntry stores one Audible catalog item cached for a series.
type SeriesCatalogEntry struct {
	SeriesKey      string    `json:"series_key"`
	ASIN           string    `json:"asin"`
	Title          string    `json:"title"`
	Subtitle       string    `json:"subtitle,omitempty"`
	SequenceRaw    string    `json:"sequence_raw,omitempty"`
	SequenceNum    *float64  `json:"sequence_num,omitempty"`
	IsNovella      bool      `json:"is_novella"`
	IsPrequel      bool      `json:"is_prequel"`
	IsOmnibus      bool      `json:"is_omnibus"`
	ReleaseDate    string    `json:"release_date,omitempty"`
	Narrator       string    `json:"narrator,omitempty"`
	RuntimeMinutes int       `json:"runtime_minutes"`
	FetchedAt      time.Time `json:"fetched_at"`
}

// SeriesIgnoredEntry suppresses a specific unowned Audible catalog entry for a series.
type SeriesIgnoredEntry struct {
	SeriesKey     string    `json:"series_key"`
	EntryKey      string    `json:"entry_key"`
	TitleSnapshot string    `json:"title_snapshot,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// CanonicalSeriesEntryKey computes a deterministic entry_key for series_ignored_entries
// (uppercase ASIN when present, otherwise normalized "title:<stem>" fallback).
func CanonicalSeriesEntryKey(asin, title string) string {
	if a := strings.ToUpper(strings.TrimSpace(asin)); a != "" {
		return a
	}
	if norm := seriesseq.NormalizeSeriesBookTitle(title, ""); norm != "" {
		return "title:" + norm
	}
	return strings.ToLower(strings.TrimSpace(title))
}

// GetSeriesWatch fetches watchlist metadata for one normalized series_key.
func (s *Store) GetSeriesWatch(ctx context.Context, seriesKey string) (SeriesWatch, error) {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return SeriesWatch{}, fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	var (
		w             SeriesWatch
		watchedInt    int
		lastChecked   sql.NullString
		updatedAtRaw  string
	)
	err := s.readDB.QueryRowContext(ctx, `
		SELECT series_key, series_name, author_hint, audible_series_id, audible_region,
		       watched, last_checked_at, last_error, updated_at
		FROM series_watch
		WHERE series_key = ?`, key,
	).Scan(
		&w.SeriesKey,
		&w.SeriesName,
		&w.AuthorHint,
		&w.AudibleSeriesID,
		&w.AudibleRegion,
		&watchedInt,
		&lastChecked,
		&w.LastError,
		&updatedAtRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SeriesWatch{}, fmt.Errorf("series watch %q: %w", key, ErrNotFound)
		}
		return SeriesWatch{}, fmt.Errorf("getting series watch %q: %w", key, err)
	}
	w.Watched = watchedInt != 0
	if lastChecked.Valid && strings.TrimSpace(lastChecked.String) != "" {
		if ts, parseErr := parseTime(lastChecked.String); parseErr == nil {
			w.LastCheckedAt = &ts
		}
	}
	w.UpdatedAt, _ = parseTime(updatedAtRaw)
	return w, nil
}

// ListWatchedSeries returns all series_watch rows with watched = 1 ordered by series_key.
func (s *Store) ListWatchedSeries(ctx context.Context) ([]SeriesWatch, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, series_name, author_hint, audible_series_id, audible_region,
		       watched, last_checked_at, last_error, updated_at
		FROM series_watch
		WHERE watched = 1
		ORDER BY series_key ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing watched series: %w", err)
	}
	defer rows.Close()
	return scanSeriesWatches(rows)
}

func (s *Store) listAllSeriesWatchesMap(ctx context.Context) (map[string]SeriesWatch, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, series_name, author_hint, audible_series_id, audible_region,
		       watched, last_checked_at, last_error, updated_at
		FROM series_watch`)
	if err != nil {
		return nil, fmt.Errorf("listing series_watch map: %w", err)
	}
	defer rows.Close()
	list, err := scanSeriesWatches(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]SeriesWatch, len(list))
	for _, w := range list {
		out[w.SeriesKey] = w
	}
	return out, nil
}

func scanSeriesWatches(rows *sql.Rows) ([]SeriesWatch, error) {
	out := make([]SeriesWatch, 0)
	for rows.Next() {
		var (
			w            SeriesWatch
			watchedInt   int
			lastChecked  sql.NullString
			updatedAtRaw string
		)
		if err := rows.Scan(
			&w.SeriesKey,
			&w.SeriesName,
			&w.AuthorHint,
			&w.AudibleSeriesID,
			&w.AudibleRegion,
			&watchedInt,
			&lastChecked,
			&w.LastError,
			&updatedAtRaw,
		); err != nil {
			return nil, fmt.Errorf("scanning series_watch: %w", err)
		}
		w.Watched = watchedInt != 0
		if lastChecked.Valid && strings.TrimSpace(lastChecked.String) != "" {
			if ts, err := parseTime(lastChecked.String); err == nil {
				w.LastCheckedAt = &ts
			}
		}
		w.UpdatedAt, _ = parseTime(updatedAtRaw)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// SetSeriesWatched toggles watched state for seriesKey while preserving existing Audible linkage.
func (s *Store) SetSeriesWatched(ctx context.Context, seriesKey, seriesName, authorHint string, watched bool) (SeriesWatch, error) {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return SeriesWatch{}, fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	name := strings.TrimSpace(seriesName)
	if name == "" {
		name = key
	}
	author := strings.TrimSpace(authorHint)
	now := formatTime(time.Now().UTC())

	if _, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO series_watch (series_key, series_name, author_hint, watched, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(series_key) DO UPDATE SET
			series_name = CASE WHEN excluded.series_name != '' THEN excluded.series_name ELSE series_watch.series_name END,
			author_hint = CASE WHEN excluded.author_hint != '' THEN excluded.author_hint ELSE series_watch.author_hint END,
			watched     = excluded.watched,
			updated_at  = excluded.updated_at`,
		key, name, author, boolToInt(watched), now,
	); err != nil {
		return SeriesWatch{}, fmt.Errorf("updating watched state for %q: %w", key, mapWriteError(err))
	}
	return s.GetSeriesWatch(ctx, key)
}

// SetSeriesAudibleIDOverride sets or resets (when audibleSeriesID == "") the linked
// Audible series ID for seriesKey, clearing stale cached catalog entries and last_error
// whenever the linked ID changes.
func (s *Store) SetSeriesAudibleIDOverride(ctx context.Context, seriesKey, seriesName, authorHint, audibleSeriesID, audibleRegion string) (SeriesWatch, error) {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return SeriesWatch{}, fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	name := strings.TrimSpace(seriesName)
	if name == "" {
		name = key
	}
	author := strings.TrimSpace(authorHint)
	asin := strings.ToUpper(strings.TrimSpace(audibleSeriesID))
	region := strings.ToLower(strings.TrimSpace(audibleRegion))
	now := formatTime(time.Now().UTC())

	var prevID string
	if prev, err := s.GetSeriesWatch(ctx, key); err == nil {
		prevID = strings.ToUpper(strings.TrimSpace(prev.AudibleSeriesID))
		if region == "" && asin != "" {
			region = prev.AudibleRegion
		}
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return SeriesWatch{}, fmt.Errorf("begin audible ID override tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO series_watch (series_key, series_name, author_hint, audible_series_id, audible_region, watched, last_checked_at, last_error, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, NULL, '', ?)
		ON CONFLICT(series_key) DO UPDATE SET
			series_name       = CASE WHEN excluded.series_name != '' THEN excluded.series_name ELSE series_watch.series_name END,
			author_hint       = CASE WHEN excluded.author_hint != '' THEN excluded.author_hint ELSE series_watch.author_hint END,
			audible_series_id = excluded.audible_series_id,
			audible_region    = excluded.audible_region,
			last_checked_at   = CASE WHEN series_watch.audible_series_id != excluded.audible_series_id OR excluded.audible_series_id = '' THEN NULL ELSE series_watch.last_checked_at END,
			last_error        = '',
			updated_at        = excluded.updated_at`,
		key, name, author, asin, region, now,
	); err != nil {
		return SeriesWatch{}, fmt.Errorf("saving audible_series_id for %q: %w", key, mapWriteError(err))
	}

	if asin == "" || asin != prevID {
		if _, err := tx.ExecContext(ctx, `DELETE FROM series_catalog_entries WHERE series_key = ?`, key); err != nil {
			return SeriesWatch{}, fmt.Errorf("clearing stale catalog entries for %q: %w", key, mapWriteError(err))
		}
	}

	if err := tx.Commit(); err != nil {
		return SeriesWatch{}, fmt.Errorf("committing audible ID override: %w", err)
	}
	return s.GetSeriesWatch(ctx, key)
}

// RecordSeriesSyncSuccess atomically saves the resolved Audible series ID, updates
// last_checked_at (clearing last_error), and replaces cached series_catalog_entries.
func (s *Store) RecordSeriesSyncSuccess(
	ctx context.Context,
	seriesKey, seriesName, authorHint, audibleSeriesID, audibleRegion string,
	checkedAt time.Time,
	entries []SeriesCatalogEntry,
) error {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	nowStr := formatTime(checkedAt.UTC())
	name := strings.TrimSpace(seriesName)
	if name == "" {
		name = key
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin series sync success tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO series_watch
			(series_key, series_name, author_hint, audible_series_id, audible_region, watched, last_checked_at, last_error, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, '', ?)
		ON CONFLICT(series_key) DO UPDATE SET
			series_name       = CASE WHEN excluded.series_name != '' THEN excluded.series_name ELSE series_watch.series_name END,
			author_hint       = CASE WHEN excluded.author_hint != '' THEN excluded.author_hint ELSE series_watch.author_hint END,
			audible_series_id = CASE WHEN excluded.audible_series_id != '' THEN excluded.audible_series_id ELSE series_watch.audible_series_id END,
			audible_region    = CASE WHEN excluded.audible_region != '' THEN excluded.audible_region ELSE series_watch.audible_region END,
			last_checked_at   = excluded.last_checked_at,
			last_error        = '',
			updated_at        = excluded.updated_at`,
		key,
		name,
		strings.TrimSpace(authorHint),
		strings.ToUpper(strings.TrimSpace(audibleSeriesID)),
		strings.ToLower(strings.TrimSpace(audibleRegion)),
		nowStr,
		nowStr,
	); err != nil {
		return fmt.Errorf("upserting series_watch on sync success: %w", mapWriteError(err))
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM series_catalog_entries WHERE series_key = ?`, key); err != nil {
		return fmt.Errorf("clearing previous catalog entries for %q: %w", key, mapWriteError(err))
	}

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO series_catalog_entries
			(series_key, asin, title, subtitle, sequence_raw, sequence_num, is_novella, is_prequel, is_omnibus, release_date, narrator, runtime_minutes, fetched_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(series_key, asin) DO UPDATE SET
			title           = excluded.title,
			subtitle        = excluded.subtitle,
			sequence_raw    = excluded.sequence_raw,
			sequence_num    = excluded.sequence_num,
			is_novella      = excluded.is_novella,
			is_prequel      = excluded.is_prequel,
			is_omnibus      = excluded.is_omnibus,
			release_date    = excluded.release_date,
			narrator        = excluded.narrator,
			runtime_minutes = excluded.runtime_minutes,
			fetched_at      = excluded.fetched_at`)
	if err != nil {
		return fmt.Errorf("preparing catalog entry insert: %w", err)
	}
	defer stmt.Close()

	for _, e := range entries {
		asin := strings.ToUpper(strings.TrimSpace(e.ASIN))
		if asin == "" {
			continue
		}
		fetchedStr := nowStr
		if !e.FetchedAt.IsZero() {
			fetchedStr = formatTime(e.FetchedAt.UTC())
		}
		if _, err := stmt.ExecContext(
			ctx,
			key,
			asin,
			strings.TrimSpace(e.Title),
			strings.TrimSpace(e.Subtitle),
			strings.TrimSpace(e.SequenceRaw),
			e.SequenceNum,
			boolToInt(e.IsNovella),
			boolToInt(e.IsPrequel),
			boolToInt(e.IsOmnibus),
			strings.TrimSpace(e.ReleaseDate),
			strings.TrimSpace(e.Narrator),
			max(0, e.RuntimeMinutes),
			fetchedStr,
		); err != nil {
			return fmt.Errorf("inserting catalog entry (%q, %q): %w", key, asin, mapWriteError(err))
		}
	}

	return tx.Commit()
}

// RecordSeriesSyncError records a sync failure on series_watch without erasing prior catalog data.
func (s *Store) RecordSeriesSyncError(ctx context.Context, seriesKey, seriesName, authorHint string, checkedAt time.Time, syncErr string) error {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	if checkedAt.IsZero() {
		checkedAt = time.Now().UTC()
	}
	nowStr := formatTime(checkedAt.UTC())
	name := strings.TrimSpace(seriesName)
	if name == "" {
		name = key
	}
	msg := strings.TrimSpace(syncErr)
	if runes := []rune(msg); len(runes) > 500 {
		msg = string(runes[:500])
	}

	if _, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO series_watch
			(series_key, series_name, author_hint, watched, last_checked_at, last_error, updated_at)
		VALUES (?, ?, ?, 0, ?, ?, ?)
		ON CONFLICT(series_key) DO UPDATE SET
			series_name     = CASE WHEN excluded.series_name != '' THEN excluded.series_name ELSE series_watch.series_name END,
			author_hint     = CASE WHEN excluded.author_hint != '' THEN excluded.author_hint ELSE series_watch.author_hint END,
			last_checked_at = excluded.last_checked_at,
			last_error      = excluded.last_error,
			updated_at      = excluded.updated_at`,
		key, name, strings.TrimSpace(authorHint), nowStr, msg, nowStr,
	); err != nil {
		return fmt.Errorf("recording series sync error for %q: %w", key, mapWriteError(err))
	}
	return nil
}

// ListSeriesCatalogEntries returns cached Audible catalog entries for seriesKey.
func (s *Store) ListSeriesCatalogEntries(ctx context.Context, seriesKey string) ([]SeriesCatalogEntry, error) {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return nil, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, asin, title, subtitle, sequence_raw, sequence_num,
		       is_novella, is_prequel, is_omnibus, release_date, narrator, runtime_minutes, fetched_at
		FROM series_catalog_entries
		WHERE series_key = ?
		ORDER BY COALESCE(sequence_num, 1e9) ASC, LOWER(title) ASC, asin ASC`, key)
	if err != nil {
		return nil, fmt.Errorf("listing catalog entries for %q: %w", key, err)
	}
	defer rows.Close()
	return scanSeriesCatalogEntries(rows)
}

func (s *Store) listAllSeriesCatalogEntriesMap(ctx context.Context) (map[string][]SeriesCatalogEntry, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, asin, title, subtitle, sequence_raw, sequence_num,
		       is_novella, is_prequel, is_omnibus, release_date, narrator, runtime_minutes, fetched_at
		FROM series_catalog_entries
		ORDER BY series_key ASC, COALESCE(sequence_num, 1e9) ASC, LOWER(title) ASC, asin ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing all catalog entries: %w", err)
	}
	defer rows.Close()
	list, err := scanSeriesCatalogEntries(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]SeriesCatalogEntry)
	for _, e := range list {
		out[e.SeriesKey] = append(out[e.SeriesKey], e)
	}
	return out, nil
}

func scanSeriesCatalogEntries(rows *sql.Rows) ([]SeriesCatalogEntry, error) {
	out := make([]SeriesCatalogEntry, 0)
	for rows.Next() {
		var (
			e          SeriesCatalogEntry
			seqNum     sql.NullFloat64
			isNov      int
			isPreq     int
			isOmn      int
			fetchedRaw string
		)
		if err := rows.Scan(
			&e.SeriesKey,
			&e.ASIN,
			&e.Title,
			&e.Subtitle,
			&e.SequenceRaw,
			&seqNum,
			&isNov,
			&isPreq,
			&isOmn,
			&e.ReleaseDate,
			&e.Narrator,
			&e.RuntimeMinutes,
			&fetchedRaw,
		); err != nil {
			return nil, fmt.Errorf("scanning series_catalog_entry: %w", err)
		}
		if seqNum.Valid {
			v := seqNum.Float64
			e.SequenceNum = &v
		}
		e.IsNovella = isNov != 0
		e.IsPrequel = isPreq != 0
		e.IsOmnibus = isOmn != 0
		e.FetchedAt, _ = parseTime(fetchedRaw)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// AddSeriesIgnoredEntry records an unowned Audible entry as ignored for seriesKey.
func (s *Store) AddSeriesIgnoredEntry(ctx context.Context, seriesKey, entryKey, titleSnapshot, reason string) error {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	ek := CanonicalSeriesEntryKey(entryKey, titleSnapshot)
	if key == "" || ek == "" {
		return fmt.Errorf("%w: series_key and entry_key are required", ErrInvalidInput)
	}
	nowStr := formatTime(time.Now().UTC())
	_, err := s.writeDB.ExecContext(ctx, `
		INSERT INTO series_ignored_entries (series_key, entry_key, title_snapshot, reason, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(series_key, entry_key) DO UPDATE SET
			title_snapshot = CASE WHEN excluded.title_snapshot != '' THEN excluded.title_snapshot ELSE series_ignored_entries.title_snapshot END,
			reason         = CASE WHEN excluded.reason != '' THEN excluded.reason ELSE series_ignored_entries.reason END`,
		key, ek, strings.TrimSpace(titleSnapshot), strings.TrimSpace(reason), nowStr,
	)
	if err != nil {
		return fmt.Errorf("ignoring series entry (%q, %q): %w", key, ek, mapWriteError(err))
	}
	return nil
}

// RemoveSeriesIgnoredEntry deletes an ignored entry from series_ignored_entries.
func (s *Store) RemoveSeriesIgnoredEntry(ctx context.Context, seriesKey, entryKey string) error {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	ek := strings.TrimSpace(entryKey)
	if key == "" || ek == "" {
		return fmt.Errorf("%w: series_key and entry_key are required", ErrInvalidInput)
	}
	// Try both raw trimmed key and uppercased ASIN form so callers don't get tripped by case.
	_, err := s.writeDB.ExecContext(ctx, `
		DELETE FROM series_ignored_entries
		WHERE series_key = ? AND (entry_key = ? OR entry_key = ?)`,
		key, ek, strings.ToUpper(ek),
	)
	if err != nil {
		return fmt.Errorf("un-ignoring series entry (%q, %q): %w", key, ek, mapWriteError(err))
	}
	return nil
}

// ListSeriesIgnoredEntries returns ignored entries for seriesKey keyed by entry_key.
func (s *Store) ListSeriesIgnoredEntries(ctx context.Context, seriesKey string) (map[string]SeriesIgnoredEntry, error) {
	key := seriesseq.NormalizeSeriesKey(seriesKey)
	if key == "" {
		return map[string]SeriesIgnoredEntry{}, nil
	}
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, entry_key, title_snapshot, reason, created_at
		FROM series_ignored_entries
		WHERE series_key = ?`, key)
	if err != nil {
		return nil, fmt.Errorf("listing ignored entries for %q: %w", key, err)
	}
	defer rows.Close()
	out := make(map[string]SeriesIgnoredEntry)
	for rows.Next() {
		var (
			ie         SeriesIgnoredEntry
			createdRaw string
		)
		if err := rows.Scan(&ie.SeriesKey, &ie.EntryKey, &ie.TitleSnapshot, &ie.Reason, &createdRaw); err != nil {
			return nil, err
		}
		ie.CreatedAt, _ = parseTime(createdRaw)
		out[ie.EntryKey] = ie
	}
	return out, rows.Err()
}

func (s *Store) listAllSeriesIgnoredEntriesMap(ctx context.Context) (map[string]map[string]SeriesIgnoredEntry, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		SELECT series_key, entry_key, title_snapshot, reason, created_at
		FROM series_ignored_entries`)
	if err != nil {
		return nil, fmt.Errorf("listing all ignored series entries: %w", err)
	}
	defer rows.Close()
	out := make(map[string]map[string]SeriesIgnoredEntry)
	for rows.Next() {
		var (
			ie         SeriesIgnoredEntry
			createdRaw string
		)
		if err := rows.Scan(&ie.SeriesKey, &ie.EntryKey, &ie.TitleSnapshot, &ie.Reason, &createdRaw); err != nil {
			return nil, err
		}
		ie.CreatedAt, _ = parseTime(createdRaw)
		if out[ie.SeriesKey] == nil {
			out[ie.SeriesKey] = make(map[string]SeriesIgnoredEntry)
		}
		out[ie.SeriesKey][ie.EntryKey] = ie
	}
	return out, rows.Err()
}

// OwnedASINsForSeries returns distinct non-empty uppercase ASINs, the canonical
// display name, and the primary author hint across shelved books in seriesKey.
func (s *Store) OwnedASINsForSeries(ctx context.Context, seriesKey string) (asins []string, displayName string, authorHint string, err error) {
	targetKey := DecodeSeriesURLKey(seriesKey)
	if targetKey == "" {
		return nil, "", "", fmt.Errorf("%w: series_key is required", ErrInvalidInput)
	}
	books, err := s.queryShelvedBooksForSeriesKey(ctx, targetKey)
	if err != nil {
		return nil, "", "", err
	}
	if len(books) == 0 {
		return nil, "", "", nil
	}
	rows := make([]shelvedSeriesRow, len(books))
	seen := make(map[string]struct{})
	for i, b := range books {
		rows[i] = shelvedSeriesRow{
			author:      b.Author,
			title:       b.Title,
			subtitle:    b.Subtitle,
			series:      b.Series,
			seriesIndex: b.SeriesIndex,
			audibleASIN: b.AudibleASIN,
		}
		if a := strings.ToUpper(strings.TrimSpace(b.AudibleASIN)); len(a) == 10 {
			if _, ok := seen[a]; !ok {
				seen[a] = struct{}{}
				asins = append(asins, a)
			}
		}
	}
	sum := buildSeriesSummaryFromRows(targetKey, rows)
	if len(sum.Authors) > 0 {
		authorHint = sum.Authors[0]
	}
	return asins, sum.DisplayName, authorHint, nil
}
