package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const jobColumns = `
	id, forge_id, type, status, progress_pct, error, started_at, finished_at, created_at`

// CreateJob inserts a new job row into the queue.
func (s *Store) CreateJob(ctx context.Context, j Job) (Job, error) {
	if !j.Type.Valid() {
		return Job{}, fmt.Errorf("%w: unknown job type %q", ErrInvalidInput, j.Type)
	}
	if j.Status == "" {
		j.Status = JobStatusQueued
	}
	if !j.Status.Valid() {
		return Job{}, fmt.Errorf("%w: unknown job status %q", ErrInvalidInput, j.Status)
	}
	if j.ProgressPct < 0.0 || j.ProgressPct > 100.0 {
		return Job{}, fmt.Errorf("%w: progress_pct must be between 0 and 100", ErrInvalidInput)
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = time.Now().UTC()
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO jobs (forge_id, type, status, progress_pct, error, started_at, finished_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ForgeID,
		string(j.Type),
		string(j.Status),
		j.ProgressPct,
		j.Error,
		formatNullTime(j.StartedAt),
		formatNullTime(j.FinishedAt),
		formatTime(j.CreatedAt),
	)
	if err != nil {
		return Job{}, fmt.Errorf("creating job: %w", mapWriteError(err))
	}

	id, err := res.LastInsertId()
	if err != nil {
		return Job{}, fmt.Errorf("reading job id: %w", err)
	}
	return s.GetJob(ctx, id)
}

// GetJob fetches a single job by ID.
func (s *Store) GetJob(ctx context.Context, id int64) (Job, error) {
	row := s.readDB.QueryRowContext(
		ctx,
		`SELECT `+jobColumns+` FROM jobs WHERE id = ?`,
		id,
	)
	j, err := scanJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, fmt.Errorf("job %d: %w", id, ErrNotFound)
		}
		return Job{}, fmt.Errorf("getting job %d: %w", id, err)
	}
	return j, nil
}

// ListJobs returns jobs matching filter criteria, newest first.
func (s *Store) ListJobs(ctx context.Context, filter JobFilter) ([]Job, error) {
	var where []string
	var args []any

	if filter.ForgeID != "" {
		where = append(where, "forge_id = ?")
		args = append(args, filter.ForgeID)
	}
	if filter.Type != "" {
		if !filter.Type.Valid() {
			return nil, fmt.Errorf("%w: unknown job type %q", ErrInvalidInput, filter.Type)
		}
		where = append(where, "type = ?")
		args = append(args, string(filter.Type))
	}
	if filter.Status != "" {
		if !filter.Status.Valid() {
			return nil, fmt.Errorf("%w: unknown job status %q", ErrInvalidInput, filter.Status)
		}
		where = append(where, "status = ?")
		args = append(args, string(filter.Status))
	}

	query := "SELECT " + jobColumns + " FROM jobs"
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
		return nil, fmt.Errorf("listing jobs: %w", err)
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning job: %w", err)
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating jobs: %w", err)
	}
	return jobs, nil
}

// UpdateJobStatus updates a job's status, progress, error, and lifecycle timestamps.
func (s *Store) UpdateJobStatus(ctx context.Context, id int64, status JobStatus, progressPct float64, errMsg *string) error {
	if !status.Valid() {
		return fmt.Errorf("%w: unknown job status %q", ErrInvalidInput, status)
	}
	if progressPct < 0.0 || progressPct > 100.0 {
		return fmt.Errorf("%w: progress_pct must be between 0 and 100", ErrInvalidInput)
	}

	now := formatTime(time.Now().UTC())
	var (
		setStarted  any
		setFinished any
	)
	switch status {
	case JobStatusRunning:
		setStarted = now
	case JobStatusDone, JobStatusFailed, JobStatusCancelled:
		setFinished = now
	}

	res, err := s.writeDB.ExecContext(
		ctx,
		`UPDATE jobs
		SET status = ?,
		    progress_pct = ?,
		    error = ?,
		    started_at = COALESCE(started_at, ?),
		    finished_at = COALESCE(?, finished_at)
		WHERE id = ?`,
		string(status),
		progressPct,
		errMsg,
		setStarted,
		setFinished,
		id,
	)
	if err != nil {
		return fmt.Errorf("updating job %d: %w", id, mapWriteError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking updated job rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("job %d: %w", id, ErrNotFound)
	}
	return nil
}

func scanJob(row rowScanner) (Job, error) {
	var (
		j           Job
		forgeID     sql.NullString
		jType       string
		status      string
		errText     sql.NullString
		startedRaw  sql.NullString
		finishedRaw sql.NullString
		createdRaw  string
	)
	err := row.Scan(
		&j.ID,
		&forgeID,
		&jType,
		&status,
		&j.ProgressPct,
		&errText,
		&startedRaw,
		&finishedRaw,
		&createdRaw,
	)
	if err != nil {
		return Job{}, err
	}

	if forgeID.Valid {
		id := forgeID.String
		j.ForgeID = &id
	}
	j.Type = JobType(jType)
	j.Status = JobStatus(status)
	if errText.Valid {
		msg := errText.String
		j.Error = &msg
	}
	if j.StartedAt, err = parseNullTime(startedRaw); err != nil {
		return Job{}, err
	}
	if j.FinishedAt, err = parseNullTime(finishedRaw); err != nil {
		return Job{}, err
	}
	if j.CreatedAt, err = parseTime(createdRaw); err != nil {
		return Job{}, err
	}
	return j, nil
}
