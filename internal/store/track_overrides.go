package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ListIncomingTrackOverrides returns all staged track overrides for bookID ordered
// by track_number ascending, tie-breaking by rel_path.
func (s *Store) ListIncomingTrackOverrides(ctx context.Context, bookID string) ([]IncomingTrackOverride, error) {
	if strings.TrimSpace(bookID) == "" {
		return nil, fmt.Errorf("%w: book_id is required", ErrInvalidInput)
	}
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT book_id, rel_path, track_number, chapter_title, updated_at
		FROM incoming_track_overrides
		WHERE book_id = ?
		ORDER BY track_number ASC, rel_path ASC`,
		bookID,
	)
	if err != nil {
		return nil, fmt.Errorf("listing track overrides for %q: %w", bookID, err)
	}
	defer rows.Close()

	var items []IncomingTrackOverride
	for rows.Next() {
		var (
			ov         IncomingTrackOverride
			updatedRaw string
		)
		if err := rows.Scan(&ov.BookID, &ov.RelPath, &ov.TrackNumber, &ov.ChapterTitle, &updatedRaw); err != nil {
			return nil, fmt.Errorf("scanning track override: %w", err)
		}
		t, err := parseTime(updatedRaw)
		if err != nil {
			return nil, err
		}
		ov.UpdatedAt = t
		items = append(items, ov)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating track overrides: %w", err)
	}
	return items, nil
}

// ReplaceIncomingTrackOverrides atomically replaces all staged track overrides for bookID.
func (s *Store) ReplaceIncomingTrackOverrides(ctx context.Context, bookID string, items []IncomingTrackOverride) error {
	if strings.TrimSpace(bookID) == "" {
		return fmt.Errorf("%w: book_id is required", ErrInvalidInput)
	}
	for _, it := range items {
		if strings.TrimSpace(it.RelPath) == "" {
			return fmt.Errorf("%w: rel_path is required", ErrInvalidInput)
		}
		if it.TrackNumber < 1 {
			return fmt.Errorf("%w: track_number must be >= 1 (got %d for %q)", ErrInvalidInput, it.TrackNumber, it.RelPath)
		}
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting track override tx for %q: %w", bookID, err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM incoming_track_overrides WHERE book_id = ?`, bookID); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("clearing track overrides for %q: %w", bookID, mapWriteError(err))
	}

	nowStr := formatTime(time.Now().UTC())
	for _, it := range items {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO incoming_track_overrides (book_id, rel_path, track_number, chapter_title, updated_at)
			VALUES (?, ?, ?, ?, ?)`,
			bookID,
			it.RelPath,
			it.TrackNumber,
			it.ChapterTitle,
			nowStr,
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("inserting track override %q for %q: %w", it.RelPath, bookID, mapWriteError(err))
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing track overrides for %q: %w", bookID, err)
	}
	return nil
}

// DeleteIncomingTrackOverrides removes all staged track overrides for bookID.
func (s *Store) DeleteIncomingTrackOverrides(ctx context.Context, bookID string) error {
	if strings.TrimSpace(bookID) == "" {
		return nil
	}
	if _, err := s.writeDB.ExecContext(ctx, `DELETE FROM incoming_track_overrides WHERE book_id = ?`, bookID); err != nil {
		return fmt.Errorf("deleting track overrides for %q: %w", bookID, err)
	}
	return nil
}

// DeleteIncomingTrackOverridesByRelPaths removes stale track overrides matching relPaths for bookID.
func (s *Store) DeleteIncomingTrackOverridesByRelPaths(ctx context.Context, bookID string, relPaths []string) error {
	if strings.TrimSpace(bookID) == "" || len(relPaths) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(relPaths))
	args := make([]any, 0, len(relPaths)+1)
	args = append(args, bookID)
	for _, rp := range relPaths {
		if rp == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		args = append(args, rp)
	}
	if len(placeholders) == 0 {
		return nil
	}
	query := `DELETE FROM incoming_track_overrides WHERE book_id = ? AND rel_path IN (` + strings.Join(placeholders, ",") + `)`
	if _, err := s.writeDB.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("pruning stale track overrides for %q: %w", bookID, err)
	}
	return nil
}

// IncomingTrackOverrideBookIDs returns the set of book IDs that currently have
// at least one staged track override row.
func (s *Store) IncomingTrackOverrideBookIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT book_id FROM incoming_track_overrides`)
	if err != nil {
		return nil, fmt.Errorf("listing books with track overrides: %w", err)
	}
	defer rows.Close()

	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning track override book_id: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating track override book_ids: %w", err)
	}
	return out, nil
}
