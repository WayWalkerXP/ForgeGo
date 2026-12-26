package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CreateArtifact inserts a file artifact linked to an existing book.
func (s *Store) CreateArtifact(ctx context.Context, a BookArtifact) (BookArtifact, error) {
	if strings.TrimSpace(a.ForgeID) == "" {
		return BookArtifact{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if !a.ArtifactType.Valid() {
		return BookArtifact{}, fmt.Errorf("%w: unknown artifact_type %q", ErrInvalidInput, a.ArtifactType)
	}
	if strings.TrimSpace(a.Path) == "" {
		return BookArtifact{}, fmt.Errorf("%w: path is required", ErrInvalidInput)
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO book_artifacts (forge_id, artifact_type, path, size_bytes, sha256_partial, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		a.ForgeID,
		string(a.ArtifactType),
		a.Path,
		a.SizeBytes,
		a.SHA256Partial,
		formatTime(a.CreatedAt),
	)
	if err != nil {
		return BookArtifact{}, fmt.Errorf("creating artifact for %q: %w", a.ForgeID, mapWriteError(err))
	}

	id, err := res.LastInsertId()
	if err != nil {
		return BookArtifact{}, fmt.Errorf("reading artifact id: %w", err)
	}
	a.ID = id
	a.CreatedAt = a.CreatedAt.UTC().Truncate(time.Microsecond)
	return a, nil
}

// ListArtifactsByBook returns all artifacts belonging to a book ordered oldest first.
func (s *Store) ListArtifactsByBook(ctx context.Context, forgeID string) ([]BookArtifact, error) {
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT id, forge_id, artifact_type, path, size_bytes, sha256_partial, created_at
		FROM book_artifacts
		WHERE forge_id = ?
		ORDER BY id ASC`,
		forgeID,
	)
	if err != nil {
		return nil, fmt.Errorf("listing artifacts for %q: %w", forgeID, err)
	}
	defer rows.Close()

	var artifacts []BookArtifact
	for rows.Next() {
		var (
			a          BookArtifact
			aType      string
			createdRaw string
		)
		if err := rows.Scan(&a.ID, &a.ForgeID, &aType, &a.Path, &a.SizeBytes, &a.SHA256Partial, &createdRaw); err != nil {
			return nil, fmt.Errorf("scanning artifact: %w", err)
		}
		a.ArtifactType = ArtifactType(aType)
		t, err := parseTime(createdRaw)
		if err != nil {
			return nil, err
		}
		a.CreatedAt = t
		artifacts = append(artifacts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating artifacts: %w", err)
	}
	return artifacts, nil
}

// DeleteArtifact removes one artifact row by ID.
func (s *Store) DeleteArtifact(ctx context.Context, id int64) error {
	res, err := s.writeDB.ExecContext(ctx, `DELETE FROM book_artifacts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("deleting artifact %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking deleted artifact rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("artifact %d: %w", id, ErrNotFound)
	}
	return nil
}

// FindBookIDByArtifactHash returns the most recent book forge_id associated with
// a matching partial SHA-256 hash in book_artifacts, or ErrNotFound.
func (s *Store) FindBookIDByArtifactHash(ctx context.Context, sha256Partial string) (string, error) {
	sha256Partial = strings.TrimSpace(sha256Partial)
	if sha256Partial == "" {
		return "", ErrNotFound
	}
	var forgeID string
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT forge_id FROM book_artifacts WHERE sha256_partial = ? ORDER BY id DESC LIMIT 1`,
		sha256Partial,
	).Scan(&forgeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("finding book by artifact hash: %w", err)
	}
	return forgeID, nil
}
