package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// CreateDuplicateConflict records a FORGE_ID collision between two distinct paths.
func (s *Store) CreateDuplicateConflict(ctx context.Context, c DuplicateConflict) (DuplicateConflict, error) {
	if strings.TrimSpace(c.ForgeID) == "" {
		return DuplicateConflict{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(c.PathA) == "" || strings.TrimSpace(c.PathB) == "" {
		return DuplicateConflict{}, fmt.Errorf("%w: path_a and path_b are required", ErrInvalidInput)
	}
	if c.DetectedAt.IsZero() {
		c.DetectedAt = time.Now().UTC()
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO duplicate_conflicts (forge_id, path_a, path_b, detected_at, resolved_at)
		VALUES (?, ?, ?, ?, ?)`,
		c.ForgeID,
		c.PathA,
		c.PathB,
		formatTime(c.DetectedAt),
		formatNullTime(c.ResolvedAt),
	)
	if err != nil {
		return DuplicateConflict{}, fmt.Errorf("creating duplicate conflict for %q: %w", c.ForgeID, mapWriteError(err))
	}

	id, err := res.LastInsertId()
	if err != nil {
		return DuplicateConflict{}, fmt.Errorf("reading duplicate conflict id: %w", err)
	}
	c.ID = id
	c.DetectedAt = c.DetectedAt.UTC().Truncate(time.Microsecond)
	return c, nil
}

// ListDuplicateConflicts returns recorded duplicate conflicts, optionally filtered to unresolved only.
func (s *Store) ListDuplicateConflicts(ctx context.Context, unresolvedOnly bool) ([]DuplicateConflict, error) {
	query := `SELECT id, forge_id, path_a, path_b, detected_at, resolved_at FROM duplicate_conflicts`
	if unresolvedOnly {
		query += ` WHERE resolved_at IS NULL`
	}
	query += ` ORDER BY id DESC`

	rows, err := s.readDB.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("listing duplicate conflicts: %w", err)
	}
	defer rows.Close()

	var conflicts []DuplicateConflict
	for rows.Next() {
		var (
			c           DuplicateConflict
			detectedRaw string
			resolvedRaw sql.NullString
		)
		if err := rows.Scan(&c.ID, &c.ForgeID, &c.PathA, &c.PathB, &detectedRaw, &resolvedRaw); err != nil {
			return nil, fmt.Errorf("scanning duplicate conflict: %w", err)
		}
		var err error
		if c.DetectedAt, err = parseTime(detectedRaw); err != nil {
			return nil, err
		}
		if c.ResolvedAt, err = parseNullTime(resolvedRaw); err != nil {
			return nil, err
		}
		conflicts = append(conflicts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating duplicate conflicts: %w", err)
	}
	return conflicts, nil
}

// ResolveDuplicateConflict marks a duplicate conflict resolved.
func (s *Store) ResolveDuplicateConflict(ctx context.Context, id int64, resolvedAt time.Time) error {
	if resolvedAt.IsZero() {
		resolvedAt = time.Now().UTC()
	}
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE duplicate_conflicts SET resolved_at = ? WHERE id = ?`,
		formatTime(resolvedAt),
		id,
	)
	if err != nil {
		return fmt.Errorf("resolving duplicate conflict %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking resolved conflict rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("duplicate conflict %d: %w", id, ErrNotFound)
	}
	return nil
}
