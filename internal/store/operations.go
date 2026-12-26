package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const operationColumns = `
	id, forge_id, operation, source, model_name, confidence,
	before_json, after_json, reverted_at, created_at`

// RecordOperation appends an audit log entry with before/after JSON snapshots.
func (s *Store) RecordOperation(ctx context.Context, op Operation) (Operation, error) {
	if strings.TrimSpace(op.ForgeID) == "" {
		return Operation{}, fmt.Errorf("%w: forge_id is required", ErrInvalidInput)
	}
	if !op.Operation.Valid() {
		return Operation{}, fmt.Errorf("%w: unknown operation %q", ErrInvalidInput, op.Operation)
	}
	if !op.Source.Valid() {
		return Operation{}, fmt.Errorf("%w: unknown source %q", ErrInvalidInput, op.Source)
	}
	if strings.TrimSpace(op.BeforeJSON) == "" {
		op.BeforeJSON = "{}"
	}
	if strings.TrimSpace(op.AfterJSON) == "" {
		op.AfterJSON = "{}"
	}
	if op.CreatedAt.IsZero() {
		op.CreatedAt = time.Now().UTC()
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO operations_log
			(forge_id, operation, source, model_name, confidence, before_json, after_json, reverted_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		op.ForgeID,
		string(op.Operation),
		string(op.Source),
		op.ModelName,
		op.Confidence,
		op.BeforeJSON,
		op.AfterJSON,
		formatNullTime(op.RevertedAt),
		formatTime(op.CreatedAt),
	)
	if err != nil {
		return Operation{}, fmt.Errorf("recording operation for %q: %w", op.ForgeID, mapWriteError(err))
	}

	id, err := res.LastInsertId()
	if err != nil {
		return Operation{}, fmt.Errorf("reading operation id: %w", err)
	}
	return s.GetOperation(ctx, id)
}

// GetOperation fetches a single operation log entry by ID.
func (s *Store) GetOperation(ctx context.Context, id int64) (Operation, error) {
	row := s.readDB.QueryRowContext(
		ctx,
		`SELECT `+operationColumns+` FROM operations_log WHERE id = ?`,
		id,
	)
	op, err := scanOperation(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Operation{}, fmt.Errorf("operation %d: %w", id, ErrNotFound)
		}
		return Operation{}, fmt.Errorf("getting operation %d: %w", id, err)
	}
	return op, nil
}

// ListOperationsByBook returns operations for one book, newest first.
func (s *Store) ListOperationsByBook(ctx context.Context, forgeID string, limit int) ([]Operation, error) {
	query := `SELECT ` + operationColumns + ` FROM operations_log WHERE forge_id = ? ORDER BY id DESC`
	args := []any{forgeID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing operations for %q: %w", forgeID, err)
	}
	defer rows.Close()

	return scanOperations(rows)
}

// ListRecentOperations returns recent operations across all books, newest first.
func (s *Store) ListRecentOperations(ctx context.Context, limit int) ([]Operation, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT `+operationColumns+` FROM operations_log ORDER BY id DESC LIMIT ?`,
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("listing recent operations: %w", err)
	}
	defer rows.Close()

	return scanOperations(rows)
}

// ListActiveOperationsByType returns non-reverted operations of a given type, newest first.
func (s *Store) ListActiveOperationsByType(ctx context.Context, opType OperationType) ([]Operation, error) {
	if !opType.Valid() {
		return nil, fmt.Errorf("%w: unknown operation type %q", ErrInvalidInput, opType)
	}
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT `+operationColumns+` FROM operations_log WHERE operation = ? AND reverted_at IS NULL ORDER BY id DESC`,
		string(opType),
	)
	if err != nil {
		return nil, fmt.Errorf("listing active %s operations: %w", opType, err)
	}
	defer rows.Close()

	return scanOperations(rows)
}

// MarkOperationReverted stamps reverted_at on an existing operation.
func (s *Store) MarkOperationReverted(ctx context.Context, id int64, revertedAt time.Time) error {
	if revertedAt.IsZero() {
		revertedAt = time.Now().UTC()
	}
	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE operations_log SET reverted_at = ? WHERE id = ?`,
		formatTime(revertedAt),
		id,
	)
	if err != nil {
		return fmt.Errorf("marking operation %d reverted: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking reverted operation rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("operation %d: %w", id, ErrNotFound)
	}
	return nil
}

func scanOperation(row rowScanner) (Operation, error) {
	var (
		op          Operation
		opType      string
		source      string
		confidence  sql.NullFloat64
		revertedRaw sql.NullString
		createdRaw  string
	)
	err := row.Scan(
		&op.ID,
		&op.ForgeID,
		&opType,
		&source,
		&op.ModelName,
		&confidence,
		&op.BeforeJSON,
		&op.AfterJSON,
		&revertedRaw,
		&createdRaw,
	)
	if err != nil {
		return Operation{}, err
	}

	op.Operation = OperationType(opType)
	op.Source = OperationSource(source)
	if confidence.Valid {
		c := confidence.Float64
		op.Confidence = &c
	}
	if op.RevertedAt, err = parseNullTime(revertedRaw); err != nil {
		return Operation{}, err
	}
	if op.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Operation{}, err
	}
	return op, nil
}

func scanOperations(rows *sql.Rows) ([]Operation, error) {
	var ops []Operation
	for rows.Next() {
		op, err := scanOperation(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning operation: %w", err)
		}
		ops = append(ops, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating operations: %w", err)
	}
	return ops, nil
}
