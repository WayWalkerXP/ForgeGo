package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func createTestM4BFile(t *testing.T, path, title, author string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "1",
		"-c:a", "aac",
		"-b:a", "64k",
		"-f", "ipod",
		path,
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v (%s)", err, string(out))
	}
	strPtr := func(s string) *string { return &s }
	if _, _, err := media.WriteTags(context.Background(), path, media.TagPatch{
		Author: strPtr(author),
		Title:  strPtr(title),
		Album:  strPtr(title),
	}, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
}

func TestServer_IncomingVsLibraryEditAndManualAudibleLookup(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	// Mock Audible server returning ASIN lookup and search results.
	mockAudible := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/1.0/catalog/products/B00EXACT01") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"product": map[string]any{
					"asin":               "B00EXACT01",
					"title":              "Dune",
					"authors":            []map[string]string{{"name": "Frank Herbert"}},
					"narrators":          []map[string]string{{"name": "Scott Brick"}},
					"runtime_length_min": 1260,
					"product_images":     map[string]string{"500": "https://example.invalid/cover.jpg"},
				},
			})
			return
		}
		// Keyword search returns two editions: one matching duration (~21h), one abridged (10h).
		_ = json.NewEncoder(w).Encode(map[string]any{
			"products": []map[string]any{
				{
					"asin":               "B00ABRIDGE",
					"title":              "Dune",
					"authors":            []map[string]string{{"name": "Frank Herbert"}},
					"narrators":          []map[string]string{{"name": "Other Narrator"}},
					"runtime_length_min": 600,
				},
				{
					"asin":               "B00UNABRID",
					"title":              "Dune",
					"authors":            []map[string]string{{"name": "Frank Herbert"}},
					"narrators":          []map[string]string{{"name": "Scott Brick"}},
					"runtime_length_min": 1261,
					"product_images":     map[string]string{"500": "https://example.invalid/dune.jpg"},
				},
			},
		})
	}))
	defer mockAudible.Close()

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := config.Config{
		LogLevel: "error",
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
		Concurrency: config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 1},
		Audible:     config.AudibleConfig{Enabled: true, Region: "us"},
		AI:          config.AIConfig{AutoApplyThreshold: 0.90},
	}

	audClient := audible.NewClient(audible.ClientOptions{
		Store:            st,
		DefaultRegion:    "us",
		BaseURLOverrides: map[string]string{"us": mockAudible.URL},
	})

	inPath := filepath.Join(inDir, "dune_raw.m4b")
	createTestM4BFile(t, inPath, "Dune", "")
	libBookDir := filepath.Join(libDir, "Frank Herbert", "Dune")
	libPath := filepath.Join(libBookDir, "Dune.m4b")
	createTestM4BFile(t, libPath, "Old Title", "Frank Herbert")

	inID, _ := identity.NewForgeID()
	libID, _ := identity.NewForgeID()

	_, err = st.CreateBook(ctx, store.Book{
		ForgeID:      inID,
		RelativePath: "dune_raw.m4b",
		Disposition:  store.DispositionIncoming,
		Author:       "",
		Title:        "Dune",
		DurationSec:  1260 * 60, // 21h
		Format:       "m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook incoming: %v", err)
	}
	_, err = st.CreateBook(ctx, store.Book{
		ForgeID:      libID,
		RelativePath: "Frank Herbert/Dune/Dune.m4b",
		Disposition:  store.DispositionShelved,
		Author:       "Frank Herbert",
		Title:        "Old Title",
		DurationSec:  1260 * 60,
		Format:       "m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook library: %v", err)
	}

	pipe := pipeline.New(cfg, st, nil)
	srv, err := api.NewServer(api.ServerOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipe,
		Audible:  audClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Incoming (/) and Library (/library) pages render cleanly.
	for _, route := range []string{"/", "/library"} {
		resp, err := http.Get(ts.URL + route)
		if err != nil {
			t.Fatalf("GET %s: %v", route, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", route, resp.StatusCode)
		}
	}

	client := api.NewClient(ts.URL, ts.Client())

	// 2. Marking incoming book ready while Author is missing must fail.
	truth := true
	if _, err := client.ToggleBookReady(ctx, inID, &truth); err == nil {
		t.Fatal("expected ToggleBookReady to fail when Author is blank")
	}

	// 3. Audible search by Title+Author ranks matching runtime above abridged edition.
	searchRes, err := client.SearchBookAudible(ctx, inID, api.AudibleSearchRequest{
		Title:  "Dune",
		Author: "Frank Herbert",
	})
	if err != nil {
		t.Fatalf("SearchBookAudible title/author: %v", err)
	}
	if searchRes.QueryMode != "search" || len(searchRes.Candidates) != 2 {
		t.Fatalf("unexpected searchRes: %+v", searchRes)
	}
	if searchRes.Candidates[0].Product.ASIN != "B00UNABRID" {
		t.Errorf("top candidate = %s, want B00UNABRID", searchRes.Candidates[0].Product.ASIN)
	}
	if searchRes.Candidates[1].RuntimeWarning == "" {
		t.Error("expected RuntimeWarning on abridged candidate")
	}

	// 4. Audible search with ASIN overrides Title/Author search.
	asinRes, err := client.SearchBookAudible(ctx, inID, api.AudibleSearchRequest{
		Title:  "Ignored Title",
		Author: "Ignored Author",
		ASIN:   "B00EXACT01",
	})
	if err != nil {
		t.Fatalf("SearchBookAudible ASIN: %v", err)
	}
	if asinRes.QueryMode != "asin" || len(asinRes.Candidates) != 1 || asinRes.Candidates[0].Product.ASIN != "B00EXACT01" {
		t.Fatalf("unexpected ASIN searchRes: %+v", asinRes)
	}

	// 5. Updating Incoming book stages metadata in SQLite only (does not touch disk mtime).
	inStatBefore, _ := os.Stat(inPath)
	updatedIn, err := client.UpdateBookMetadata(ctx, inID, api.BookMetadataUpdateRequest{
		Author:       "Frank Herbert",
		Title:        "Dune",
		Narrator:     "Scott Brick",
		AudibleASIN:  "B00EXACT01",
		IncludeInRun: &truth,
	})
	if err != nil {
		t.Fatalf("UpdateBookMetadata incoming: %v", err)
	}
	if updatedIn.Author != "Frank Herbert" || !updatedIn.IncludeInRun {
		t.Fatalf("updated incoming = %+v", updatedIn)
	}
	inStatAfter, _ := os.Stat(inPath)
	if !inStatAfter.ModTime().Equal(inStatBefore.ModTime()) {
		t.Error("editing incoming book modified audio file on disk prematurely")
	}

	// 6. Updating Library book writes immediately to both SQLite and the .m4b file + .forge_id.
	updatedLib, err := client.UpdateBookMetadata(ctx, libID, api.BookMetadataUpdateRequest{
		Author:   "Frank Herbert",
		Title:    "Dune",
		Narrator: "Scott Brick",
	})
	if err != nil {
		t.Fatalf("UpdateBookMetadata library: %v", err)
	}
	if updatedLib.Title != "Dune" || !updatedLib.TagStamped {
		t.Fatalf("updated library = %+v", updatedLib)
	}
	diskTags, err := media.ReadTags(ctx, libPath)
	if err != nil {
		t.Fatalf("ReadTags library after edit: %v", err)
	}
	if diskTags.Title != "Dune" || diskTags.ForgeID != libID {
		t.Errorf("library disk tags = %+v, want Title=Dune ForgeID=%s", diskTags, libID)
	}
	if scID, err := identity.ReadSidecar(libBookDir); err != nil || scID != libID {
		t.Errorf("library .forge_id = (%q, %v), want %q", scID, err, libID)
	}

	// 7. HTMX compare endpoint renders side-by-side compare with cover checkbox and library warning.
	candJSON, _ := json.Marshal(searchRes.Candidates[0])
	form := url.Values{
		"tab":            {"library"},
		"candidate_json": {string(candJSON)},
	}
	resp, err := http.Post(ts.URL+"/ui/books/"+libID+"/audible/compare", "application/x-www-form-urlencoded", bytes.NewBufferString(form.Encode()))
	if err != nil {
		t.Fatalf("POST compare: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	bodyStr := string(bodyBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST compare status = %d: %s", resp.StatusCode, bodyStr)
	}
	for _, want := range []string{"Use Audible cover art", "Library book:", "Save &amp; Write Tags"} {
		if !strings.Contains(bodyStr, want) {
			t.Errorf("compare HTML missing %q", want)
		}
	}
}
