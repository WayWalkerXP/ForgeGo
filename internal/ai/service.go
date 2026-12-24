package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

// CleanBookInput supplies parameters for one end-to-end AI book cleanup run.
type CleanBookInput struct {
	ForgeID         string
	FilePath        string
	AllowUSFallback bool
	SkipAudible     bool
}

// CleanBookResult summarizes the proposal persisted and whether auto-apply ran.
type CleanBookResult struct {
	Proposal      store.AIProposal
	Parsed        CleanProposal
	AutoApplied   bool
	OperationID   int64
	AudibleMatch  *audible.Product
	LocaleWarning string
	FallbackError error
}

// ServiceOptions configures an AI cleanup Service.
type ServiceOptions struct {
	Config   config.Config
	Store    *store.Store
	Pipeline *pipeline.Pipeline
	Audible  *audible.Client
	Bus      *jobs.EventBus
	Primary  Provider
	Fallback Provider
	Logger   *slog.Logger
}

// Service coordinates prompt versioning, Audible context enrichment, repair retry,
// fallback provider selection, and reversible high-confidence auto-apply.
type Service struct {
	cfg      config.Config
	store    *store.Store
	pipeline *pipeline.Pipeline
	audible  *audible.Client
	bus      *jobs.EventBus
	primary  Provider
	fallback Provider
	logger   *slog.Logger
}

// NewService constructs a Service, auto-wiring providers from cfg when not injected.
func NewService(opts ServiceOptions) *Service {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	primary := opts.Primary
	fallback := opts.Fallback
	if primary == nil {
		primary = providerFromConfig(opts.Config.AI, opts.Config.AI.ActiveProvider)
	}
	if fallback == nil && opts.Config.AI.FallbackProvider != "" {
		fallback = providerFromConfig(opts.Config.AI, opts.Config.AI.FallbackProvider)
	}

	return &Service{
		cfg:      opts.Config,
		store:    opts.Store,
		pipeline: opts.Pipeline,
		audible:  opts.Audible,
		bus:      opts.Bus,
		primary:  primary,
		fallback: fallback,
		logger:   logger,
	}
}

func providerFromConfig(cfg config.AIConfig, name string) Provider {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case config.ProviderLocal:
		if cfg.Local.BaseURL == "" || cfg.Local.Model == "" {
			return nil
		}
		return NewOpenAICompatAdapter(OpenAICompatOptions{
			BaseURL: cfg.Local.BaseURL,
			Model:   cfg.Local.Model,
			APIKey:  cfg.Local.APIKey,
			Timeout: cfg.RequestTimeout,
		})
	case config.ProviderGemini:
		if cfg.Gemini.APIKey.IsEmpty() {
			return nil
		}
		return NewGeminiAdapter(GeminiOptions{
			BaseURL: cfg.Gemini.BaseURL,
			Model:   cfg.Gemini.Model,
			APIKey:  cfg.Gemini.APIKey,
			Timeout: cfg.RequestTimeout,
		})
	default:
		return nil
	}
}

// ActivePrompt returns the active prompt revision from SQLite, seeding v1 from
// DefaultPromptPolicy if none has been recorded yet.
func (s *Service) ActivePrompt(ctx context.Context) (store.PromptRevision, error) {
	if settings, err := s.store.GetAISettings(ctx); err == nil && settings.ActivePromptID != nil {
		if rev, err := s.store.GetPromptRevision(ctx, *settings.ActivePromptID); err == nil {
			return rev, nil
		}
	}
	if latest, err := s.store.LatestPromptRevision(ctx, PromptPurposeMetadataCleanup); err == nil {
		return latest, nil
	}
	rev, _, err := s.store.SavePromptRevision(ctx, PromptPurposeMetadataCleanup, DefaultPromptPolicy)
	return rev, err
}

// SavePrompt records a new immutable prompt revision when text changed and updates ai_settings.
func (s *Service) SavePrompt(ctx context.Context, promptText string) (store.PromptRevision, bool, error) {
	rev, created, err := s.store.SavePromptRevision(ctx, PromptPurposeMetadataCleanup, promptText)
	if err != nil {
		return store.PromptRevision{}, false, err
	}

	settings, err := s.store.GetAISettings(ctx)
	if errors.Is(err, store.ErrNotFound) {
		settings = store.AISettings{
			Enabled:            s.cfg.AI.Enabled,
			ActiveProvider:     s.cfg.AI.ActiveProvider,
			FallbackProvider:   s.cfg.AI.FallbackProvider,
			AutoApplyThreshold: s.cfg.AI.AutoApplyThreshold,
			LocalBaseURL:       s.cfg.AI.Local.BaseURL,
			LocalModel:         s.cfg.AI.Local.Model,
			GeminiBaseURL:      s.cfg.AI.Gemini.BaseURL,
			GeminiModel:        s.cfg.AI.Gemini.Model,
		}
	} else if err != nil {
		return rev, created, err
	}
	id := rev.ID
	settings.ActivePromptID = &id
	if _, err := s.store.SaveAISettings(ctx, settings); err != nil {
		return rev, created, err
	}
	return rev, created, nil
}

// CleanBook enriches a book with optional Audible context, requests a proposal
// from the AI provider (with repair retry + fallback), records it in SQLite,
// and either auto-applies (if confidence >= AutoApplyThreshold) or queues it
// under pending_review.
func (s *Service) CleanBook(ctx context.Context, input CleanBookInput) (CleanBookResult, error) {
	if s.primary == nil && s.fallback == nil {
		return CleanBookResult{}, ErrProviderUnavailable
	}

	currentTags, err := media.ReadTags(ctx, input.FilePath)
	if err != nil {
		return CleanBookResult{}, fmt.Errorf("reading tags for AI cleanup: %w", err)
	}

	var localDurationSec float64
	if book, err := s.store.GetBook(ctx, input.ForgeID); err == nil {
		localDurationSec = book.DurationSec
	}

	promptRev, err := s.ActivePrompt(ctx)
	if err != nil {
		return CleanBookResult{}, fmt.Errorf("loading active prompt: %w", err)
	}

	var result CleanBookResult
	var runtimeWarning string

	// Optional Audible lookup enrichment, respecting locale rules and fuzzy runtime matching.
	if s.audible != nil && !input.SkipAudible {
		if currentTags.AudibleLocale != "" {
			res, locErr := audible.ResolveRegion(currentTags.AudibleLocale, s.cfg.Audible.Region, input.AllowUSFallback)
			if locErr != nil {
				var unsup *audible.UnsupportedLocaleError
				if errors.As(locErr, &unsup) {
					result.LocaleWarning = unsup.Error()
				}
			} else {
				result.LocaleWarning = res.Warning
				result.AudibleMatch = s.lookupAudibleBestMatch(ctx, currentTags, localDurationSec, input.AllowUSFallback)
			}
		} else {
			result.AudibleMatch = s.lookupAudibleBestMatch(ctx, currentTags, localDurationSec, input.AllowUSFallback)
		}
	}

	if result.AudibleMatch != nil && localDurationSec > 0 {
		_, _, runtimeWarning = audible.CheckRuntimeVariance(localDurationSec, result.AudibleMatch.DurationSec)
	}

	cleanReq := CleanRequest{
		ForgeID:          input.ForgeID,
		Filename:         filepath.Base(input.FilePath),
		FolderName:       filepath.Base(filepath.Dir(input.FilePath)),
		LocalDurationSec: localDurationSec,
		CurrentTags:      currentTags,
		AudibleMatch:     result.AudibleMatch,
		PromptPolicy:     promptRev.PromptText,
		PromptVersion:    promptRev.Label(),
	}

	proposal, err := s.proposeWithRetryAndFallback(ctx, cleanReq)
	if err != nil {
		// Graceful fallback: never crash the pipeline or move a book across tabs.
		result.FallbackError = err
		return result, fmt.Errorf("AI cleanup fell back to manual review: %w", err)
	}
	result.Parsed = proposal

	proposedJSON, err := json.Marshal(proposal)
	if err != nil {
		return result, fmt.Errorf("encoding proposed JSON: %w", err)
	}
	diffSummary := proposal.DiffSummary(currentTags)
	hasChanges := proposal.HasChanges(currentTags)
	threshold := s.cfg.AI.AutoApplyThreshold

	// Hard gate: never auto-apply when merged Author/Title is blank or runtime mismatch exists.
	mergedAfter := media.ApplyPatch(currentTags, proposal.ToTagPatch())
	hasValidCore := pipeline.HasValidCoreMetadata(mergedAfter.EffectiveAuthor(), mergedAfter.EffectiveTitle())

	shouldAutoApply := hasChanges &&
		hasValidCore &&
		runtimeWarning == "" &&
		proposal.Confidence >= threshold &&
		s.pipeline != nil

	storedStatus := store.ProposalPending
	var resolvedAt *time.Time
	if shouldAutoApply {
		now := time.Now().UTC()
		storedStatus = store.ProposalAutoApplied
		resolvedAt = &now
	}

	if shouldAutoApply {
		conf := proposal.Confidence
		op, _, err := s.pipeline.ApplyTagPatch(
			ctx,
			input.ForgeID,
			input.FilePath,
			proposal.ToTagPatch(),
			store.SourceAI,
			store.OperationAIApply,
			proposal.Model,
			&conf,
		)
		if err != nil {
			// Fall back to pending review if applying tags failed.
			storedStatus = store.ProposalPending
			resolvedAt = nil
			shouldAutoApply = false
			result.FallbackError = err
		} else {
			result.AutoApplied = true
			result.OperationID = op.ID
		}
	}

	stored, err := s.store.CreateProposal(ctx, store.AIProposal{
		ForgeID:       input.ForgeID,
		Status:        storedStatus,
		Confidence:    proposal.Confidence,
		Provider:      proposal.Provider,
		Model:         proposal.Model,
		PromptVersion: proposal.PromptVersion,
		ProposedJSON:  string(proposedJSON),
		DiffSummary:   diffSummary,
		ResolvedAt:    resolvedAt,
	})
	if err != nil {
		return result, fmt.Errorf("persisting AI proposal: %w", err)
	}
	result.Proposal = stored

	// Record confidence and any runtime warning on the book without overwriting its
	// tab disposition (incoming stays in Incoming; shelved stays in Library).
	if book, err := s.store.GetBook(ctx, input.ForgeID); err == nil {
		conf := proposal.Confidence
		book.MatchConfidence = &conf
		book.RuntimeWarning = runtimeWarning
		if result.AudibleMatch != nil && result.AudibleMatch.CoverURL != "" && book.CoverURL == "" {
			book.CoverURL = result.AudibleMatch.CoverURL
		}
		// When runtime variance holds back an incoming book, stage the Audible/proposed
		// metadata in SQLite so the user doesn't have to retype it before fixing narrator/edition.
		if runtimeWarning != "" && book.Disposition == store.DispositionIncoming {
			if mergedAfter.EffectiveAuthor() != "" {
				book.Author = mergedAfter.EffectiveAuthor()
			}
			if mergedAfter.EffectiveTitle() != "" {
				book.Title = mergedAfter.EffectiveTitle()
			}
			if mergedAfter.Series != "" {
				book.Series = mergedAfter.Series
			}
			if mergedAfter.SeriesIndex != "" {
				book.SeriesIndex = mergedAfter.SeriesIndex
			}
			if mergedAfter.Narrator != "" {
				book.Narrator = mergedAfter.Narrator
			}
			if mergedAfter.Year != nil {
				book.Year = mergedAfter.Year
			}
			if mergedAfter.AudibleASIN != "" {
				book.AudibleASIN = mergedAfter.AudibleASIN
			}
			book.IncludeInRun = false
		}
		if _, updErr := s.store.UpdateBook(ctx, book); updErr != nil {
			s.logger.Warn("failed updating book match metadata after AI clean", "forge_id", input.ForgeID, "err", updErr)
		}
	}

	if s.bus != nil {
		s.bus.Publish(jobs.Event{
			Type:    jobs.EventProposalCreated,
			ForgeID: input.ForgeID,
			Payload: map[string]any{
				"proposal_id":  stored.ID,
				"status":       stored.Status,
				"confidence":   stored.Confidence,
				"auto_applied": result.AutoApplied,
				"operation_id": result.OperationID,
			},
		})
	}

	return result, nil
}

// ApproveProposal applies a pending proposal's tag changes via the pipeline and marks it approved.
func (s *Service) ApproveProposal(ctx context.Context, proposalID int64, filePath string) (store.Operation, error) {
	prop, err := s.store.GetProposal(ctx, proposalID)
	if err != nil {
		return store.Operation{}, err
	}
	var parsed CleanProposal
	if err := json.Unmarshal([]byte(prop.ProposedJSON), &parsed); err != nil {
		return store.Operation{}, fmt.Errorf("decoding stored proposal %d: %w", proposalID, err)
	}

	conf := prop.Confidence
	op, _, err := s.pipeline.ApplyTagPatch(
		ctx,
		prop.ForgeID,
		filePath,
		parsed.ToTagPatch(),
		store.SourceManual,
		store.OperationAIApply,
		prop.Model,
		&conf,
	)
	if err != nil {
		return store.Operation{}, err
	}

	now := time.Now().UTC()
	if err := s.store.UpdateProposalStatus(ctx, proposalID, store.ProposalApproved, &now); err != nil {
		return store.Operation{}, err
	}
	if s.bus != nil {
		s.bus.Publish(jobs.Event{
			Type:    jobs.EventProposalResolved,
			ForgeID: prop.ForgeID,
			Payload: map[string]any{"proposal_id": proposalID, "status": store.ProposalApproved, "operation_id": op.ID},
		})
	}
	return op, nil
}

// RejectProposal marks a pending proposal rejected without touching any files.
func (s *Service) RejectProposal(ctx context.Context, proposalID int64) error {
	prop, err := s.store.GetProposal(ctx, proposalID)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if err := s.store.UpdateProposalStatus(ctx, proposalID, store.ProposalRejected, &now); err != nil {
		return err
	}
	if s.bus != nil {
		s.bus.Publish(jobs.Event{
			Type:    jobs.EventProposalResolved,
			ForgeID: prop.ForgeID,
			Payload: map[string]any{"proposal_id": proposalID, "status": store.ProposalRejected},
		})
	}
	return nil
}

// RevertProposal reverts an auto-applied or approved proposal's operation and marks the proposal reverted.
func (s *Service) RevertProposal(ctx context.Context, proposalID, operationID int64) (store.Operation, error) {
	prop, err := s.store.GetProposal(ctx, proposalID)
	if err != nil {
		return store.Operation{}, err
	}
	revertOp, err := s.pipeline.RevertOperation(ctx, operationID)
	if err != nil {
		return store.Operation{}, err
	}
	now := time.Now().UTC()
	if err := s.store.UpdateProposalStatus(ctx, proposalID, store.ProposalReverted, &now); err != nil {
		return store.Operation{}, err
	}
	if s.bus != nil {
		s.bus.Publish(jobs.Event{
			Type:    jobs.EventProposalResolved,
			ForgeID: prop.ForgeID,
			Payload: map[string]any{"proposal_id": proposalID, "status": store.ProposalReverted, "revert_operation_id": revertOp.ID},
		})
	}
	return revertOp, nil
}

func (s *Service) proposeWithRetryAndFallback(ctx context.Context, req CleanRequest) (CleanProposal, error) {
	maxRetries := max(0, s.cfg.AI.MaxRetries)
	providers := make([]Provider, 0, 2)
	if s.primary != nil {
		providers = append(providers, s.primary)
	}
	if s.fallback != nil {
		providers = append(providers, s.fallback)
	}

	var lastErr error
	for _, prov := range providers {
		attemptReq := req
		for attempt := 0; attempt <= maxRetries; attempt++ {
			proposal, err := prov.Propose(ctx, attemptReq)
			if err == nil {
				return proposal, nil
			}
			lastErr = err
			if errors.Is(err, ErrInvalidProposal) && attempt < maxRetries {
				attemptReq.RepairContext = err.Error()
				continue
			}
			break
		}
		s.logger.Warn("AI provider failed; checking fallback", "provider", prov.Name(), "err", lastErr)
	}
	return CleanProposal{}, lastErr
}

func (s *Service) lookupAudibleBestMatch(ctx context.Context, tags media.Metadata, localDurationSec float64, allowUSFallback bool) *audible.Product {
	opts := audible.LookupOptions{
		Locale:          tags.AudibleLocale,
		AllowUSFallback: allowUSFallback,
		Limit:           5,
	}
	if strings.TrimSpace(tags.AudibleASIN) != "" {
		if prod, _, err := s.audible.LookupASIN(ctx, tags.AudibleASIN, opts); err == nil {
			return &prod
		}
	}
	query := strings.TrimSpace(tags.EffectiveTitle() + " " + tags.EffectiveAuthor())
	if query != "" {
		if results, _, err := s.audible.Search(ctx, query, opts); err == nil && len(results) > 0 {
			ranked := audible.RankCandidates(tags.EffectiveTitle(), tags.EffectiveAuthor(), tags.AudibleASIN, localDurationSec, results)
			best := ranked[0].Product
			return &best
		}
	}
	return nil
}
