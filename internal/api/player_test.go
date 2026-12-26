package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupPlayerTestServer(t *testing.T) (*api.Server, *store.Store, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, libDir, stateDir} {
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
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
	}

	srv, err := api.NewServer(api.ServerOptions{
		Config: cfg,
		Store:  st,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, st, inDir, libDir
}

func TestAudioStream_M4BContentTypeAndRangeRequests(t *testing.T) {
	t.Parallel()
	srv, st, _, libDir := setupPlayerTestServer(t)
	ctx := context.Background()

	payload := []byte("0123456789ABCDEF-fake-m4b-audio-payload")
	relPath := filepath.ToSlash(filepath.Join("Frank Herbert", "Dune.m4b"))
	fullPath := filepath.Join(libDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fullPath, payload, 0o644); err != nil {
		t.Fatalf("write m4b: %v", err)
	}

	bookID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionShelved,
		RelativePath: relPath,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// Full GET request: verifies explicit audio/mp4 MIME type and full body.
	req := httptest.NewRequest(http.MethodGet, "/api/audio/"+bookID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/audio/{id} status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mp4" {
		t.Fatalf("Content-Type = %q, want %q", ct, "audio/mp4")
	}
	if body := rec.Body.Bytes(); string(body) != string(payload) {
		t.Fatalf("body = %q, want %q", string(body), string(payload))
	}

	// Range request: verifies 206 Partial Content and byte slicing for scrubbing.
	rangeReq := httptest.NewRequest(http.MethodGet, "/api/audio/"+bookID, nil)
	rangeReq.Header.Set("Range", "bytes=4-11")
	rangeRec := httptest.NewRecorder()
	srv.ServeHTTP(rangeRec, rangeReq)

	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET status = %d, want 206", rangeRec.Code)
	}
	if ct := rangeRec.Header().Get("Content-Type"); ct != "audio/mp4" {
		t.Fatalf("Range Content-Type = %q, want %q", ct, "audio/mp4")
	}
	if got := rangeRec.Body.String(); got != "456789AB" {
		t.Fatalf("Range body = %q, want %q", got, "456789AB")
	}
}

func TestAudioStream_M4AContentTypeAndMultiFileNaturalSort(t *testing.T) {
	t.Parallel()
	srv, st, inDir, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// Multi-file incoming audiobook folder with unsorted chapter names and non-audio files.
	folderRel := "MultiTrackBook"
	folderFull := filepath.Join(inDir, folderRel)
	if err := os.MkdirAll(folderFull, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	files := map[string]string{
		"00_readme.txt":      "not audio",
		".hidden.m4a":        "hidden temp",
		"Chapter 10.m4a":     "chapter-ten-bytes",
		"Chapter 2.m4a":      "chapter-two-bytes",
		"Chapter 1.part.m4a": "in-progress-bytes",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(folderFull, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	bookID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionIncoming,
		RelativePath: folderRel,
		Title:        "Multi Track",
		Format:       "m4a",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/audio/"+bookID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mp4" {
		t.Fatalf("Content-Type = %q, want %q", ct, "audio/mp4")
	}
	if got := rec.Body.String(); got != "chapter-two-bytes" {
		t.Fatalf("served track = %q, want %q (Chapter 2 before Chapter 10)", got, "chapter-two-bytes")
	}

	// Unknown ID and raw path attempts must 404.
	for _, badID := range []string{"nonexistent-id", "..%2F..%2Fetc%2Fpasswd"} {
		badReq := httptest.NewRequest(http.MethodGet, "/api/audio/"+badID, nil)
		badRec := httptest.NewRecorder()
		srv.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("GET /api/audio/%s status = %d, want 404", badID, badRec.Code)
		}
	}
}

func TestPlayerPartialAndRowPlayButtons(t *testing.T) {
	t.Parallel()
	srv, st, inDir, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	relPath := "Sample Intro.m4b"
	if err := os.WriteFile(filepath.Join(inDir, relPath), []byte("audio-bytes"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	bookID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionIncoming,
		RelativePath: relPath,
		Author:       "Andy Weir",
		Title:        "Project Hail Mary",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// GET /ui/player/{id}
	req := httptest.NewRequest(http.MethodGet, "/ui/player/"+bookID, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/player/{id} status = %d, want 200", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	html := string(body)

	for _, want := range []string{
		`class="forge-player"`,
		`<style>`,
		`Project Hail Mary`,
		`<audio controls autoplay src="/api/audio/` + bookID + `"></audio>`,
		`-15s`,
		`+15s`,
		`>1x</button>`,
		`this.closest('.forge-player').querySelector('audio')`,
		`window.close()`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("player partial missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(strings.ToLower(html), "<script") {
		t.Errorf("player partial must not contain <script> tags for Document PiP compatibility")
	}

	// Unknown ID returns 404.
	nfReq := httptest.NewRequest(http.MethodGet, "/ui/player/does-not-exist", nil)
	nfRec := httptest.NewRecorder()
	srv.ServeHTTP(nfRec, nfReq)
	if nfRec.Code != http.StatusNotFound {
		t.Fatalf("GET /ui/player/does-not-exist status = %d, want 404", nfRec.Code)
	}

	// Incoming page contains #mini-player and row play button calling openPlayer.
	pageReq := httptest.NewRequest(http.MethodGet, "/", nil)
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	if !strings.Contains(pageHTML, `<div id="mini-player"></div>`) {
		t.Errorf("layout missing #mini-player container")
	}
	if !strings.Contains(pageHTML, `openPlayer('`+bookID+`')`) {
		t.Errorf("incoming page missing openPlayer play button for book %s", bookID)
	}
}
