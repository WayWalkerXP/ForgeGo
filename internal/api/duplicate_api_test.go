package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestAPI_MetadataEditFlagsDuplicateBlocksReadyAndRendersModal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	incoming := filepath.Join(base, "incoming")
	output := filepath.Join(base, "output")
	archive := filepath.Join(base, "archive")
	library := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")
	for _, d := range []string{incoming, output, archive, library, stateDir} {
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
			LibraryDir:  library,
			StateDir:    stateDir,
			DBPath:      dbPath,
		},
		Naming:      config.NamingConfig{ShelfTemplate: config.DefaultShelfTemplate, FilenameTemplate: config.DefaultFilenameTemplate},
		Encoding:    config.EncodingConfig{MaxBitrateKbps: 64, PreferredCodec: "aac", FallbackCodec: "aac"},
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
		_ = st.Close()
	})

	// Seed a shelved Library book and an unrelated-looking Incoming book on disk.
	libRel := "Frank Herbert/Dune/Dune.m4b"
	libAbs := filepath.Join(library, filepath.FromSlash(libRel))
	if err := os.MkdirAll(filepath.Dir(libAbs), 0o755); err != nil {
		t.Fatalf("mkdir lib: %v", err)
	}
	if err := os.WriteFile(libAbs, []byte("fake-m4b"), 0o644); err != nil {
		t.Fatalf("write lib: %v", err)
	}
	libBook, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01920000-0000-7000-8000-000000000101",
		RelativePath: libRel,
		Disposition:  store.DispositionShelved,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Narrator:     "Scott Brick",
		Format:       "m4b",
		BitrateKbps:  64,
		Channels:     1,
		DurationSec:  75600,
		AudibleASIN:  "B002V1OF70",
	})
	if err != nil {
		t.Fatalf("CreateBook lib: %v", err)
	}

	incRel := "RawRip.m4b"
	incAbs := filepath.Join(incoming, incRel)
	if err := os.WriteFile(incAbs, []byte("fake-incoming-m4b"), 0o644); err != nil {
		t.Fatalf("write inc: %v", err)
	}
	incBook, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01920000-0000-7000-8000-000000000102",
		RelativePath: incRel,
		Disposition:  store.DispositionIncoming,
		Author:       "",
		Title:        "Track 01",
		Format:       "m4b",
		BitrateKbps:  128,
		Channels:     2,
		DurationSec:  75660,
	})
	if err != nil {
		t.Fatalf("CreateBook inc: %v", err)
	}

	// 1. Edit incoming book metadata to match Library book AND try to mark include_in_run=true.
	// Must save metadata, flag DuplicateOf=libBook.ForgeID, and force IncludeInRun=false!
	wantReady := true
	body, _ := json.Marshal(api.BookMetadataUpdateRequest{
		Author:       "Frank Herbert",
		Title:        "Dune",
		Narrator:     "Simon Vance",
		AudibleASIN:  "B002V1OF70",
		IncludeInRun: &wantReady,
	})
	req := httptest.NewRequest(http.MethodPut, "/api/books/"+incBook.ForgeID+"/metadata", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT metadata status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	updated, err := st.GetBook(ctx, incBook.ForgeID)
	if err != nil {
		t.Fatalf("GetBook after metadata save: %v", err)
	}
	if updated.DuplicateOf != libBook.ForgeID {
		t.Fatalf("DuplicateOf = %q, want %q", updated.DuplicateOf, libBook.ForgeID)
	}
	if updated.IncludeInRun {
		t.Fatal("IncludeInRun = true for duplicate book, want false")
	}

	// 2. Attempting to toggle ready via API must be rejected while DuplicateOf is set.
	readyReq := httptest.NewRequest(http.MethodPost, "/api/books/"+incBook.ForgeID+"/ready", strings.NewReader(`{"include_in_run":true}`))
	readyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(readyRec, readyReq)
	if readyRec.Code != http.StatusBadRequest {
		t.Fatalf("POST ready on duplicate status = %d, want 400 (%s)", readyRec.Code, readyRec.Body.String())
	}

	// 3. GET /ui/books/{id}/duplicate must render Play buttons, Chapters, upgrade checkboxes, and suffix chips.
	modalReq := httptest.NewRequest(http.MethodGet, "/ui/books/"+incBook.ForgeID+"/duplicate", nil)
	modalRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(modalRec, modalReq)
	if modalRec.Code != http.StatusOK {
		t.Fatalf("GET duplicate modal status = %d, want 200", modalRec.Code)
	}
	html := modalRec.Body.String()
	for _, want := range []string{
		"openPlayer('" + libBook.ForgeID + "')",
		"openPlayer('" + incBook.ForgeID + "')",
		"Chapters",
		`name="copy_library_tags"`,
		`name="preserve_bitrate"`,
		`name="shelf_suffix"`,
		"(Simon Vance)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("duplicate modal HTML missing %q", want)
		}
	}

	// 4. POST /ui/books/{id}/duplicate/resolve with keep_both and blank shelf_suffix must reject collision.
	badForm := url.Values{
		"action":       {"keep_both"},
		"shelf_suffix": {""},
	}
	badResReq := httptest.NewRequest(http.MethodPost, "/ui/books/"+incBook.ForgeID+"/duplicate/resolve", strings.NewReader(badForm.Encode()))
	badResReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badResRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badResRec, badResReq)
	if badResRec.Header().Get("HX-Retarget") != "#modal-error" {
		t.Fatalf("expected modal validation error on colliding keep_both, got headers=%v body=%s", badResRec.Header(), badResRec.Body.String())
	}

	// 5. POST /ui/books/{id}/duplicate/resolve with keep_both and disambiguator succeeds.
	goodForm := url.Values{
		"action":       {"keep_both"},
		"shelf_suffix": {"(Simon Vance)"},
	}
	goodResReq := httptest.NewRequest(http.MethodPost, "/ui/books/"+incBook.ForgeID+"/duplicate/resolve", strings.NewReader(goodForm.Encode()))
	goodResReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goodResRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(goodResRec, goodResReq)
	if goodResRec.Code != http.StatusOK || goodResRec.Header().Get("HX-Retarget") == "#modal-error" {
		t.Fatalf("expected valid keep_both to succeed, got code=%d headers=%v body=%s", goodResRec.Code, goodResRec.Header(), goodResRec.Body.String())
	}

	afterResolve, err := st.GetBook(ctx, incBook.ForgeID)
	if err != nil {
		t.Fatalf("GetBook after resolve: %v", err)
	}
	if afterResolve.DuplicateOf != "" || afterResolve.ShelfSuffix != "(Simon Vance)" || afterResolve.DuplicateIgnoredOf != libBook.ForgeID {
		t.Fatalf("unexpected book state after keep_both: dup=%q suffix=%q ignored=%q",
			afterResolve.DuplicateOf, afterResolve.ShelfSuffix, afterResolve.DuplicateIgnoredOf)
	}
}
