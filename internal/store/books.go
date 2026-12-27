package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const bookColumns = `
	forge_id, fingerprint, relative_path, disposition,
	author, title, subtitle, series, series_index, narrator,
	year, genre, publisher, language, comment,
	duration_sec, bitrate_kbps, channels, format, audible_asin,
	include_in_run, tag_stamped, file_size, file_mtime,
	match_confidence, runtime_warning, cover_url, use_audible_cover, duplicate_of,
	preserve_bitrate, shelf_suffix, duplicate_ignored_of,
	has_cover, chapter_count, track_count,
	created_at, updated_at`

// CreateBook inserts a new book row keyed by ForgeID.
func (s *Store) CreateBook(ctx context.Context, b Book) (Book, error) {
	if strings.TrimSpace(b.ForgeID) == "" {
		return Book{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(b.RelativePath) == "" {
		return Book{}, fmt.Errorf("%w: relative_path is required", ErrInvalidInput)
	}
	if b.Disposition == "" {
		b.Disposition = DispositionIncoming
	}
	if !b.Disposition.Valid() {
		return Book{}, fmt.Errorf("%w: unknown disposition %q", ErrInvalidInput, b.Disposition)
	}

	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = b.CreatedAt
	}

	_, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO books (`+bookColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ForgeID,
		b.Fingerprint,
		b.RelativePath,
		string(b.Disposition),
		b.Author,
		b.Title,
		b.Subtitle,
		b.Series,
		b.SeriesIndex,
		b.Narrator,
		b.Year,
		b.Genre,
		b.Publisher,
		b.Language,
		b.Comment,
		b.DurationSec,
		b.BitrateKbps,
		b.Channels,
		b.Format,
		b.AudibleASIN,
		boolToInt(b.IncludeInRun),
		boolToInt(b.TagStamped),
		b.FileSize,
		b.FileMtime,
		b.MatchConfidence,
		b.RuntimeWarning,
		b.CoverURL,
		boolToInt(b.UseAudibleCover),
		b.DuplicateOf,
		boolToInt(b.PreserveBitrate),
		b.ShelfSuffix,
		b.DuplicateIgnoredOf,
		boolPtrToNullInt(b.HasCover),
		b.ChapterCount,
		b.TrackCount,
		formatTime(b.CreatedAt),
		formatTime(b.UpdatedAt),
	)
	if err != nil {
		return Book{}, fmt.Errorf("creating book %q: %w", b.ForgeID, mapWriteError(err))
	}

	return s.GetBook(ctx, b.ForgeID)
}

// GetBook fetches a single book by its immutable FORGE_ID.
func (s *Store) GetBook(ctx context.Context, forgeID string) (Book, error) {
	row := s.readDB.QueryRowContext(
		ctx,
		`SELECT `+bookColumns+` FROM books WHERE forge_id = ?`,
		forgeID,
	)
	b, err := scanBook(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Book{}, fmt.Errorf("book %q: %w", forgeID, ErrNotFound)
		}
		return Book{}, fmt.Errorf("getting book %q: %w", forgeID, err)
	}
	return b, nil
}

// FindBooksByFingerprint returns all books matching a content fingerprint.
func (s *Store) FindBooksByFingerprint(ctx context.Context, fingerprint string) ([]Book, error) {
	if strings.TrimSpace(fingerprint) == "" {
		return nil, nil
	}

	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT `+bookColumns+` FROM books WHERE fingerprint = ? ORDER BY created_at ASC`,
		fingerprint,
	)
	if err != nil {
		return nil, fmt.Errorf("finding books by fingerprint: %w", err)
	}
	defer rows.Close()

	return scanBooks(rows)
}

// GetBookByRelativePath fetches the most recently updated book with a matching relative_path.
func (s *Store) GetBookByRelativePath(ctx context.Context, relPath string) (Book, error) {
	row := s.readDB.QueryRowContext(
		ctx,
		`SELECT `+bookColumns+` FROM books WHERE relative_path = ? ORDER BY updated_at DESC LIMIT 1`,
		relPath,
	)
	b, err := scanBook(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Book{}, fmt.Errorf("book at %q: %w", relPath, ErrNotFound)
		}
		return Book{}, fmt.Errorf("getting book by path %q: %w", relPath, err)
	}
	return b, nil
}

// FindShelvedDuplicate searches shelved library books for a match by fingerprint,
// Audible ASIN, or case-insensitive Author + Title.
func (s *Store) FindShelvedDuplicate(ctx context.Context, fingerprint, asin, author, title string) (Book, string, bool) {
	if fp := strings.TrimSpace(fingerprint); fp != "" {
		row := s.readDB.QueryRowContext(
			ctx,
			`SELECT `+bookColumns+` FROM books WHERE disposition = 'shelved' AND fingerprint = ? ORDER BY updated_at DESC LIMIT 1`,
			fp,
		)
		if b, err := scanBook(row); err == nil {
			return b, "Exact audio fingerprint match", true
		}
	}
	if a := strings.ToUpper(strings.TrimSpace(asin)); a != "" {
		row := s.readDB.QueryRowContext(
			ctx,
			`SELECT `+bookColumns+` FROM books WHERE disposition = 'shelved' AND UPPER(audible_asin) = ? ORDER BY updated_at DESC LIMIT 1`,
			a,
		)
		if b, err := scanBook(row); err == nil {
			return b, "Matching Audible ASIN (" + a + ")", true
		}
	}
	auth := strings.TrimSpace(author)
	tit := strings.TrimSpace(title)
	if auth != "" && tit != "" {
		row := s.readDB.QueryRowContext(
			ctx,
			`SELECT `+bookColumns+` FROM books WHERE disposition = 'shelved' AND LOWER(TRIM(author)) = LOWER(?) AND LOWER(TRIM(title)) = LOWER(?) ORDER BY updated_at DESC LIMIT 1`,
			auth,
			tit,
		)
		if b, err := scanBook(row); err == nil {
			return b, "Matching Author & Title", true
		}
	}
	return Book{}, "", false
}

// ClearDuplicateLinks clears duplicate_of and duplicate_ignored_of on any incoming books pointing at targetForgeID.
func (s *Store) ClearDuplicateLinks(ctx context.Context, targetForgeID string) error {
	_, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE books
		SET duplicate_of = CASE WHEN duplicate_of = ? THEN '' ELSE duplicate_of END,
		    duplicate_ignored_of = CASE WHEN duplicate_ignored_of = ? THEN '' ELSE duplicate_ignored_of END,
		    updated_at = ?
		WHERE duplicate_of = ? OR duplicate_ignored_of = ?`,
		targetForgeID,
		targetForgeID,
		formatTime(time.Now().UTC()),
		targetForgeID,
		targetForgeID,
	)
	return err
}

// CountBooksByDisposition returns row counts grouped by disposition without loading full records.
func (s *Store) CountBooksByDisposition(ctx context.Context) (map[Disposition]int, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT disposition, COUNT(*) FROM books GROUP BY disposition`)
	if err != nil {
		return nil, fmt.Errorf("counting books by disposition: %w", err)
	}
	defer rows.Close()

	counts := make(map[Disposition]int)
	for rows.Next() {
		var disp string
		var n int
		if err := rows.Scan(&disp, &n); err != nil {
			return nil, fmt.Errorf("scanning disposition count: %w", err)
		}
		counts[Disposition(disp)] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating disposition counts: %w", err)
	}
	return counts, nil
}

// PendingProposalBookIDs returns a map of forge_id -> latest pending proposal ID.
func (s *Store) PendingProposalBookIDs(ctx context.Context) (map[string]int64, error) {
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT forge_id, MAX(id) FROM ai_proposals WHERE status = 'pending' GROUP BY forge_id`,
	)
	if err != nil {
		return nil, fmt.Errorf("querying pending proposal books: %w", err)
	}
	defer rows.Close()

	out := make(map[string]int64)
	for rows.Next() {
		var fid string
		var pid int64
		if err := rows.Scan(&fid, &pid); err != nil {
			return nil, fmt.Errorf("scanning pending proposal book: %w", err)
		}
		out[fid] = pid
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating pending proposal books: %w", err)
	}
	return out, nil
}

// CountBooks returns the exact number of books matching filter (ignoring Limit/Offset).
func (s *Store) CountBooks(ctx context.Context, filter BookFilter) (int, error) {
	where, args, err := buildBookFilterWhere(filter)
	if err != nil {
		return 0, err
	}
	query := "SELECT COUNT(*) FROM books"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	var count int
	if err := s.readDB.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting books: %w", err)
	}
	return count, nil
}

// ListBooks returns books matching the optional filter criteria, ordered by updated_at descending.
func (s *Store) ListBooks(ctx context.Context, filter BookFilter) ([]Book, error) {
	where, args, err := buildBookFilterWhere(filter)
	if err != nil {
		return nil, err
	}

	query := "SELECT " + bookColumns + " FROM books"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY " + buildBookOrderBy(filter.SortBy, filter.SortDir)

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
		if filter.Offset > 0 {
			query += " OFFSET ?"
			args = append(args, filter.Offset)
		}
	} else if filter.Offset > 0 {
		query += " LIMIT -1 OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing books: %w", err)
	}
	defer rows.Close()

	return scanBooks(rows)
}

func buildBookOrderBy(sortBy, sortDir string) string {
	dir := "ASC"
	if strings.EqualFold(strings.TrimSpace(sortDir), "desc") {
		dir = "DESC"
	}

	titleSortAsc := fmt.Sprintf("%s ASC, TRIM(title) COLLATE NOCASE ASC", sqlSortIgnoreArticle("title"))
	seriesSortAsc := fmt.Sprintf("%s ASC, TRIM(series) COLLATE NOCASE ASC", sqlSortIgnoreArticle("series"))

	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "run", "ready":
		return fmt.Sprintf("include_in_run %s, %s, forge_id ASC", dir, titleSortAsc)
	case "id", "forge_id":
		// ShortID displays the last 8 chars of UUIDv7; sort by the same tail for intuitive visual ordering.
		return fmt.Sprintf("SUBSTR(forge_id, -8) %s, forge_id %s", dir, dir)
	case "status", "disposition":
		return fmt.Sprintf("disposition %s, %s, forge_id ASC", dir, titleSortAsc)
	case "author":
		return fmt.Sprintf("CASE WHEN TRIM(author) = '' THEN 1 ELSE 0 END ASC, LOWER(author) %s, %s, CAST(series_index AS REAL) ASC, %s, forge_id ASC", dir, seriesSortAsc, titleSortAsc)
	case "title":
		return fmt.Sprintf("CASE WHEN TRIM(title) = '' THEN 1 ELSE 0 END ASC, %s %s, TRIM(title) COLLATE NOCASE %s, LOWER(author) ASC, forge_id ASC", sqlSortIgnoreArticle("title"), dir, dir)
	case "series":
		return fmt.Sprintf("CASE WHEN TRIM(series) = '' THEN 1 ELSE 0 END ASC, %s %s, TRIM(series) COLLATE NOCASE %s, CAST(series_index AS REAL) %s, series_index %s, %s, forge_id ASC", sqlSortIgnoreArticle("series"), dir, dir, dir, dir, titleSortAsc)
	case "fmt", "format":
		return fmt.Sprintf("LOWER(format) %s, %s, forge_id ASC", dir, titleSortAsc)
	case "audio", "bitrate":
		return fmt.Sprintf("bitrate_kbps %s, channels %s, %s, forge_id ASC", dir, dir, titleSortAsc)
	case "duration":
		return fmt.Sprintf("duration_sec %s, %s, forge_id ASC", dir, titleSortAsc)
	case "asin":
		return fmt.Sprintf("CASE WHEN TRIM(audible_asin) = '' THEN 1 ELSE 0 END ASC, LOWER(audible_asin) %s, %s, forge_id ASC", dir, titleSortAsc)
	default:
		return "updated_at DESC, forge_id DESC"
	}
}

func buildBookFilterWhere(filter BookFilter) ([]string, []any, error) {
	var where []string
	var args []any

	if filter.Disposition != "" {
		if !filter.Disposition.Valid() {
			return nil, nil, fmt.Errorf("%w: unknown disposition %q", ErrInvalidInput, filter.Disposition)
		}
		where = append(where, "disposition = ?")
		args = append(args, string(filter.Disposition))
	} else if len(filter.Dispositions) > 0 {
		placeholders := make([]string, 0, len(filter.Dispositions))
		for _, d := range filter.Dispositions {
			if !d.Valid() {
				return nil, nil, fmt.Errorf("%w: unknown disposition %q", ErrInvalidInput, d)
			}
			placeholders = append(placeholders, "?")
			args = append(args, string(d))
		}
		where = append(where, "disposition IN ("+strings.Join(placeholders, ",")+")")
	}

	if filter.MissingASIN {
		where = append(where, "TRIM(audible_asin) = ''")
	}

	if hi := strings.ToLower(strings.TrimSpace(filter.HealthIssue)); hi != "" {
		clause, ok := buildBookHealthClause(hi)
		if !ok {
			return nil, nil, fmt.Errorf("%w: unknown health issue %q", ErrInvalidInput, filter.HealthIssue)
		}
		where = append(where, clause)
	}

	if filter.ForgeIDs != nil {
		if len(filter.ForgeIDs) == 0 {
			where = append(where, "1 = 0")
		} else if len(filter.ForgeIDs) > 900 {
			// Avoid SQLite SQLITE_MAX_VARIABLE_NUMBER limits on large libraries.
			var b strings.Builder
			b.WriteString("forge_id IN (")
			for i, id := range filter.ForgeIDs {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteByte('\'')
				b.WriteString(strings.ReplaceAll(id, "'", "''"))
				b.WriteByte('\'')
			}
			b.WriteByte(')')
			where = append(where, b.String())
		} else {
			placeholders := make([]string, 0, len(filter.ForgeIDs))
			for _, id := range filter.ForgeIDs {
				placeholders = append(placeholders, "?")
				args = append(args, id)
			}
			where = append(where, "forge_id IN ("+strings.Join(placeholders, ",")+")")
		}
	}

	if filter.DuplicatesOnly {
		where = append(where, `(
			(TRIM(audible_asin) != '' AND UPPER(TRIM(audible_asin)) IN (
				SELECT UPPER(TRIM(audible_asin))
				FROM books
				WHERE disposition = 'shelved' AND TRIM(audible_asin) != ''
				GROUP BY UPPER(TRIM(audible_asin))
				HAVING COUNT(*) > 1
			))
			OR
			(TRIM(author) != '' AND TRIM(title) != '' AND (LOWER(TRIM(author)) || char(31) || LOWER(TRIM(title))) IN (
				SELECT LOWER(TRIM(author)) || char(31) || LOWER(TRIM(title))
				FROM books
				WHERE disposition = 'shelved' AND TRIM(author) != '' AND TRIM(title) != ''
				GROUP BY LOWER(TRIM(author)), LOWER(TRIM(title))
				HAVING COUNT(*) > 1
			))
		)`)
	}

	sf := strings.ToLower(strings.TrimSpace(filter.SearchField))
	switch sf {
	case "", "all", "author", "title", "subtitle", "series", "narrator", "asin", "audible_asin", "path", "relative_path", "filename", "id", "forge_id":
	default:
		return nil, nil, fmt.Errorf("%w: unknown search field %q", ErrInvalidInput, filter.SearchField)
	}

	if q := strings.TrimSpace(filter.Search); q != "" {
		pattern := "%" + q + "%"
		idPattern := "%" + strings.TrimPrefix(q, "~") + "%"
		switch sf {
		case "", "all":
			where = append(where, "(author LIKE ? OR title LIKE ? OR subtitle LIKE ? OR series LIKE ? OR narrator LIKE ? OR audible_asin LIKE ? OR relative_path LIKE ? OR forge_id LIKE ?)")
			args = append(args, pattern, pattern, pattern, pattern, pattern, pattern, pattern, idPattern)
		case "author":
			where = append(where, "author LIKE ?")
			args = append(args, pattern)
		case "title":
			where = append(where, "title LIKE ?")
			args = append(args, pattern)
		case "subtitle":
			where = append(where, "subtitle LIKE ?")
			args = append(args, pattern)
		case "series":
			where = append(where, "series LIKE ?")
			args = append(args, pattern)
		case "narrator":
			where = append(where, "narrator LIKE ?")
			args = append(args, pattern)
		case "asin", "audible_asin":
			where = append(where, "audible_asin LIKE ?")
			args = append(args, pattern)
		case "path", "relative_path", "filename":
			where = append(where, "relative_path LIKE ?")
			args = append(args, pattern)
		case "id", "forge_id":
			where = append(where, "forge_id LIKE ?")
			args = append(args, idPattern)
		}
	}

	return where, args, nil
}

// UpdateBook updates mutable metadata and workflow fields for an existing book.
func (s *Store) UpdateBook(ctx context.Context, b Book) (Book, error) {
	if strings.TrimSpace(b.ForgeID) == "" {
		return Book{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(b.RelativePath) == "" {
		return Book{}, fmt.Errorf("%w: relative_path is required", ErrInvalidInput)
	}
	if !b.Disposition.Valid() {
		return Book{}, fmt.Errorf("%w: unknown disposition %q", ErrInvalidInput, b.Disposition)
	}

	updatedAt := time.Now().UTC()
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE books
		SET fingerprint = ?, relative_path = ?, disposition = ?,
		    author = ?, title = ?, subtitle = ?, series = ?, series_index = ?, narrator = ?,
		    year = ?, genre = ?, publisher = ?, language = ?, comment = ?,
		    duration_sec = ?, bitrate_kbps = ?, channels = ?, format = ?, audible_asin = ?,
		    include_in_run = ?, tag_stamped = ?, file_size = ?, file_mtime = ?,
		    match_confidence = ?, runtime_warning = ?, cover_url = ?, use_audible_cover = ?, duplicate_of = ?,
		    preserve_bitrate = ?, shelf_suffix = ?, duplicate_ignored_of = ?,
		    has_cover = ?, chapter_count = ?, track_count = ?,
		    updated_at = ?
		WHERE forge_id = ?`,
		b.Fingerprint,
		b.RelativePath,
		string(b.Disposition),
		b.Author,
		b.Title,
		b.Subtitle,
		b.Series,
		b.SeriesIndex,
		b.Narrator,
		b.Year,
		b.Genre,
		b.Publisher,
		b.Language,
		b.Comment,
		b.DurationSec,
		b.BitrateKbps,
		b.Channels,
		b.Format,
		b.AudibleASIN,
		boolToInt(b.IncludeInRun),
		boolToInt(b.TagStamped),
		b.FileSize,
		b.FileMtime,
		b.MatchConfidence,
		b.RuntimeWarning,
		b.CoverURL,
		boolToInt(b.UseAudibleCover),
		b.DuplicateOf,
		boolToInt(b.PreserveBitrate),
		b.ShelfSuffix,
		b.DuplicateIgnoredOf,
		boolPtrToNullInt(b.HasCover),
		b.ChapterCount,
		b.TrackCount,
		formatTime(updatedAt),
		b.ForgeID,
	)
	if err != nil {
		return Book{}, fmt.Errorf("updating book %q: %w", b.ForgeID, mapWriteError(err))
	}

	n, err := res.RowsAffected()
	if err != nil {
		return Book{}, fmt.Errorf("checking updated book rows: %w", err)
	}
	if n == 0 {
		return Book{}, fmt.Errorf("book %q: %w", b.ForgeID, ErrNotFound)
	}

	return s.GetBook(ctx, b.ForgeID)
}

// UpdateBookDisposition changes only a book's workflow disposition and updated_at timestamp.
func (s *Store) UpdateBookDisposition(ctx context.Context, forgeID string, disposition Disposition) error {
	if !disposition.Valid() {
		return fmt.Errorf("%w: unknown disposition %q", ErrInvalidInput, disposition)
	}
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE books SET disposition = ?, updated_at = ? WHERE forge_id = ?`,
		string(disposition),
		formatTime(time.Now().UTC()),
		forgeID,
	)
	if err != nil {
		return fmt.Errorf("updating disposition for %q: %w", forgeID, mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking updated disposition rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("book %q: %w", forgeID, ErrNotFound)
	}
	return nil
}

// SetBookIncludeInRun toggles whether an incoming book is explicitly queued for the next pipeline run.
func (s *Store) SetBookIncludeInRun(ctx context.Context, forgeID string, include bool) (Book, error) {
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE books SET include_in_run = ?, updated_at = ? WHERE forge_id = ?`,
		boolToInt(include),
		formatTime(time.Now().UTC()),
		forgeID,
	)
	if err != nil {
		return Book{}, fmt.Errorf("updating include_in_run for %q: %w", forgeID, mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Book{}, fmt.Errorf("checking updated include_in_run rows: %w", err)
	}
	if n == 0 {
		return Book{}, fmt.Errorf("book %q: %w", forgeID, ErrNotFound)
	}
	return s.GetBook(ctx, forgeID)
}

// DeleteBook deletes a book and cascades to dependent records.
func (s *Store) DeleteBook(ctx context.Context, forgeID string) error {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM books WHERE forge_id = ?`, forgeID)
	if err != nil {
		return fmt.Errorf("deleting book %q: %w", forgeID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking deleted book rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("book %q: %w", forgeID, ErrNotFound)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanBook(row rowScanner) (Book, error) {
	var (
		b               Book
		disp            string
		year            sql.NullInt64
		includeInRun    int
		tagStamped      int
		matchConfidence sql.NullFloat64
		useAudibleCover int
		preserveBitrate int
		hasCover        sql.NullInt64
		chapterCount    sql.NullInt64
		trackCount      sql.NullInt64
		createdRaw      string
		updatedRaw      string
	)
	err := row.Scan(
		&b.ForgeID,
		&b.Fingerprint,
		&b.RelativePath,
		&disp,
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
		&b.Comment,
		&b.DurationSec,
		&b.BitrateKbps,
		&b.Channels,
		&b.Format,
		&b.AudibleASIN,
		&includeInRun,
		&tagStamped,
		&b.FileSize,
		&b.FileMtime,
		&matchConfidence,
		&b.RuntimeWarning,
		&b.CoverURL,
		&useAudibleCover,
		&b.DuplicateOf,
		&preserveBitrate,
		&b.ShelfSuffix,
		&b.DuplicateIgnoredOf,
		&hasCover,
		&chapterCount,
		&trackCount,
		&createdRaw,
		&updatedRaw,
	)
	if err != nil {
		return Book{}, err
	}

	b.Disposition = Disposition(disp)
	if year.Valid {
		y := int(year.Int64)
		b.Year = &y
	}
	b.IncludeInRun = includeInRun != 0
	b.TagStamped = tagStamped != 0
	if matchConfidence.Valid {
		c := matchConfidence.Float64
		b.MatchConfidence = &c
	}
	b.UseAudibleCover = useAudibleCover != 0
	b.PreserveBitrate = preserveBitrate != 0
	if hasCover.Valid {
		hc := hasCover.Int64 != 0
		b.HasCover = &hc
	}
	if chapterCount.Valid {
		cc := int(chapterCount.Int64)
		b.ChapterCount = &cc
	}
	if trackCount.Valid {
		tc := int(trackCount.Int64)
		b.TrackCount = &tc
	}
	if b.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Book{}, err
	}
	if b.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return Book{}, err
	}
	return b, nil
}

func scanBooks(rows *sql.Rows) ([]Book, error) {
	var books []Book
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning book: %w", err)
		}
		books = append(books, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating books: %w", err)
	}
	return books, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func boolPtrToNullInt(v *bool) any {
	if v == nil {
		return nil
	}
	return boolToInt(*v)
}
