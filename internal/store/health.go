package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// HealthIssue filter keys for shelved library books.
const (
	HealthIssueAny             = "any"
	HealthIssueMissingCover    = "missing_cover"
	HealthIssueNonM4B          = "non_m4b"
	HealthIssueUnchapteredM4B  = "unchaptered_m4b"
	HealthIssueMissingNarrator = "missing_narrator"
	HealthIssueMissingSeries   = "missing_series"
	HealthIssueSparseMetadata  = "sparse_metadata"
	HealthIssuePathDrift       = "path_drift"
)

// EntityKind identifies a normalizable entity dimension in the library.
type EntityKind string

const (
	EntityAuthor   EntityKind = "author"
	EntitySeries   EntityKind = "series"
	EntityNarrator EntityKind = "narrator"
)

// Valid reports whether k is an allowlisted normalizable entity dimension.
func (k EntityKind) Valid() bool {
	switch k {
	case EntityAuthor, EntitySeries, EntityNarrator:
		return true
	default:
		return false
	}
}

func (k EntityKind) column() (string, error) {
	switch k {
	case EntityAuthor:
		return "author", nil
	case EntitySeries:
		return "series", nil
	case EntityNarrator:
		return "narrator", nil
	default:
		return "", fmt.Errorf("%w: unsupported entity kind %q", ErrInvalidInput, k)
	}
}

func buildBookHealthClause(issue string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(issue)) {
	case HealthIssueMissingCover:
		return "(has_cover IS NOT NULL AND has_cover = 0)", true
	case HealthIssueNonM4B:
		return "(LOWER(TRIM(format)) != 'm4b' OR (track_count IS NOT NULL AND track_count > 1))", true
	case HealthIssueUnchapteredM4B:
		return "(LOWER(TRIM(format)) = 'm4b' AND chapter_count IS NOT NULL AND chapter_count = 0)", true
	case HealthIssueMissingNarrator:
		return "(TRIM(narrator) = '')", true
	case HealthIssueMissingSeries:
		return "(TRIM(series) = '' OR TRIM(series_index) = '')", true
	case HealthIssueSparseMetadata:
		return "(TRIM(audible_asin) = '' OR year IS NULL OR year <= 0 OR TRIM(author) = '' OR TRIM(title) = '' OR (TRIM(series) != '' AND TRIM(series_index) = ''))", true
	default:
		return "", false
	}
}

// HealthSQLCounts aggregates all SQL-evaluable health counts for shelved books in one query.
type HealthSQLCounts struct {
	TotalShelved    int
	UnprobedHealth  int
	MissingCover    int
	NonM4B          int
	UnchapteredM4B  int
	MissingNarrator int
	MissingSeries   int
	SparseMetadata  int
}

// CountShelvedHealthIssues executes a single aggregate SQL pass over shelved library books.
func (s *Store) CountShelvedHealthIssues(ctx context.Context) (HealthSQLCounts, error) {
	const q = `
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN has_cover IS NULL OR chapter_count IS NULL OR track_count IS NULL THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN has_cover IS NOT NULL AND has_cover = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN LOWER(TRIM(format)) != 'm4b' OR (track_count IS NOT NULL AND track_count > 1) THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN LOWER(TRIM(format)) = 'm4b' AND chapter_count IS NOT NULL AND chapter_count = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN TRIM(narrator) = '' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN TRIM(series) = '' OR TRIM(series_index) = '' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN TRIM(audible_asin) = '' OR year IS NULL OR year <= 0 OR TRIM(author) = '' OR TRIM(title) = '' OR (TRIM(series) != '' AND TRIM(series_index) = '') THEN 1 ELSE 0 END), 0)
FROM books
WHERE disposition = 'shelved'`

	var c HealthSQLCounts
	if err := s.readDB.QueryRowContext(ctx, q).Scan(
		&c.TotalShelved,
		&c.UnprobedHealth,
		&c.MissingCover,
		&c.NonM4B,
		&c.UnchapteredM4B,
		&c.MissingNarrator,
		&c.MissingSeries,
		&c.SparseMetadata,
	); err != nil {
		return HealthSQLCounts{}, fmt.Errorf("counting shelved health issues: %w", err)
	}
	return c, nil
}

// ShelvedHealthProjection is a lightweight projection of a shelved book (omitting
// large comment text) used for fast, purely DB-driven Path Drift and Any-Issue calculation.
type ShelvedHealthProjection struct {
	Book        Book
	HasSQLIssue bool
}

// ListShelvedHealthProjections streams lightweight metadata needed for purely DB-driven
// canonical path computation without reading large book descriptions or touching disk.
func (s *Store) ListShelvedHealthProjections(ctx context.Context) ([]ShelvedHealthProjection, error) {
	const q = `
SELECT
	forge_id, relative_path, format,
	author, title, subtitle, series, series_index, narrator,
	year, genre, publisher, language, audible_asin, shelf_suffix,
	CASE WHEN
		(has_cover IS NOT NULL AND has_cover = 0)
		OR (LOWER(TRIM(format)) != 'm4b' OR (track_count IS NOT NULL AND track_count > 1))
		OR (LOWER(TRIM(format)) = 'm4b' AND chapter_count IS NOT NULL AND chapter_count = 0)
		OR (TRIM(narrator) = '')
		OR (TRIM(series) = '' OR TRIM(series_index) = '' OR TRIM(audible_asin) = '' OR year IS NULL OR year <= 0 OR TRIM(author) = '' OR TRIM(title) = '')
	THEN 1 ELSE 0 END AS has_sql_issue
FROM books
WHERE disposition = 'shelved'`

	rows, err := s.readDB.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("listing shelved health projections: %w", err)
	}
	defer rows.Close()

	var out []ShelvedHealthProjection
	for rows.Next() {
		var (
			b        Book
			year     sql.NullInt64
			sqlIssue int
		)
		b.Disposition = DispositionShelved
		if err := rows.Scan(
			&b.ForgeID,
			&b.RelativePath,
			&b.Format,
			&b.Author,
			&b.Title,
			&b.Subtitle,
			&b.Series,
			&b.SeriesIndex,
			&b.Narrator,
			&year,
			&b.Genre,
			&b.Publisher,
			&b.Language,
			&b.AudibleASIN,
			&b.ShelfSuffix,
			&sqlIssue,
		); err != nil {
			return nil, fmt.Errorf("scanning shelved health projection: %w", err)
		}
		if year.Valid {
			y := int(year.Int64)
			b.Year = &y
		}
		out = append(out, ShelvedHealthProjection{
			Book:        b,
			HasSQLIssue: sqlIssue != 0,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating shelved health projections: %w", err)
	}
	return out, nil
}

// DistinctEntityCount pairs one exact entity name with how many shelved books carry it.
type DistinctEntityCount struct {
	Name      string `json:"name"`
	BookCount int    `json:"book_count"`
}

// ListDistinctShelvedEntities returns distinct non-empty Author, Series, or Narrator
// values across shelved library books with exact book counts.
func (s *Store) ListDistinctShelvedEntities(ctx context.Context, kind EntityKind) ([]DistinctEntityCount, error) {
	col, err := kind.column()
	if err != nil {
		return nil, err
	}
	orderExpr := fmt.Sprintf("LOWER(TRIM(%s)) ASC, TRIM(%s) ASC", col, col)
	if kind == EntitySeries {
		orderExpr = fmt.Sprintf("%s ASC, TRIM(%s) COLLATE NOCASE ASC, TRIM(%s) ASC", sqlSortIgnoreArticle(col), col, col)
	}
	query := fmt.Sprintf(
		`SELECT TRIM(%s) AS name, COUNT(*) AS cnt
		FROM books
		WHERE disposition = 'shelved' AND TRIM(%s) != ''
		GROUP BY TRIM(%s)
		ORDER BY %s`,
		col, col, col, orderExpr,
	)
	rows, err := s.readDB.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("listing distinct shelved %s entities: %w", kind, err)
	}
	defer rows.Close()

	var out []DistinctEntityCount
	for rows.Next() {
		var item DistinctEntityCount
		if err := rows.Scan(&item.Name, &item.BookCount); err != nil {
			return nil, fmt.Errorf("scanning entity count: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating entity counts: %w", err)
	}
	return out, nil
}

// ListShelvedBooksByEntityValues returns all shelved books whose trimmed Author,
// Series, or Narrator matches any value in names.
func (s *Store) ListShelvedBooksByEntityValues(ctx context.Context, kind EntityKind, names []string) ([]Book, error) {
	col, err := kind.column()
	if err != nil {
		return nil, err
	}
	cleaned := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		t := strings.TrimSpace(n)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		cleaned = append(cleaned, t)
	}
	if len(cleaned) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(cleaned))
	args := make([]any, len(cleaned))
	for i, v := range cleaned {
		placeholders[i] = "?"
		args[i] = v
	}
	query := fmt.Sprintf(
		`SELECT %s FROM books
		WHERE disposition = 'shelved' AND TRIM(%s) IN (%s)
		ORDER BY LOWER(author) ASC, %s ASC, TRIM(series) COLLATE NOCASE ASC, CAST(series_index AS REAL) ASC, %s ASC, TRIM(title) COLLATE NOCASE ASC, forge_id ASC`,
		bookColumns, col, strings.Join(placeholders, ","),
		sqlSortIgnoreArticle("series"),
		sqlSortIgnoreArticle("title"),
	)
	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing shelved books by %s: %w", kind, err)
	}
	defer rows.Close()

	return scanBooks(rows)
}
