package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/internal/version"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	mode, err := s.store.JournalMode(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	schemaVer, err := s.store.SchemaVersion(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "database schema unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        version.Short(),
		"commit":         version.ResolvedCommit(),
		"built":          version.ResolvedBuildTime(),
		"journal_mode":   mode,
		"schema_version": schemaVer,
		"secret_backend": s.secrets.Backend(),
	})
}

func (s *Server) handleListBooksAPI(w http.ResponseWriter, r *http.Request) {
	disp := store.Disposition(strings.TrimSpace(r.URL.Query().Get("disposition")))
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	filter := store.BookFilter{
		Disposition:    disp,
		Search:         r.URL.Query().Get("q"),
		SearchField:    r.URL.Query().Get("field"),
		MissingASIN:    r.URL.Query().Get("missing_asin") == "true",
		DuplicatesOnly: r.URL.Query().Get("duplicates") == "true",
		SortBy:         r.URL.Query().Get("sort"),
		SortDir:        r.URL.Query().Get("dir"),
		Limit:          parseIntQuery(r, "limit", 250),
		Offset:         parseIntQuery(r, "offset", 0),
	}
	if disp == "" {
		switch scope {
		case "incoming":
			filter.Dispositions = []store.Disposition{store.DispositionIncoming, store.DispositionPendingReview, store.DispositionQuarantined}
		case "library":
			filter.Dispositions = []store.Disposition{store.DispositionShelved, store.DispositionMissing}
		}
	}
	books, err := s.store.ListBooks(r.Context(), filter)
	if err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to list books")
		return
	}
	if books == nil {
		books = []store.Book{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"books": books, "count": len(books)})
}

func (s *Server) handleGetBookAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	book, err := s.store.GetBook(r.Context(), forgeID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "book not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to fetch book")
		return
	}
	artifacts, _ := s.store.ListArtifactsByBook(r.Context(), forgeID)
	ops, _ := s.store.ListOperationsByBook(r.Context(), forgeID, 25)
	proposals, _ := s.store.ListProposals(r.Context(), store.ProposalFilter{ForgeID: forgeID, Limit: 25})
	writeJSON(w, http.StatusOK, map[string]any{
		"book":       book,
		"artifacts":  artifacts,
		"operations": ops,
		"proposals":  proposals,
	})
}

func (s *Server) handleCleanBookAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.PathValue("id"))
	job, err := s.enqueueCleanBook(r.Context(), forgeID, r.URL.Query().Get("allow_us_fallback") == "true")
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "book not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) handleListProposalsAPI(w http.ResponseWriter, r *http.Request) {
	status := store.ProposalStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	proposals, err := s.store.ListProposals(r.Context(), store.ProposalFilter{
		ForgeID:            strings.TrimSpace(r.URL.Query().Get("forge_id")),
		Status:             status,
		UnacknowledgedOnly: r.URL.Query().Get("unacknowledged") == "true",
		Limit:              parseIntQuery(r, "limit", 100),
		Offset:             parseIntQuery(r, "offset", 0),
	})
	if err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to list proposals")
		return
	}
	if proposals == nil {
		proposals = []store.AIProposal{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": proposals, "count": len(proposals)})
}

func (s *Server) handleGetProposalAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	prop, err := s.store.GetProposal(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "proposal not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to fetch proposal")
		return
	}
	writeJSON(w, http.StatusOK, prop)
}

func (s *Server) handleApproveProposalAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Optional JSON override of proposed metadata fields.
	var override *ai.ProposedMetadata
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(strings.TrimSpace(string(body))) > 0 {
		var payload struct {
			Changes *ai.ProposedMetadata `json:"changes"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		override = payload.Changes
	}

	op, err := s.approveProposalWithOverride(r.Context(), id, override)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, err.Error())
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"operation": op})
}

func (s *Server) handleRejectProposalAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	svc := s.buildAIService(r.Context())
	if err := svc.RejectProposal(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "proposal not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to reject proposal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": store.ProposalRejected})
}

func (s *Server) handleAcknowledgeProposalAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	prop, err := s.acknowledgeProposal(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "proposal not found")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to acknowledge proposal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposal": prop})
}

func (s *Server) handleAcknowledgeResolvedProposalsAPI(w http.ResponseWriter, r *http.Request) {
	count, err := s.acknowledgeResolvedProposals(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to clear resolved proposals")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"acknowledged": count})
}

func (s *Server) handleListJobsAPI(w http.ResponseWriter, r *http.Request) {
	jobList, err := s.store.ListJobs(r.Context(), store.JobFilter{
		ForgeID: strings.TrimSpace(r.URL.Query().Get("forge_id")),
		Type:    store.JobType(strings.TrimSpace(r.URL.Query().Get("type"))),
		Status:  store.JobStatus(strings.TrimSpace(r.URL.Query().Get("status"))),
		Limit:   parseIntQuery(r, "limit", 100),
		Offset:  parseIntQuery(r, "offset", 0),
	})
	if err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "failed to list jobs")
		return
	}
	if jobList == nil {
		jobList = []store.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobList, "count": len(jobList)})
}

func (s *Server) handleCancelJobAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	cancelled := s.runner.Cancel(id)
	writeJSON(w, http.StatusOK, map[string]any{"job_id": id, "cancelled": cancelled})
}

func (s *Server) handlePipelineScanAPI(w http.ResponseWriter, r *http.Request) {
	job, err := s.enqueueScan(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) handlePipelineRunAPI(w http.ResponseWriter, r *http.Request) {
	skipSettle := r.URL.Query().Get("skip_settle") == "true"
	requireReady := r.URL.Query().Get("all") != "true"
	job, err := s.enqueuePipelineRun(r.Context(), skipSettle, requireReady)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

func (s *Server) handleListOperationsAPI(w http.ResponseWriter, r *http.Request) {
	forgeID := strings.TrimSpace(r.URL.Query().Get("forge_id"))
	limit := parseIntQuery(r, "limit", 100)
	var (
		ops []store.Operation
		err error
	)
	if forgeID != "" {
		ops, err = s.store.ListOperationsByBook(r.Context(), forgeID, limit)
	} else {
		ops, err = s.store.ListRecentOperations(r.Context(), limit)
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "failed to list operations")
		return
	}
	if ops == nil {
		ops = []store.Operation{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"operations": ops, "count": len(ops)})
}

func (s *Server) handleRevertOperationAPI(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	revertOp, err := s.revertOperationAndPublish(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeAPIError(w, http.StatusNotFound, "operation not found")
		case errors.Is(err, pipeline.ErrAlreadyReverted):
			writeAPIError(w, http.StatusConflict, err.Error())
		default:
			writeAPIError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revert_operation": revertOp})
}

// --- Shared orchestration helpers used by both REST API and HTMX UI ---

func (s *Server) enqueueScan(ctx context.Context) (store.Job, error) {
	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeScan,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(10)
			if _, err := s.pipeline.ScanIncoming(runCtx, func(pct float64) {
				report(pct)
			}); err != nil {
				return err
			}
			report(100)
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
			return nil
		},
	})
	return job, err
}

func (s *Server) enqueuePipelineRun(ctx context.Context, skipSettle bool, requireReady bool) (store.Job, error) {
	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		Type: store.JobTypeConvert,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(1)
			_, err := s.pipeline.Run(runCtx, pipeline.RunOptions{
				SkipSettle:   skipSettle,
				RequireReady: requireReady,
				OnBookProgress: func(bp pipeline.BookProgress) {
					jobs.ReportItemProgress(runCtx, jobs.ItemProgress{
						BookIndex: bp.BookIndex,
						BookTotal: bp.BookTotal,
						ForgeID:   bp.ForgeID,
						BookTitle: bp.Title,
						Percent:   bp.BookPercent,
					})
					report(bp.JobPercent)
				},
			})
			if err != nil {
				return err
			}
			report(100)
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated})
			s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded})
			return nil
		},
	})
	return job, err
}

func (s *Server) enqueueCleanBook(ctx context.Context, forgeID string, allowUSFallback bool) (store.Job, error) {
	book, err := s.store.GetBook(ctx, forgeID)
	if err != nil {
		return store.Job{}, err
	}
	filePath, err := s.resolveBookAudioFile(book)
	if err != nil {
		return store.Job{}, err
	}

	job, _, err := s.runner.Submit(ctx, jobs.SubmitRequest{
		ForgeID: forgeID,
		Type:    store.JobTypeAIClean,
		Fn: func(runCtx context.Context, report jobs.ProgressReporter) error {
			report(15)
			svc := s.buildAIService(runCtx)
			_, err := svc.CleanBook(runCtx, ai.CleanBookInput{
				ForgeID:         forgeID,
				FilePath:        filePath,
				AllowUSFallback: allowUSFallback,
			})
			if err != nil {
				return err
			}
			report(100)
			s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: forgeID})
			return nil
		},
	})
	return job, err
}

func (s *Server) approveProposalWithOverride(ctx context.Context, proposalID int64, override *ai.ProposedMetadata) (store.Operation, error) {
	prop, err := s.store.GetProposal(ctx, proposalID)
	if err != nil {
		return store.Operation{}, err
	}
	book, err := s.store.GetBook(ctx, prop.ForgeID)
	if err != nil {
		return store.Operation{}, err
	}
	filePath, err := s.resolveBookFilePath(book)
	if err != nil {
		return store.Operation{}, err
	}

	var parsed ai.CleanProposal
	if err := json.Unmarshal([]byte(prop.ProposedJSON), &parsed); err != nil {
		return store.Operation{}, fmt.Errorf("decoding proposal JSON: %w", err)
	}
	if override != nil {
		parsed.Changes = *override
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
	s.bus.Publish(jobs.Event{
		Type:    jobs.EventProposalResolved,
		ForgeID: prop.ForgeID,
		Payload: map[string]any{"proposal_id": proposalID, "status": store.ProposalApproved, "operation_id": op.ID},
	})
	s.bus.Publish(jobs.Event{Type: jobs.EventOperationRecorded, ForgeID: prop.ForgeID})
	return op, nil
}

func (s *Server) revertOperationAndPublish(ctx context.Context, opID int64) (store.Operation, error) {
	revertOp, err := s.pipeline.RevertOperation(ctx, opID)
	if err != nil {
		return store.Operation{}, err
	}
	s.bus.Publish(jobs.Event{
		Type:    jobs.EventOperationReverted,
		ForgeID: revertOp.ForgeID,
		Payload: map[string]any{"reverted_id": opID, "revert_operation_id": revertOp.ID},
	})
	s.bus.Publish(jobs.Event{Type: jobs.EventBookUpdated, ForgeID: revertOp.ForgeID})
	return revertOp, nil
}

func (s *Server) acknowledgeProposal(ctx context.Context, proposalID int64) (store.AIProposal, error) {
	prop, err := s.store.AcknowledgeProposal(ctx, proposalID)
	if err != nil {
		return store.AIProposal{}, err
	}
	s.bus.Publish(jobs.Event{
		Type:    jobs.EventProposalResolved,
		ForgeID: prop.ForgeID,
		Payload: map[string]any{"proposal_id": proposalID, "status": prop.Status, "acknowledged": true},
	})
	return prop, nil
}

func (s *Server) acknowledgeResolvedProposals(ctx context.Context) (int64, error) {
	n, err := s.store.AcknowledgeResolvedProposals(ctx)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		s.bus.Publish(jobs.Event{
			Type:    jobs.EventProposalResolved,
			Payload: map[string]any{"acknowledged_count": n},
		})
	}
	return n, nil
}
