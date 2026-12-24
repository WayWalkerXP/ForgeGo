package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PromptRevision is one immutable version of an editable AI prompt.
type PromptRevision struct {
	ID         int64
	Purpose    string
	Version    int
	PromptText string
	CreatedAt  time.Time
}

// Label returns a concise version tag such as "metadata_cleanup:v1".
func (p PromptRevision) Label() string {
	return fmt.Sprintf("%s:v%d", p.Purpose, p.Version)
}

// AISettings stores persisted runtime AI configuration (excluding raw secrets).
type AISettings struct {
	Enabled            bool
	ActiveProvider     string
	FallbackProvider   string
	AutoApplyThreshold float64
	LocalBaseURL       string
	LocalModel         string
	GeminiBaseURL      string
	GeminiModel        string
	ActivePromptID     *int64
	UpdatedAt          time.Time
}

// GetPromptRevision fetches one prompt revision by ID.
func (s *Store) GetPromptRevision(ctx context.Context, id int64) (PromptRevision, error) {
	var (
		rev        PromptRevision
		createdRaw string
	)
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT id, purpose, version, prompt_text, created_at FROM prompt_revisions WHERE id = ?`,
		id,
	).Scan(&rev.ID, &rev.Purpose, &rev.Version, &rev.PromptText, &createdRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PromptRevision{}, fmt.Errorf("prompt revision %d: %w", id, ErrNotFound)
		}
		return PromptRevision{}, fmt.Errorf("getting prompt revision %d: %w", id, err)
	}
	if rev.CreatedAt, err = parseTime(createdRaw); err != nil {
		return PromptRevision{}, err
	}
	return rev, nil
}

// LatestPromptRevision fetches the newest prompt revision for purpose.
func (s *Store) LatestPromptRevision(ctx context.Context, purpose string) (PromptRevision, error) {
	var (
		rev        PromptRevision
		createdRaw string
	)
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT id, purpose, version, prompt_text, created_at
		FROM prompt_revisions
		WHERE purpose = ?
		ORDER BY version DESC
		LIMIT 1`,
		purpose,
	).Scan(&rev.ID, &rev.Purpose, &rev.Version, &rev.PromptText, &createdRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PromptRevision{}, fmt.Errorf("prompt purpose %q: %w", purpose, ErrNotFound)
		}
		return PromptRevision{}, fmt.Errorf("getting latest prompt for %q: %w", purpose, err)
	}
	if rev.CreatedAt, err = parseTime(createdRaw); err != nil {
		return PromptRevision{}, err
	}
	return rev, nil
}

// ListPromptRevisions returns all prompt revisions for purpose ordered newest first.
func (s *Store) ListPromptRevisions(ctx context.Context, purpose string) ([]PromptRevision, error) {
	rows, err := s.readDB.QueryContext(
		ctx,
		`SELECT id, purpose, version, prompt_text, created_at
		FROM prompt_revisions
		WHERE purpose = ?
		ORDER BY version DESC`,
		purpose,
	)
	if err != nil {
		return nil, fmt.Errorf("listing prompt revisions for %q: %w", purpose, err)
	}
	defer rows.Close()

	var list []PromptRevision
	for rows.Next() {
		var (
			rev        PromptRevision
			createdRaw string
		)
		if err := rows.Scan(&rev.ID, &rev.Purpose, &rev.Version, &rev.PromptText, &createdRaw); err != nil {
			return nil, fmt.Errorf("scanning prompt revision: %w", err)
		}
		t, err := parseTime(createdRaw)
		if err != nil {
			return nil, err
		}
		rev.CreatedAt = t
		list = append(list, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating prompt revisions: %w", err)
	}
	return list, nil
}

// SavePromptRevision saves promptText for purpose if it differs from the latest
// revision (ignoring trailing whitespace), returning (revision, created, err).
func (s *Store) SavePromptRevision(ctx context.Context, purpose, promptText string) (PromptRevision, bool, error) {
	purpose = strings.TrimSpace(purpose)
	promptText = strings.TrimRight(promptText, " \t\r\n")
	if purpose == "" {
		return PromptRevision{}, false, fmt.Errorf("%w: prompt purpose is required", ErrInvalidInput)
	}
	if strings.TrimSpace(promptText) == "" {
		return PromptRevision{}, false, fmt.Errorf("%w: prompt text must not be empty", ErrInvalidInput)
	}

	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return PromptRevision{}, false, fmt.Errorf("beginning prompt save tx: %w", err)
	}

	var (
		latestID      int64
		latestVersion int
		latestText    string
		latestCreated string
	)
	err = tx.QueryRowContext(
		ctx,
		`SELECT id, version, prompt_text, created_at
		FROM prompt_revisions
		WHERE purpose = ?
		ORDER BY version DESC
		LIMIT 1`,
		purpose,
	).Scan(&latestID, &latestVersion, &latestText, &latestCreated)
	if err == nil {
		if strings.TrimRight(latestText, " \t\r\n") == promptText {
			_ = tx.Rollback()
			t, parseErr := parseTime(latestCreated)
			if parseErr != nil {
				return PromptRevision{}, false, parseErr
			}
			return PromptRevision{
				ID:         latestID,
				Purpose:    purpose,
				Version:    latestVersion,
				PromptText: latestText,
				CreatedAt:  t,
			}, false, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		return PromptRevision{}, false, fmt.Errorf("querying latest prompt: %w", err)
	}

	nextVersion := latestVersion + 1
	now := time.Now().UTC()
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO prompt_revisions (purpose, version, prompt_text, created_at)
		VALUES (?, ?, ?, ?)`,
		purpose,
		nextVersion,
		promptText,
		formatTime(now),
	)
	if err != nil {
		_ = tx.Rollback()
		return PromptRevision{}, false, fmt.Errorf("inserting prompt revision: %w", mapWriteError(err))
	}
	newID, err := res.LastInsertId()
	if err != nil {
		_ = tx.Rollback()
		return PromptRevision{}, false, fmt.Errorf("reading prompt revision id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return PromptRevision{}, false, fmt.Errorf("committing prompt revision: %w", err)
	}

	return PromptRevision{
		ID:         newID,
		Purpose:    purpose,
		Version:    nextVersion,
		PromptText: promptText,
		CreatedAt:  now.Truncate(time.Microsecond),
	}, true, nil
}

// GetAISettings reads the persisted singleton AI settings row, or ErrNotFound if not saved yet.
func (s *Store) GetAISettings(ctx context.Context) (AISettings, error) {
	var (
		cfg        AISettings
		enabled    int
		promptID   sql.NullInt64
		updatedRaw string
	)
	err := s.readDB.QueryRowContext(
		ctx,
		`SELECT enabled, active_provider, fallback_provider, auto_apply_threshold,
		        local_base_url, local_model, gemini_base_url, gemini_model,
		        active_prompt_id, updated_at
		FROM ai_settings WHERE id = 1`,
	).Scan(
		&enabled,
		&cfg.ActiveProvider,
		&cfg.FallbackProvider,
		&cfg.AutoApplyThreshold,
		&cfg.LocalBaseURL,
		&cfg.LocalModel,
		&cfg.GeminiBaseURL,
		&cfg.GeminiModel,
		&promptID,
		&updatedRaw,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AISettings{}, fmt.Errorf("ai_settings: %w", ErrNotFound)
		}
		return AISettings{}, fmt.Errorf("reading ai_settings: %w", err)
	}
	cfg.Enabled = enabled != 0
	if promptID.Valid {
		id := promptID.Int64
		cfg.ActivePromptID = &id
	}
	if cfg.UpdatedAt, err = parseTime(updatedRaw); err != nil {
		return AISettings{}, err
	}
	return cfg, nil
}

// SaveAISettings upserts the singleton runtime AI settings row.
func (s *Store) SaveAISettings(ctx context.Context, cfg AISettings) (AISettings, error) {
	if cfg.AutoApplyThreshold < 0.0 || cfg.AutoApplyThreshold > 1.0 {
		return AISettings{}, fmt.Errorf("%w: auto_apply_threshold must be between 0.0 and 1.0", ErrInvalidInput)
	}
	enabledInt := 0
	if cfg.Enabled {
		enabledInt = 1
	}
	now := time.Now().UTC()
	_, err := s.writeDB.ExecContext(
		ctx,
		`INSERT INTO ai_settings (
			id, enabled, active_provider, fallback_provider, auto_apply_threshold,
			local_base_url, local_model, gemini_base_url, gemini_model,
			active_prompt_id, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			active_provider = excluded.active_provider,
			fallback_provider = excluded.fallback_provider,
			auto_apply_threshold = excluded.auto_apply_threshold,
			local_base_url = excluded.local_base_url,
			local_model = excluded.local_model,
			gemini_base_url = excluded.gemini_base_url,
			gemini_model = excluded.gemini_model,
			active_prompt_id = excluded.active_prompt_id,
			updated_at = excluded.updated_at`,
		enabledInt,
		strings.TrimSpace(cfg.ActiveProvider),
		strings.TrimSpace(cfg.FallbackProvider),
		cfg.AutoApplyThreshold,
		strings.TrimSpace(cfg.LocalBaseURL),
		strings.TrimSpace(cfg.LocalModel),
		strings.TrimSpace(cfg.GeminiBaseURL),
		strings.TrimSpace(cfg.GeminiModel),
		cfg.ActivePromptID,
		formatTime(now),
	)
	if err != nil {
		return AISettings{}, fmt.Errorf("saving ai_settings: %w", mapWriteError(err))
	}
	return s.GetAISettings(ctx)
}
