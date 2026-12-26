package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ListReviewedArchiveIDs returns the set of archive entry IDs marked as reviewed.
func (s *Store) ListReviewedArchiveIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT entry_id FROM archive_reviews`)
	if err != nil {
		return nil, fmt.Errorf("listing reviewed archive ids: %w", err)
	}
	defer rows.Close()

	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning reviewed archive id: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating reviewed archive ids: %w", err)
	}
	return out, nil
}

// IsArchiveReviewed reports whether entryID is currently marked reviewed.
func (s *Store) IsArchiveReviewed(ctx context.Context, entryID string) (bool, error) {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return false, nil
	}
	var id string
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT entry_id FROM archive_reviews WHERE entry_id = ?`,
		entryID,
	).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("checking archive review %q: %w", entryID, err)
	}
	return true, nil
}

// SetArchiveReviewed marks or unmarks an archive entry as reviewed in SQLite.
func (s *Store) SetArchiveReviewed(ctx context.Context, entryID, relPath string, reviewed bool) error {
	entryID = strings.TrimSpace(entryID)
	if entryID == "" {
		return fmt.Errorf("%w: entry_id is required", ErrInvalidInput)
	}
	if !reviewed {
		if _, err := s.writeDB.ExecContext(ctx, `DELETE FROM archive_reviews WHERE entry_id = ?`, entryID); err != nil {
			return fmt.Errorf("clearing archive review %q: %w", entryID, mapWriteError(err))
		}
		return nil
	}
	now := formatTime(time.Now().UTC())
	if _, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO archive_reviews (entry_id, rel_path, reviewed_at)
		VALUES (?, ?, ?)
		ON CONFLICT(entry_id) DO UPDATE SET rel_path = excluded.rel_path, reviewed_at = excluded.reviewed_at`,
		entryID,
		relPath,
		now,
	); err != nil {
		return fmt.Errorf("setting archive review %q: %w", entryID, mapWriteError(err))
	}
	return nil
}
