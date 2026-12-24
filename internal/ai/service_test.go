package ai_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

type stubProvider struct {
	name  string
	model string
	fn    func(ctx context.Context, req ai.CleanRequest) (ai.CleanProposal, error)
}

func (s *stubProvider) Name() string  { return s.name }
func (s *stubProvider) Model() string { return s.model }
func (s *stubProvider) ListModels(context.Context) ([]ai.ModelInfo, error) {
	return []ai.ModelInfo{{ID: s.model}}, nil
}
func (s *stubProvider) Propose(ctx context.Context, req ai.CleanRequest) (ai.CleanProposal, error) {
	return s.fn(ctx, req)
}

func makeSampleM4B(t *testing.T, dir, name string, tags media.TagPatch) (string, string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	p := filepath.Join(dir, name)
	cmd := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1", "-c:a", "aac", "-f", "ipod", p)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg making %s: %v (%s)", name, err, string(out))
	}
	id, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	tags.ForgeID = &id
	if _, _, err := media.WriteTags(context.Background(), p, tags, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
	return p, id
}

func TestService_AutoApplyRevertAndLowConfidenceReview(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	dbPath := filepath.Join(base, "forge.sqlite3")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir: filepath.Join(base, "incoming"),
			OutputDir:   filepath.Join(base, "output"),
			ArchiveDir:  filepath.Join(base, "archive"),
			StateDir:    base,
			DBPath:      dbPath,
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Encoding:    config.EncodingConfig{MaxBitrateKbps: 64, PreferredCodec: "libfdk_aac", FallbackCodec: "aac"},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
		Concurrency: config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 2},
		Server:      config.ServerConfig{Host: "127.0.0.1", Port: 8484},
		Database:    config.DatabaseConfig{BusyTimeout: 5 * time.Second},
		Audible:     config.AudibleConfig{Enabled: true, Region: audible.RegionUS},
		AI: config.AIConfig{
			Enabled:            true,
			ActiveProvider:     config.ProviderLocal,
			AutoApplyThreshold: 0.90,
			RequestTimeout:     30 * time.Second,
			MaxRetries:         1,
		},
	}

	_ = os.MkdirAll(cfg.Paths.IncomingDir, 0o755)
	pipe := pipeline.New(cfg, st, nil)
	bus := jobs.NewEventBus()
	defer bus.Close()

	strPtr := func(s string) *string { return &s }

	// Case 1: High-confidence (>= 0.90) proposal auto-applies, logs source="ai", and is cleanly revertible.
	highPath, highID := makeSampleM4B(t, cfg.Paths.IncomingDir, "The Rise of the Mech Smith Book 1.m4b", media.TagPatch{
		Author: strPtr("Matthew Kent"),
		Title:  strPtr("The Rise of the Mech Smith (Unabridged)"),
		Album:  strPtr("The Rise of the Mech Smith (Unabridged)"),
	})
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      highID,
		RelativePath: filepath.Base(highPath),
		Disposition:  store.DispositionIncoming,
		Author:       "Matthew Kent",
		Title:        "The Rise of the Mech Smith (Unabridged)",
	}); err != nil {
		t.Fatalf("CreateBook high: %v", err)
	}

	var attempts atomic.Int32
	primary := &stubProvider{
		name:  config.ProviderLocal,
		model: "qwen2.5-14b-instruct",
		fn: func(_ context.Context, req ai.CleanRequest) (ai.CleanProposal, error) {
			// Simulate one invalid response on first try to verify repair retry!
			if attempts.Add(1) == 1 {
				return ai.CleanProposal{}, ai.ErrInvalidProposal
			}
			if req.RepairContext == "" {
				return ai.CleanProposal{}, errors.New("expected RepairContext on retry attempt")
			}
			return ai.CleanProposal{
				ForgeID:       req.ForgeID,
				Confidence:    0.95,
				Reasoning:     "Removed (Unabridged) marketing suffix.",
				Provider:      config.ProviderLocal,
				Model:         "qwen2.5-14b-instruct",
				PromptVersion: req.PromptVersion,
				Changes: ai.ProposedMetadata{
					Title:       strPtr("The Rise of the Mech Smith"),
					Album:       strPtr("The Rise of the Mech Smith"),
					Series:      strPtr("The Rise of the Mech Smith"),
					SeriesIndex: strPtr("1"),
				},
			}, nil
		},
	}

	svc := ai.NewService(ai.ServiceOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipe,
		Bus:      bus,
		Primary:  primary,
	})

	highRes, err := svc.CleanBook(ctx, ai.CleanBookInput{
		ForgeID:     highID,
		FilePath:    highPath,
		SkipAudible: true,
	})
	if err != nil {
		t.Fatalf("CleanBook high confidence: %v", err)
	}
	if !highRes.AutoApplied || highRes.OperationID == 0 {
		t.Fatalf("expected AutoApplied with operation ID, got %+v", highRes)
	}
	if highRes.Proposal.Status != store.ProposalAutoApplied {
		t.Errorf("proposal status = %q, want auto_applied", highRes.Proposal.Status)
	}
	if attempts.Load() != 2 {
		t.Errorf("expected 2 attempts (initial invalid + repair retry), got %d", attempts.Load())
	}

	// Verify tags on disk and operations_log source="ai".
	afterTags, err := media.ReadTags(ctx, highPath)
	if err != nil {
		t.Fatalf("ReadTags after auto-apply: %v", err)
	}
	if afterTags.Album != "The Rise of the Mech Smith" || afterTags.SeriesIndex != "1" {
		t.Errorf("tags not updated on disk: %+v", afterTags)
	}
	op, err := st.GetOperation(ctx, highRes.OperationID)
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if op.Source != store.SourceAI || op.Operation != store.OperationAIApply || op.ModelName != "qwen2.5-14b-instruct" {
		t.Errorf("unexpected operation log: %+v", op)
	}

	// Revert the auto-applied proposal and confirm disk tags & proposal status roll back cleanly.
	if _, err := svc.RevertProposal(ctx, highRes.Proposal.ID, highRes.OperationID); err != nil {
		t.Fatalf("RevertProposal: %v", err)
	}
	revertedTags, err := media.ReadTags(ctx, highPath)
	if err != nil {
		t.Fatalf("ReadTags after revert: %v", err)
	}
	if revertedTags.Album != "The Rise of the Mech Smith (Unabridged)" {
		t.Errorf("Album after revert = %q, want original", revertedTags.Album)
	}
	revertedProp, err := st.GetProposal(ctx, highRes.Proposal.ID)
	if err != nil {
		t.Fatalf("GetProposal after revert: %v", err)
	}
	if revertedProp.Status != store.ProposalReverted {
		t.Errorf("proposal status after revert = %q, want reverted", revertedProp.Status)
	}

	// Case 2: Low-confidence (< 0.90) proposal lands in pending_review and does NOT modify disk tags.
	lowPath, lowID := makeSampleM4B(t, cfg.Paths.IncomingDir, "Book 1 - Empire in Black and Gold.m4b", media.TagPatch{
		Title: strPtr("Audiobook"),
	})
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      lowID,
		RelativePath: filepath.Base(lowPath),
		Disposition:  store.DispositionIncoming,
		Title:        "Audiobook",
	}); err != nil {
		t.Fatalf("CreateBook low: %v", err)
	}

	lowSvc := ai.NewService(ai.ServiceOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipe,
		Bus:      bus,
		Primary: &stubProvider{
			name:  config.ProviderGemini,
			model: "gemini-2.5-flash",
			fn: func(_ context.Context, req ai.CleanRequest) (ai.CleanProposal, error) {
				return ai.CleanProposal{
					ForgeID:       req.ForgeID,
					Confidence:    0.72,
					Reasoning:     "Inferred title from filename only; author uncertain.",
					Provider:      config.ProviderGemini,
					Model:         "gemini-2.5-flash",
					PromptVersion: req.PromptVersion,
					Changes: ai.ProposedMetadata{
						Title:       strPtr("Empire in Black and Gold"),
						Album:       strPtr("Empire in Black and Gold"),
						SeriesIndex: strPtr("1"),
					},
				}, nil
			},
		},
	})

	lowRes, err := lowSvc.CleanBook(ctx, ai.CleanBookInput{
		ForgeID:     lowID,
		FilePath:    lowPath,
		SkipAudible: true,
	})
	if err != nil {
		t.Fatalf("CleanBook low confidence: %v", err)
	}
	if lowRes.AutoApplied || lowRes.Proposal.Status != store.ProposalPending {
		t.Fatalf("expected pending non-applied proposal, got %+v", lowRes)
	}
	lowBook, err := st.GetBook(ctx, lowID)
	if err != nil {
		t.Fatalf("GetBook low: %v", err)
	}
	if lowBook.Disposition != store.DispositionIncoming {
		t.Errorf("lowBook.Disposition = %q, want incoming (pending proposals track review without changing tab)", lowBook.Disposition)
	}
	untouchedTags, err := media.ReadTags(ctx, lowPath)
	if err != nil {
		t.Fatalf("ReadTags untouched: %v", err)
	}
	if untouchedTags.Title != "Audiobook" {
		t.Errorf("low-confidence proposal modified disk tags prematurely: %+v", untouchedTags)
	}

	// Approving the pending proposal applies the tags and marks it approved.
	if _, err := lowSvc.ApproveProposal(ctx, lowRes.Proposal.ID, lowPath); err != nil {
		t.Fatalf("ApproveProposal: %v", err)
	}
	approvedTags, err := media.ReadTags(ctx, lowPath)
	if err != nil {
		t.Fatalf("ReadTags after approve: %v", err)
	}
	if approvedTags.Album != "Empire in Black and Gold" {
		t.Errorf("Album after approve = %q, want Empire in Black and Gold", approvedTags.Album)
	}
}
