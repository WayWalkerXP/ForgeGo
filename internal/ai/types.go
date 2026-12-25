// Package ai implements forge's dual-provider AI metadata cleanup layer,
// supporting interchangeable local OpenAI-compatible endpoints and Gemini
// structured-output endpoints with strict validation, repair retry, prompt
// versioning, and high-confidence reversible auto-apply.
package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/media"
)

const (
	// PromptPurposeMetadataCleanup is the prompt revision purpose key in SQLite.
	PromptPurposeMetadataCleanup = "metadata_cleanup"
)

var (
	// ErrInvalidProposal indicates the model returned JSON that failed schema or semantic validation.
	ErrInvalidProposal = errors.New("invalid AI proposal")
	// ErrProviderUnavailable indicates no configured AI provider could satisfy the request.
	ErrProviderUnavailable = errors.New("AI provider unavailable")
)

// Cleaner is the core provider-agnostic metadata cleanup contract from PLAN.md.
type Cleaner interface {
	Propose(ctx context.Context, req CleanRequest) (CleanProposal, error)
}

// ModelInfo describes one selectable model returned by an AI endpoint.
type ModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	OwnedBy     string `json:"owned_by,omitempty"`
}

// ModelLister queries a configured endpoint for available models to display in settings UI.
type ModelLister interface {
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// Provider combines metadata cleaning, model discovery, and identity accessors.
type Provider interface {
	Cleaner
	ModelLister
	Name() string
	Model() string
}

// CleanRequest supplies deterministic book context and prompt policy to a Cleaner.
type CleanRequest struct {
	ForgeID          string           `json:"forge_id"`
	Filename         string           `json:"filename"`
	FolderName       string           `json:"folder_name,omitempty"`
	LocalDurationSec float64          `json:"local_duration_sec,omitempty"`
	CurrentTags      media.Metadata   `json:"current_tags"`
	AudibleMatch     *audible.Product `json:"audible_match,omitempty"`
	PromptPolicy     string           `json:"-"`
	PromptVersion    string           `json:"prompt_version,omitempty"`
	RepairContext    string           `json:"-"`
}

// ProposedMetadata holds optional metadata field updates proposed by the model.
// Nil fields mean "keep current value"; non-nil values replace the field.
type ProposedMetadata struct {
	Author      *string `json:"author,omitempty"`
	Title       *string `json:"title,omitempty"`
	Album       *string `json:"album,omitempty"`
	Subtitle    *string `json:"subtitle,omitempty"`
	Series      *string `json:"series,omitempty"`
	SeriesIndex *string `json:"series_index,omitempty"`
	Narrator    *string `json:"narrator,omitempty"`
	Year        *int    `json:"year,omitempty"`
	Genre       *string `json:"genre,omitempty"`
	Publisher   *string `json:"publisher,omitempty"`
	Language    *string `json:"language,omitempty"`
	AudibleASIN *string `json:"audible_asin,omitempty"`
	Comment     *string `json:"comment,omitempty"`
}

// CleanProposal is the strictly validated structured output returned by a Cleaner.
type CleanProposal struct {
	ForgeID       string           `json:"forge_id"`
	Confidence    float64          `json:"confidence"`
	Reasoning     string           `json:"reasoning"`
	Changes       ProposedMetadata `json:"changes"`
	Provider      string           `json:"provider,omitempty"`
	Model         string           `json:"model,omitempty"`
	PromptVersion string           `json:"prompt_version,omitempty"`
}

// ToTagPatch converts proposed changes into a media.TagPatch for pipeline application.
func (p CleanProposal) ToTagPatch() media.TagPatch {
	return media.TagPatch{
		Author:      p.Changes.Author,
		Title:       p.Changes.Title,
		Album:       p.Changes.Album,
		Subtitle:    p.Changes.Subtitle,
		Series:      p.Changes.Series,
		SeriesIndex: p.Changes.SeriesIndex,
		Narrator:    p.Changes.Narrator,
		Year:        p.Changes.Year,
		Genre:       p.Changes.Genre,
		Publisher:   p.Changes.Publisher,
		Language:    p.Changes.Language,
		AudibleASIN: p.Changes.AudibleASIN,
		Comment:     p.Changes.Comment,
	}
}

// DiffLines returns human-readable before -> after entries for fields that actually change.
func (p CleanProposal) DiffLines(current media.Metadata) []string {
	var diffs []string
	checkStr := func(field, cur string, next *string) {
		if next == nil {
			return
		}
		trimmed := strings.TrimSpace(*next)
		if strings.TrimSpace(cur) == trimmed {
			return
		}
		diffs = append(diffs, fmt.Sprintf("%s: %q -> %q", field, cur, trimmed))
	}

	checkStr("author", current.Author, p.Changes.Author)
	checkStr("title", current.Title, p.Changes.Title)
	checkStr("album", current.Album, p.Changes.Album)
	checkStr("subtitle", current.Subtitle, p.Changes.Subtitle)
	checkStr("series", current.Series, p.Changes.Series)
	checkStr("series_index", current.SeriesIndex, p.Changes.SeriesIndex)
	checkStr("narrator", current.Narrator, p.Changes.Narrator)
	checkStr("genre", current.Genre, p.Changes.Genre)
	checkStr("publisher", current.Publisher, p.Changes.Publisher)
	checkStr("language", current.Language, p.Changes.Language)
	checkStr("audible_asin", current.AudibleASIN, p.Changes.AudibleASIN)
	checkStr("comment", current.Comment, p.Changes.Comment)

	if p.Changes.Year != nil {
		curYear := 0
		if current.Year != nil {
			curYear = *current.Year
		}
		if curYear != *p.Changes.Year {
			diffs = append(diffs, fmt.Sprintf("year: %d -> %d", curYear, *p.Changes.Year))
		}
	}
	return diffs
}

// DiffSummary renders a single-string summary of effective changes.
func (p CleanProposal) DiffSummary(current media.Metadata) string {
	lines := p.DiffLines(current)
	if len(lines) == 0 {
		return "no metadata changes"
	}
	return strings.Join(lines, "; ")
}

// HasChanges reports whether applying this proposal modifies at least one metadata field.
func (p CleanProposal) HasChanges(current media.Metadata) bool {
	return len(p.DiffLines(current)) > 0
}
