package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func newCLICmd(app *appContext) *cobra.Command {
	var (
		localMode bool
		jsonOut   bool
	)

	cliCmd := &cobra.Command{
		Use:   "cli",
		Short: "Headless CLI operations against a running forge daemon (or local SQLite fallback)",
	}
	cliCmd.PersistentFlags().BoolVar(&localMode, "local", false, "operate directly on local SQLite/filesystem instead of calling forge serve")
	cliCmd.PersistentFlags().BoolVar(&jsonOut, "json", false, "emit machine-readable JSON output")

	tryDaemon := func(ctx context.Context) (*api.Client, bool) {
		if localMode {
			return nil, false
		}
		client := app.apiClient()
		probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		if _, err := client.Health(probeCtx); err != nil {
			// If the user explicitly passed --server, don't silently fall back.
			if strings.TrimSpace(app.serverFlag) != "" {
				return client, true
			}
			return nil, false
		}
		return client, true
	}

	writeJSONOut := func(cmd *cobra.Command, v any) error {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}

	// --- forge cli status ---
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Display configuration, database health, and queue summary",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if client, ok := tryDaemon(ctx); ok {
				health, err := client.Health(ctx)
				if err != nil {
					return err
				}
				books, err := client.ListBooks(ctx, "", "")
				if err != nil {
					return err
				}
				pending, err := client.ListProposals(ctx, store.ProposalPending, "")
				if err != nil {
					return err
				}
				queued, err := client.ListJobs(ctx, store.JobStatusQueued)
				if err != nil {
					return err
				}
				if jsonOut {
					return writeJSONOut(cmd, map[string]any{
						"mode":              "daemon",
						"server":            client.BaseURL(),
						"health":            health,
						"books":             len(books),
						"pending_proposals": len(pending),
						"queued_jobs":       len(queued),
					})
				}
				out := cmd.OutOrStdout()
				if err := writeLine(out, "server: %s (journal_mode=%s, schema=v%d, secrets=%s)",
					client.BaseURL(), health.JournalMode, health.SchemaVersion, health.SecretBackend); err != nil {
					return err
				}
				return writeLine(out, "books=%d pending_proposals=%d queued_jobs=%d", len(books), len(pending), len(queued))
			}

			st, err := app.openStore(ctx)
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			mode, err := st.JournalMode(ctx)
			if err != nil {
				return err
			}
			schemaVer, err := st.SchemaVersion(ctx)
			if err != nil {
				return err
			}
			books, err := st.ListBooks(ctx, store.BookFilter{})
			if err != nil {
				return err
			}
			pendingProposals, err := st.ListProposals(ctx, store.ProposalFilter{Status: store.ProposalPending})
			if err != nil {
				return err
			}
			queuedJobs, err := st.ListJobs(ctx, store.JobFilter{Status: store.JobStatusQueued})
			if err != nil {
				return err
			}

			if jsonOut {
				return writeJSONOut(cmd, map[string]any{
					"mode":              "local",
					"db_path":           st.Path(),
					"journal_mode":      mode,
					"schema_version":    schemaVer,
					"books":             len(books),
					"pending_proposals": len(pendingProposals),
					"queued_jobs":       len(queuedJobs),
				})
			}

			out := cmd.OutOrStdout()
			if err := writeLine(out, "db: %s (journal_mode=%s, schema=v%d)", st.Path(), mode, schemaVer); err != nil {
				return err
			}
			return writeLine(out, "books=%d pending_proposals=%d queued_jobs=%d", len(books), len(pendingProposals), len(queuedJobs))
		},
	}

	// --- forge cli scan ---
	scanCmd := &cobra.Command{
		Use:   "scan",
		Short: "Scan incoming directory for audiobooks and archives",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if client, ok := tryDaemon(ctx); ok {
				job, err := client.TriggerScan(ctx)
				if err != nil {
					return err
				}
				if jsonOut {
					return writeJSONOut(cmd, job)
				}
				return writeLine(cmd.OutOrStdout(), "queued scan job #%d on %s (status=%s)", job.ID, client.BaseURL(), job.Status)
			}

			st, err := app.openStore(ctx)
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			p := pipeline.New(app.cfg, st, app.logger)
			res, err := p.Scan()
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSONOut(cmd, res)
			}
			return writeLine(
				cmd.OutOrStdout(),
				"scan complete: candidates=%d archives=%d skipped_in_progress=%d errors=%d",
				len(res.Candidates),
				len(res.Archives),
				len(res.SkippedInProgress),
				len(res.Errors),
			)
		},
	}

	// --- forge cli review ---
	var (
		reviewStatus string
		approveID    int64
		rejectID     int64
	)
	reviewCmd := &cobra.Command{
		Use:   "review",
		Short: "List, approve, or reject AI metadata proposals",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if approveID > 0 && rejectID > 0 {
				return fmt.Errorf("cannot specify both --approve and --reject")
			}

			if client, ok := tryDaemon(ctx); ok {
				if approveID > 0 {
					op, err := client.ApproveProposal(ctx, approveID, nil)
					if err != nil {
						return err
					}
					if jsonOut {
						return writeJSONOut(cmd, op)
					}
					return writeLine(cmd.OutOrStdout(), "approved proposal #%d (operation_id=%d)", approveID, op.ID)
				}
				if rejectID > 0 {
					if err := client.RejectProposal(ctx, rejectID); err != nil {
						return err
					}
					if jsonOut {
						return writeJSONOut(cmd, map[string]any{"proposal_id": rejectID, "status": store.ProposalRejected})
					}
					return writeLine(cmd.OutOrStdout(), "rejected proposal #%d", rejectID)
				}

				proposals, err := client.ListProposals(ctx, store.ProposalStatus(reviewStatus), "")
				if err != nil {
					return err
				}
				if jsonOut {
					return writeJSONOut(cmd, proposals)
				}
				return printProposalList(cmd, proposals)
			}

			// Local SQLite fallback.
			st, err := app.openStore(ctx)
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			if rejectID > 0 {
				svc := ai.NewService(ai.ServiceOptions{Config: app.cfg, Store: st, Logger: app.logger})
				if err := svc.RejectProposal(ctx, rejectID); err != nil {
					return err
				}
				if jsonOut {
					return writeJSONOut(cmd, map[string]any{"proposal_id": rejectID, "status": store.ProposalRejected})
				}
				return writeLine(cmd.OutOrStdout(), "rejected proposal #%d", rejectID)
			}
			if approveID > 0 {
				return fmt.Errorf("approving proposals requires a running daemon (`forge serve`) or explicit server via --server")
			}

			proposals, err := st.ListProposals(ctx, store.ProposalFilter{Status: store.ProposalStatus(reviewStatus)})
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSONOut(cmd, proposals)
			}
			return printProposalList(cmd, proposals)
		},
	}
	reviewCmd.Flags().StringVar(&reviewStatus, "status", "pending", "filter proposals by status (pending, auto_applied, approved, rejected, reverted, or empty for all)")
	reviewCmd.Flags().Int64Var(&approveID, "approve", 0, "approve and apply proposal by ID")
	reviewCmd.Flags().Int64Var(&rejectID, "reject", 0, "reject proposal by ID")

	// --- forge cli revert ---
	revertCmd := &cobra.Command{
		Use:   "revert <operation-id>",
		Short: "Revert a recorded operation by ID",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			opID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || opID <= 0 {
				return fmt.Errorf("invalid operation id %q: must be a positive integer", args[0])
			}

			if client, ok := tryDaemon(ctx); ok {
				revertOp, err := client.RevertOperation(ctx, opID)
				if err != nil {
					return err
				}
				if jsonOut {
					return writeJSONOut(cmd, revertOp)
				}
				return writeLine(cmd.OutOrStdout(), "reverted operation %d via %s (audit_id=%d forge_id=%s)", opID, client.BaseURL(), revertOp.ID, revertOp.ForgeID)
			}

			st, err := app.openStore(ctx)
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			p := pipeline.New(app.cfg, st, app.logger)
			revertOp, err := p.RevertOperation(ctx, opID)
			if err != nil {
				return err
			}
			if jsonOut {
				return writeJSONOut(cmd, revertOp)
			}
			return writeLine(cmd.OutOrStdout(), "reverted operation %d (audit_id=%d forge_id=%s)", opID, revertOp.ID, revertOp.ForgeID)
		},
	}

	cliCmd.AddCommand(statusCmd, scanCmd, reviewCmd, revertCmd)
	return cliCmd
}

func printProposalList(cmd *cobra.Command, proposals []store.AIProposal) error {
	if len(proposals) == 0 {
		return writeLine(cmd.OutOrStdout(), "no proposals found")
	}
	for _, p := range proposals {
		shortID := identity.ShortID(p.ForgeID)
		if err := writeLine(
			cmd.OutOrStdout(),
			"#%-4d %-12s %3.0f%%  %-9s  %s/%s  %s",
			p.ID,
			p.Status,
			p.Confidence*100,
			shortID,
			p.Provider,
			p.Model,
			p.DiffSummary,
		); err != nil {
			return err
		}
	}
	return nil
}
