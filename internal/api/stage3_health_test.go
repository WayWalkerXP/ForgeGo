package api_test

import (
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

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupStage3TestServer(t *testing.T) (*api.Server, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		LogLevel: "error",
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			ArchiveDir:  archDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Safety: config.SafetyConfig{
			SafeTagWrites: true,
		},
	}

	bus := jobs.NewEventBus()
	runner := jobs.NewRunner(config.ConcurrencyConfig{
		FFmpegWorkers: 1,
		IOWorkers:     1,
		AIWorkers:     1,
	}, st, bus, nil)
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runner.Shutdown(stopCtx)
	})

	srv, err := api.NewServer(api.ServerOptions{
		Config: cfg,
		Store:  st,
		Runner: runner,
		Bus:    bus,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, st, libDir
}

func TestStage3A_HealthLensAndReadOnlyIssueEndpoints(t *testing.T) {
	t.Parallel()
	srv, st, _ := setupStage3TestServer(t)
	ctx := context.Background()

	bFalse := false
	bTrue := true
	zZero := 0
	one := 1
	ch10 := 10
	yr1965 := 1965

	id1, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      id1,
		Disposition:  store.DispositionShelved,
		Author:       "J. R. R. Tolkien",
		Title:        "The Hobbit",
		Format:       "m4b",
		HasCover:     &bFalse,
		ChapterCount: &zZero,
		TrackCount:   &one,
		RelativePath: "Drifted/The Hobbit.m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// Second completely healthy book so All Issues matches 1 of 2 shelved books.
	id2, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      id2,
		Disposition:  store.DispositionShelved,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Series:       "Dune",
		SeriesIndex:  "1",
		Narrator:     "Scott Brick",
		Year:         &yr1965,
		AudibleASIN:  "B002V1OF70",
		Format:       "m4b",
		HasCover:     &bTrue,
		ChapterCount: &ch10,
		TrackCount:   &one,
		RelativePath: "Frank Herbert/Dune/01 - Dune/Dune (1965) [B002V1OF70].m4b",
	}); err != nil {
		t.Fatalf("CreateBook healthy: %v", err)
	}

	// 1. GET /library?lens=health (All Issues default) renders split chips, filtered pager text,
	// per-row reason badges (including drift), and keeps #mini-player outside </main>.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/library?lens=health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=health status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`data-active-lens="health"`,
		`Audit Issues`,
		`Normalize Entities`,
		`Missing Cover`,
		`Non-M4B / Multi-file`,
		`Unchaptered M4B`,
		`Missing Narrator`,
		`Missing Series`,
		`Sparse Metadata`,
		`Path Drift`,
		`Showing 1 of 2 books`,
		`The Hobbit`,
		`>no cover</span>`,
		`>0 ch</span>`,
		`>no narrator</span>`,
		`>no series</span>`,
		`>no asin</span>`,
		`>no year</span>`,
		`class="badge badge-pending" title="Stored: Drifted/The Hobbit.m4b`,
		`id="health-unprobed-banner"`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /library?lens=health missing %q", want)
		}
	}
	if strings.Index(html, `</main>`) > strings.Index(html, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player strictly outside </main>")
	}

	// 2. HTMX table endpoint returns rows + OOB pager + OOB refreshed filter chips + OOB unprobed banner.
	tblRec := httptest.NewRecorder()
	srv.ServeHTTP(tblRec, httptest.NewRequest(http.MethodGet, "/ui/library/health/table?issue=missing_cover", nil))
	if tblRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/library/health/table status = %d, want 200", tblRec.Code)
	}
	tblHTML := tblRec.Body.String()
	if !strings.Contains(tblHTML, `The Hobbit`) || !strings.Contains(tblHTML, `id="health-filter-chips"`) || !strings.Contains(tblHTML, `id="health-unprobed-banner"`) {
		t.Errorf("health table fragment missing row, OOB chips, or OOB unprobed banner")
	}

	// 3. REST JSON API GET /api/library/health?issue=path_drift returns summary + books.
	apiRec := httptest.NewRecorder()
	srv.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/library/health?issue=path_drift", nil))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/health status = %d, want 200 (body=%s)", apiRec.Code, apiRec.Body.String())
	}
	var healthResp struct {
		Summary struct {
			TotalShelved    int `json:"total_shelved"`
			MissingCover    int `json:"missing_cover"`
			UnchapteredM4B  int `json:"unchaptered_m4b"`
			MissingNarrator int `json:"missing_narrator"`
			MissingSeries   int `json:"missing_series"`
			SparseMetadata  int `json:"sparse_metadata"`
			PathDrift       int `json:"path_drift"`
		} `json:"summary"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &healthResp); err != nil {
		t.Fatalf("decode /api/library/health: %v", err)
	}
	if healthResp.Summary.TotalShelved != 2 || healthResp.Summary.MissingCover != 1 || healthResp.Summary.UnchapteredM4B != 1 || healthResp.Summary.MissingSeries != 1 || healthResp.Summary.SparseMetadata != 1 || healthResp.Summary.PathDrift != 1 || healthResp.Count != 1 {
		t.Fatalf("unexpected /api/library/health response: %+v", healthResp)
	}
}

func TestStage3B_NormalizeUIAndBackgroundJobExecution(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	srv, st, libDir := setupStage3TestServer(t)
	ctx := context.Background()

	// Seed a real shelved M4B with variant author spelling.
	srcRel := "J. R. R. Tolkien/The Silmarillion/The Silmarillion.m4b"
	srcFull := filepath.Join(libDir, filepath.FromSlash(srcRel))
	if err := os.MkdirAll(filepath.Dir(srcFull), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("ffmpeg", "-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1",
		"-c:a", "aac", "-b:a", "64k",
		"-metadata", "artist=J. R. R. Tolkien",
		"-metadata", "album=The Silmarillion",
		"-f", "ipod", srcFull,
	).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v (%s)", err, string(out))
	}

	bookID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionShelved,
		Author:       "J. R. R. Tolkien",
		Title:        "The Silmarillion",
		Narrator:     "Martin Shaw",
		Format:       "m4b",
		RelativePath: srcRel,
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// 1. Render Normalize Entities sub-view via HTMX lens endpoint.
	normRec := httptest.NewRecorder()
	srv.ServeHTTP(normRec, httptest.NewRequest(http.MethodGet, "/ui/library/lens?lens=health&view=normalize&kind=author", nil))
	if normRec.Code != http.StatusOK {
		t.Fatalf("GET normalize lens status = %d, want 200", normRec.Code)
	}
	normHTML := normRec.Body.String()
	for _, want := range []string{`Authors`, `Series`, `Narrators`, `J. R. R. Tolkien`, `id="normalize-preview-box"`} {
		if !strings.Contains(normHTML, want) {
			t.Errorf("normalize sub-view missing %q", want)
		}
	}

	// 2. HTMX preview endpoint shows exact affected count and target path.
	form := url.Values{
		"kind":    {"author"},
		"sources": {"J. R. R. Tolkien"},
		"target":  {"J.R.R. Tolkien"},
	}
	prevReq := httptest.NewRequest(http.MethodPost, "/ui/library/health/normalize/preview", strings.NewReader(form.Encode()))
	prevReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	prevRec := httptest.NewRecorder()
	srv.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("POST normalize preview status = %d, want 200", prevRec.Code)
	}
	prevHTML := prevRec.Body.String()
	if !strings.Contains(prevHTML, `1`) || !strings.Contains(prevHTML, `J.R.R. Tolkien/The Silmarillion/The Silmarillion.m4b`) {
		t.Errorf("preview HTML missing affected count or canonical path:\n%s", prevHTML)
	}

	// 3. REST JSON POST /api/library/normalize submits background library_batch_normalize job.
	payload := `{"kind":"author","sources":["J. R. R. Tolkien"],"target":"J.R.R. Tolkien"}`
	jobReq := httptest.NewRequest(http.MethodPost, "/api/library/normalize", bytes.NewBufferString(payload))
	jobReq.Header.Set("Content-Type", "application/json")
	jobRec := httptest.NewRecorder()
	srv.ServeHTTP(jobRec, jobReq)
	if jobRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/library/normalize status = %d, want 202 (body=%s)", jobRec.Code, jobRec.Body.String())
	}
	var enqueueResp struct {
		Job struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"job"`
		AffectedCount int `json:"affected_count"`
	}
	if err := json.Unmarshal(jobRec.Body.Bytes(), &enqueueResp); err != nil {
		t.Fatalf("decode enqueue response: %v", err)
	}
	if enqueueResp.Job.Type != string(store.JobTypeLibraryBatchNormalize) || enqueueResp.AffectedCount != 1 {
		t.Fatalf("unexpected enqueue response: %+v", enqueueResp)
	}

	// Poll SQLite job status until background worker completes (bounded 10s timeout).
	deadline := time.Now().Add(10 * time.Second)
	var finalJob store.Job
	for time.Now().Before(deadline) {
		j, err := st.GetJob(ctx, enqueueResp.Job.ID)
		if err == nil && (j.Status == store.JobStatusDone || j.Status == store.JobStatusFailed) {
			finalJob = j
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalJob.Status != store.JobStatusDone {
		errMsg := ""
		if finalJob.Error != nil {
			errMsg = *finalJob.Error
		}
		t.Fatalf("batch normalize job status = %q (err=%q), want done", finalJob.Status, errMsg)
	}

	// Verify disk move, tag write, SQLite row, and operations log.
	wantRel := "J.R.R. Tolkien/The Silmarillion/The Silmarillion.m4b"
	wantFull := filepath.Join(libDir, filepath.FromSlash(wantRel))
	if _, err := os.Stat(wantFull); err != nil {
		t.Fatalf("expected moved file at %s: %v", wantFull, err)
	}
	tags, err := media.ReadTags(ctx, wantFull)
	if err != nil || tags.Author != "J.R.R. Tolkien" {
		t.Errorf("ReadTags = (%q, %v), want author J.R.R. Tolkien", tags.Author, err)
	}
	book, err := st.GetBook(ctx, bookID)
	if err != nil || book.Author != "J.R.R. Tolkien" || book.RelativePath != wantRel {
		t.Errorf("updated SQLite book = (%q, %q, %v)", book.Author, book.RelativePath, err)
	}
	ops, err := st.ListOperationsByBook(ctx, bookID, 5)
	if err != nil || len(ops) != 1 || ops[0].Operation != store.OperationNormalize {
		t.Errorf("expected OperationNormalize logged, got %+v (err=%v)", ops, err)
	}
}
