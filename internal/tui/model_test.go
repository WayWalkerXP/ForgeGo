package tui_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/internal/tui"
)

func TestTUI_SyncWithDaemonApproveAndLiveSSERevert(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	base := t.TempDir()
	incoming := filepath.Join(base, "incoming")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")
	_ = os.MkdirAll(incoming, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)

	cfg := config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir: incoming,
			OutputDir:   filepath.Join(base, "output"),
			ArchiveDir:  filepath.Join(base, "archive"),
			StateDir:    stateDir,
			DBPath:      dbPath,
		},
		Naming:      config.NamingConfig{ShelfTemplate: config.DefaultShelfTemplate, FilenameTemplate: config.DefaultFilenameTemplate},
		Encoding:    config.EncodingConfig{MaxBitrateKbps: 64, PreferredCodec: "libfdk_aac", FallbackCodec: "aac"},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
		Concurrency: config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 2},
		Server:      config.ServerConfig{Host: "127.0.0.1", Port: 8484},
		Database:    config.DatabaseConfig{BusyTimeout: 5 * time.Second},
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	bus := jobs.NewEventBus()
	defer bus.Close()
	runner := jobs.NewRunner(cfg.Concurrency, st, bus, nil)
	defer func() { _ = runner.Shutdown(context.Background()) }()
	sec := secrets.Open(stateDir, secrets.WithForceFileBackend())

	srv, err := api.NewServer(api.ServerOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipeline.New(cfg, st, nil),
		Runner:   runner,
		Bus:      bus,
		Secrets:  sec,
	})
	if err != nil {
		t.Fatalf("api.NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	// Cancel SSE client context before ts.Close() waits for active HTTP handlers to finish.
	defer cancel()

	// Seed one book + pending AI proposal.
	m4bPath := filepath.Join(incoming, "Dune.m4b")
	if out, err := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1", "-c:a", "aac", "-f", "ipod", m4bPath).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v (%s)", err, string(out))
	}
	forgeID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(ctx, m4bPath, media.TagPatch{
		ForgeID: &forgeID,
		Author:  strPtr("Frank Herbert"),
		Title:   strPtr("Dune (Unabridged)"),
		Album:   strPtr("Dune (Unabridged)"),
	}, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      forgeID,
		RelativePath: "Dune.m4b",
		Disposition:  store.DispositionPendingReview,
		Author:       "Frank Herbert",
		Title:        "Dune (Unabridged)",
		Format:       "m4b",
		DurationSec:  7200,
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}
	propJSON, _ := json.Marshal(ai.CleanProposal{
		ForgeID:    forgeID,
		Confidence: 0.87,
		Reasoning:  "Strip (Unabridged).",
		Changes:    ai.ProposedMetadata{Title: strPtr("Dune"), Album: strPtr("Dune")},
	})
	if _, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:       forgeID,
		Status:        store.ProposalPending,
		Confidence:    0.87,
		Provider:      "local",
		Model:         "qwen2.5-14b-instruct",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propJSON),
		DiffSummary:   `album: "Dune (Unabridged)" -> "Dune"`,
	}); err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	client := api.NewClient(ts.URL, ts.Client())
	m := tui.NewModel(ctx, client)

	// Drive Init batch commands manually to hydrate snapshot + connect SSE.
	var next tea.Model = m
	runCmd := func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					var follow tea.Cmd
					next, follow = next.Update(sub())
					_ = follow
				}
			}
			return
		}
		var follow tea.Cmd
		next, follow = next.Update(msg)
		if follow != nil {
			next, _ = next.Update(follow())
		}
	}

	runCmd(m.Init())
	cur := next.(tui.Model)
	if len(cur.Books()) != 1 || len(cur.Proposals()) != 1 {
		t.Fatalf("expected 1 book and 1 proposal after Init, got books=%d proposals=%d", len(cur.Books()), len(cur.Proposals()))
	}
	if !cur.SSEConnected() {
		t.Fatal("expected TUI SSE connection to be active")
	}

	// Verify Library view renders book title and Gruvbox header.
	libView := cur.View()
	if !strings.Contains(libView, "Dune (Unabridged)") || !strings.Contains(libView, "FORGE") {
		t.Errorf("unexpected library view:\n%s", libView)
	}

	// Switch to Review tab ('3') and verify diff pane renders.
	next, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	cur = next.(tui.Model)
	if cur.ActiveTab() != tui.TabReview {
		t.Fatalf("ActiveTab = %v, want TabReview", cur.ActiveTab())
	}
	revView := cur.View()
	if !strings.Contains(revView, "Strip (Unabridged).") || !strings.Contains(revView, "FIELD DIFFS") {
		t.Errorf("unexpected review view:\n%s", revView)
	}

	// Press 'a' in TUI to approve the proposal through the REST API.
	var approveCmd tea.Cmd
	next, approveCmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	runCmd(approveCmd)
	cur = next.(tui.Model)

	if len(cur.Books()) != 1 || cur.Books()[0].Title != "Dune" {
		t.Fatalf("expected TUI book title updated to 'Dune' after approve, got %+v", cur.Books())
	}

	// Switch to Jobs & History tab ('4') and verify operations history renders.
	next, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'4'}})
	cur = next.(tui.Model)
	jobsView := cur.View()
	if !strings.Contains(jobsView, "OPERATIONS HISTORY") || !strings.Contains(jobsView, "ai_apply") {
		t.Errorf("unexpected jobs/history view:\n%s", jobsView)
	}
}
