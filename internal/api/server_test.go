package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
)

type testFixture struct {
	srv      *api.Server
	store    *store.Store
	bus      *jobs.EventBus
	runner   *jobs.Runner
	secrets  *secrets.Store
	cfg      config.Config
	incoming string
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()

	ctx := context.Background()
	base := t.TempDir()
	incoming := filepath.Join(base, "incoming")
	output := filepath.Join(base, "output")
	archive := filepath.Join(base, "archive")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")
	for _, d := range []string{incoming, output, archive, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	cfg := config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir: incoming,
			OutputDir:   output,
			ArchiveDir:  archive,
			StateDir:    stateDir,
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
		Audible:     config.AudibleConfig{Enabled: false, Region: "us"},
		AI:          config.AIConfig{ActiveProvider: config.ProviderLocal, AutoApplyThreshold: 0.90, RequestTimeout: 10 * time.Second},
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	bus := jobs.NewEventBus()
	runner := jobs.NewRunner(cfg.Concurrency, st, bus, nil)
	sec := secrets.Open(stateDir, secrets.WithForceFileBackend())
	pipe := pipeline.New(cfg, st, nil)

	srv, err := api.NewServer(api.ServerOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipe,
		Runner:   runner,
		Bus:      bus,
		Secrets:  sec,
	})
	if err != nil {
		t.Fatalf("api.NewServer: %v", err)
	}

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = runner.Shutdown(shutdownCtx)
		bus.Close()
		_ = st.Close()
	})

	return &testFixture{
		srv:      srv,
		store:    st,
		bus:      bus,
		runner:   runner,
		secrets:  sec,
		cfg:      cfg,
		incoming: incoming,
	}
}

func makeFixtureM4B(t *testing.T, dir, name string) (string, string) {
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
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(context.Background(), p, media.TagPatch{
		ForgeID: &id,
		Author:  strPtr("Frank Herbert"),
		Title:   strPtr("Dune (Unabridged)"),
		Album:   strPtr("Dune (Unabridged)"),
	}, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
	return p, id
}

func TestServer_EmbeddedAssetsAndGruvboxPages(t *testing.T) {
	t.Parallel()
	fx := newTestFixture(t)

	for _, path := range []string{
		"/static/htmx.min.js",
		"/static/sse.js",
		"/static/style.css",
		"/static/app.js",
		"/",
		"/review",
		"/jobs",
		"/settings",
		"/api/health",
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			fx.srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200 (body=%s)", path, rec.Code, rec.Body.String())
			}
			if rec.Body.Len() == 0 {
				t.Fatalf("GET %s returned empty body", path)
			}
		})
	}
}

func TestServer_BooksProposalsApproveAndRevertAPI(t *testing.T) {
	t.Parallel()
	fx := newTestFixture(t)
	ctx := context.Background()

	m4bPath, forgeID := makeFixtureM4B(t, fx.incoming, "Dune.m4b")
	_, err := fx.store.CreateBook(ctx, store.Book{
		ForgeID:      forgeID,
		RelativePath: filepath.Base(m4bPath),
		Disposition:  store.DispositionPendingReview,
		Author:       "Frank Herbert",
		Title:        "Dune (Unabridged)",
		Format:       "m4b",
		DurationSec:  3600,
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	strPtr := func(s string) *string { return &s }
	propPayload, _ := json.Marshal(ai.CleanProposal{
		ForgeID:    forgeID,
		Confidence: 0.85,
		Reasoning:  "Removed (Unabridged) suffix.",
		Changes: ai.ProposedMetadata{
			Title: strPtr("Dune"),
			Album: strPtr("Dune"),
		},
	})
	prop, err := fx.store.CreateProposal(ctx, store.AIProposal{
		ForgeID:       forgeID,
		Status:        store.ProposalPending,
		Confidence:    0.85,
		Provider:      "local",
		Model:         "qwen2.5-14b-instruct",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propPayload),
		DiffSummary:   `album: "Dune (Unabridged)" -> "Dune"`,
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	// Filter books via REST API.
	rec := httptest.NewRecorder()
	fx.srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/books?q=Herbert", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), forgeID) {
		t.Fatalf("GET /api/books?q=Herbert status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Approve proposal via REST API -> writes clean tags to disk + records operations_log.
	recApprove := httptest.NewRecorder()
	fx.srv.ServeHTTP(recApprove, httptest.NewRequest(http.MethodPost, "/api/proposals/1/approve", nil))
	if recApprove.Code != http.StatusOK {
		t.Fatalf("POST /api/proposals/1/approve status=%d body=%s", recApprove.Code, recApprove.Body.String())
	}
	var approveResp struct {
		Operation store.Operation `json:"operation"`
	}
	if err := json.Unmarshal(recApprove.Body.Bytes(), &approveResp); err != nil {
		t.Fatalf("decode approveResp: %v", err)
	}
	if approveResp.Operation.ID <= 0 {
		t.Fatalf("expected non-zero operation id, got %+v", approveResp)
	}

	tagsAfter, err := media.ReadTags(ctx, m4bPath)
	if err != nil {
		t.Fatalf("ReadTags after approve: %v", err)
	}
	if tagsAfter.Album != "Dune" {
		t.Errorf("Album after approve = %q, want Dune", tagsAfter.Album)
	}

	// Revert the applied operation via REST API -> restores original tags on disk!
	recRevert := httptest.NewRecorder()
	fx.srv.ServeHTTP(recRevert, httptest.NewRequest(http.MethodPost, "/api/operations/"+jsonNumber(approveResp.Operation.ID)+"/revert", nil))
	if recRevert.Code != http.StatusOK {
		t.Fatalf("POST /api/operations/revert status=%d body=%s", recRevert.Code, recRevert.Body.String())
	}

	tagsReverted, err := media.ReadTags(ctx, m4bPath)
	if err != nil {
		t.Fatalf("ReadTags after revert: %v", err)
	}
	if tagsReverted.Album != "Dune (Unabridged)" {
		t.Errorf("Album after revert = %q, want Dune (Unabridged)", tagsReverted.Album)
	}

	// Verify proposal detail HTMX fragment renders cleanly.
	recUI := httptest.NewRecorder()
	fx.srv.ServeHTTP(recUI, httptest.NewRequest(http.MethodGet, "/ui/proposals/"+jsonNumber(prop.ID), nil))
	if recUI.Code != http.StatusOK || !strings.Contains(recUI.Body.String(), "Removed (Unabridged) suffix.") {
		t.Fatalf("GET /ui/proposals/%d status=%d", prop.ID, recUI.Code)
	}
}

func TestServer_SettingsSecretsAndLiveModelPicker(t *testing.T) {
	t.Parallel()
	fx := newTestFixture(t)

	// Mock local OpenAI-compatible /v1/models server.
	var gotBearer string
	mockAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBearer = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5-14b-instruct","owned_by":"local"},{"id":"gemma3:27b","owned_by":"local"}]}`))
	}))
	defer mockAI.Close()

	// Save settings with secret API key via PUT /api/settings.
	payload := `{"enabled":true,"active_provider":"local","auto_apply_threshold":0.92,"local_base_url":"` + mockAI.URL + `/v1","local_model":"qwen2.5-14b-instruct","local_api_key":"secret-local-999"}`
	recPut := httptest.NewRecorder()
	fx.srv.ServeHTTP(recPut, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(payload)))
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings status=%d body=%s", recPut.Code, recPut.Body.String())
	}

	// GET /api/settings must indicate local_api_key_set=true and NEVER leak the raw secret!
	recGet := httptest.NewRecorder()
	fx.srv.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status=%d", recGet.Code)
	}
	if strings.Contains(recGet.Body.String(), "secret-local-999") {
		t.Fatal("GET /api/settings leaked raw API key")
	}
	var gotSettings api.SettingsResponse
	if err := json.Unmarshal(recGet.Body.Bytes(), &gotSettings); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if !gotSettings.LocalAPIKeySet || !gotSettings.Enabled || gotSettings.LocalModel != "qwen2.5-14b-instruct" {
		t.Fatalf("unexpected settings: %+v", gotSettings)
	}

	// Fetch models via HTMX endpoint without re-sending API key (uses saved secret!).
	form := url.Values{}
	form.Set("local_base_url", mockAI.URL+"/v1")
	form.Set("local_model", "qwen2.5-14b-instruct")
	reqModels := httptest.NewRequest(http.MethodPost, "/ui/settings/models?provider=local", strings.NewReader(form.Encode()))
	reqModels.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recModels := httptest.NewRecorder()
	fx.srv.ServeHTTP(recModels, reqModels)
	if recModels.Code != http.StatusOK {
		t.Fatalf("POST /ui/settings/models status=%d", recModels.Code)
	}
	if gotBearer != "Bearer secret-local-999" {
		t.Errorf("Authorization sent to models endpoint = %q, want Bearer secret-local-999", gotBearer)
	}
	if !strings.Contains(recModels.Body.String(), `value="qwen2.5-14b-instruct" selected`) || !strings.Contains(recModels.Body.String(), `value="gemma3:27b"`) {
		t.Errorf("unexpected model <option> HTML: %s", recModels.Body.String())
	}
}

func TestServer_SSELiveEventStream(t *testing.T) {
	t.Parallel()
	fx := newTestFixture(t)

	ts := httptest.NewServer(fx.srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	reader := bufio.NewReader(resp.Body)
	// Read initial ": connected" line.
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("initial SSE line = %q (err=%v), want : connected", line, err)
	}

	// Publish a job.progress event and confirm it streams immediately.
	fx.bus.Publish(jobs.Event{
		Type:  jobs.EventJobProgress,
		JobID: 77,
		Payload: map[string]any{
			"progress_pct": 65.0,
		},
	})

	var received bytes.Buffer
	for range 8 {
		l, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("reading SSE stream: %v (received=%s)", err, received.String())
		}
		received.WriteString(l)
		if strings.Contains(received.String(), `"progress_pct":65`) {
			break
		}
	}
	got := received.String()
	if !strings.Contains(got, "event: job.progress") || !strings.Contains(got, `"job_id":77`) {
		t.Fatalf("unexpected SSE payload:\n%s", got)
	}
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
