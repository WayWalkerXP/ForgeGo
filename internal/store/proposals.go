package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const proposalColumns = `
	id, forge_id, status, confidence, provider, model,
	prompt_version, proposed_json, diff_summary, created_at, resolved_at, acknowledged_at`

// CreateProposal inserts a new AI metadata proposal.
func (s *Store) CreateProposal(ctx context.Context, p AIProposal) (AIProposal, error) {
	if strings.TrimSpace(p.ForgeID) == "" {
		return AIProposal{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if p.Status == "" {
		p.Status = ProposalPending
	}
	if !p.Status.Valid() {
		return AIProposal{}, fmt.Errorf("%w: unknown proposal status %q", ErrInvalidInput, p.Status)
	}
	if p.Confidence < 0.0 || p.Confidence > 1.0 {
		return AIProposal{}, fmt.Errorf("%w: confidence must be between 0.0 and 1.0", ErrInvalidInput)
	}
	if strings.TrimSpace(p.Provider) == "" {
		return AIProposal{}, fmt.Errorf("%w: provider is required", ErrInvalidInput)
	}
	if strings.TrimSpace(p.Model) == "" {
		return AIProposal{}, fmt.Errorf("%w: model is required", ErrInvalidInput)
	}
	if strings.TrimSpace(p.ProposedJSON) == "" {
		p.ProposedJSON = "{}"
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO ai_proposals
			(forge_id, status, confidence, provider, model, prompt_version, proposed_json, diff_summary, created_at, resolved_at, acknowledged_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ForgeID,
		string(p.Status),
		p.Confidence,
		p.Provider,
		p.Model,
		p.PromptVersion,
		p.ProposedJSON,
		p.DiffSummary,
		formatTime(p.CreatedAt),
		formatNullTime(p.ResolvedAt),
		formatNullTime(p.AcknowledgedAt),
	)
	if err != nil {
		return AIProposal{}, fmt.Errorf("creating proposal for %q: %w", p.ForgeID, mapWriteError(err))
	}

	id, err := res.LastInsertId()
	if err != nil {
		return AIProposal{}, fmt.Errorf("reading proposal id: %w", err)
	}
	return s.GetProposal(ctx, id)
}

// GetProposal fetches a single AI proposal by ID.
func (s *Store) GetProposal(ctx context.Context, id int64) (AIProposal, error) {
	row := s.readDB.QueryRowContext(
		ctx,
		`SELECT `+proposalColumns+` FROM ai_proposals WHERE id = ?`,
		id,
	)
	p, err := scanProposal(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AIProposal{}, fmt.Errorf("proposal %d: %w", id, ErrNotFound)
		}
		return AIProposal{}, fmt.Errorf("getting proposal %d: %w", id, err)
	}
	return p, nil
}

// ListProposals returns AI proposals matching filter criteria, newest first.
func (s *Store) ListProposals(ctx context.Context, filter ProposalFilter) ([]AIProposal, error) {
	var where []string
	var args []any

	if filter.ForgeID != "" {
		where = append(where, "forge_id = ?")
		args = append(args, filter.ForgeID)
	}
	if filter.Status != "" {
		if !filter.Status.Valid() {
			return nil, fmt.Errorf("%w: unknown proposal status %q", ErrInvalidInput, filter.Status)
		}
		where = append(where, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.UnacknowledgedOnly {
		where = append(where, "acknowledged_at IS NULL")
	}

	query := "SELECT " + proposalColumns + " FROM ai_proposals"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY id DESC"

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
		return nil, fmt.Errorf("listing proposals: %w", err)
	}
	defer rows.Close()

	var proposals []AIProposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning proposal: %w", err)
		}
		proposals = append(proposals, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating proposals: %w", err)
	}
	return proposals, nil
}

// UpdateProposalStatus transitions an AI proposal to a new status and sets resolved_at.
func (s *Store) UpdateProposalStatus(ctx context.Context, id int64, status ProposalStatus, resolvedAt *time.Time) error {
	if !status.Valid() {
		return fmt.Errorf("%w: unknown proposal status %q", ErrInvalidInput, status)
	}
	if status != ProposalPending && resolvedAt == nil {
		now := time.Now().UTC()
		resolvedAt = &now
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE ai_proposals SET status = ?, resolved_at = ? WHERE id = ?`,
		string(status),
		formatNullTime(resolvedAt),
		id,
	)
	if err != nil {
		return fmt.Errorf("updating proposal %d status: %w", id, mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking updated proposal rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("proposal %d: %w", id, ErrNotFound)
	}
	return nil
}

// AcknowledgeProposal clears a proposal from the active Review Inbox by stamping
// acknowledged_at. If the proposal is still pending, it is also transitioned to
// rejected so dismissing an unapplied proposal clears pending indicators.
func (s *Store) AcknowledgeProposal(ctx context.Context, id int64) (AIProposal, error) {
	if _, err := s.GetProposal(ctx, id); err != nil {
		return AIProposal{}, err
	}
	now := formatTime(time.Now().UTC())
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE ai_proposals
		SET status = CASE WHEN status = 'pending' THEN 'rejected' ELSE status END,
		    resolved_at = COALESCE(resolved_at, ?),
		    acknowledged_at = COALESCE(acknowledged_at, ?)
		WHERE id = ?`,
		now,
		now,
		id,
	)
	if err != nil {
		return AIProposal{}, fmt.Errorf("acknowledging proposal %d: %w", id, mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return AIProposal{}, fmt.Errorf("checking acknowledged proposal rows: %w", err)
	}
	if n == 0 {
		return AIProposal{}, fmt.Errorf("proposal %d: %w", id, ErrNotFound)
	}
	return s.GetProposal(ctx, id)
}

// AcknowledgeResolvedProposals marks all non-pending unacknowledged proposals as
// acknowledged so they leave the active Review Inbox while pending proposals remain.
func (s *Store) AcknowledgeResolvedProposals(ctx context.Context) (int64, error) {
	now := formatTime(time.Now().UTC())
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE ai_proposals
		SET acknowledged_at = ?
		WHERE acknowledged_at IS NULL AND status != 'pending'`,
		now,
	)
	if err != nil {
		return 0, fmt.Errorf("acknowledging resolved proposals: %w", mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("checking acknowledged resolved proposal rows: %w", err)
	}
	return n, nil
}

func scanProposal(row rowScanner) (AIProposal, error) {
	var (
		p               AIProposal
		status          string
		createdRaw      string
		resolvedRaw     sql.NullString
		acknowledgedRaw sql.NullString
	)
	err := row.Scan(
		&p.ID,
		&p.ForgeID,
		&status,
		&p.Confidence,
		&p.Provider,
		&p.Model,
		&p.PromptVersion,
		&p.ProposedJSON,
		&p.DiffSummary,
		&createdRaw,
		&resolvedRaw,
		&acknowledgedRaw,
	)
	if err != nil {
		return AIProposal{}, err
	}

	p.Status = ProposalStatus(status)
	if p.CreatedAt, err = parseTime(createdRaw); err != nil {
		return AIProposal{}, err
	}
	if p.ResolvedAt, err = parseNullTime(resolvedRaw); err != nil {
		return AIProposal{}, err
	}
	if p.AcknowledgedAt, err = parseNullTime(acknowledgedRaw); err != nil {
		return AIProposal{}, err
	}
	return p, nil
}
