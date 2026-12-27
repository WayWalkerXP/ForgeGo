package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupArchiveTestServer(t *testing.T) (*api.Server, *store.Store, string, string, string) {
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
	}

	srv, err := api.NewServer(api.ServerOptions{
		Config: cfg,
		Store:  st,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, st, inDir, archDir, libDir
}

func TestArchiveTab_ValidationComparePlayAndDelete(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	srv, st, inDir, archDir, libDir := setupArchiveTestServer(t)
	ctx := context.Background()

	// 1. Valid converted & shelved M4B with archived original copy.
	validID, _ := identity.NewForgeID()
	validLibRel := "Frank Herbert/Dune/Dune.m4b"
	validLibFull := filepath.Join(libDir, filepath.FromSlash(validLibRel))
	createTestM4BFile(t, validLibFull, "Dune", "Frank Herbert")

	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      validID,
		Disposition:  store.DispositionShelved,
		RelativePath: validLibRel,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Format:       "m4b",
		BitrateKbps:  64,
		Channels:     1,
		DurationSec:  1,
	}); err != nil {
		t.Fatalf("CreateBook valid: %v", err)
	}

	validArchPath := filepath.Join(archDir, "Dune Original.m4b")
	createTestM4BFile(t, validArchPath, "Dune (Unabridged)", "Herbert, Frank")
	snapValid, _ := json.Marshal(pipeline.ConvertSnapshot{
		SourcePath:  filepath.Join(inDir, "Dune Original.m4b"),
		OutputPath:  validLibFull,
		ArchivePath: validArchPath,
	})
	if _, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:   validID,
		Operation: store.OperationConvert,
		Source:    store.SourceAuto,
		AfterJSON: string(snapValid),
	}); err != nil {
		t.Fatalf("RecordOperation valid: %v", err)
	}

	// 2. Corrupt/truncated shelved M4B linked to archived copy.
	corruptID, _ := identity.NewForgeID()
	corruptLibRel := "Corrupt Author/Broken Book/Broken Book.m4b"
	corruptLibFull := filepath.Join(libDir, filepath.FromSlash(corruptLibRel))
	if err := os.MkdirAll(filepath.Dir(corruptLibFull), 0o755); err != nil {
		t.Fatalf("mkdir corrupt: %v", err)
	}
	if err := os.WriteFile(corruptLibFull, []byte("not-a-valid-m4b-container-at-all-truncated"), 0o644); err != nil {
		t.Fatalf("write corrupt m4b: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      corruptID,
		Disposition:  store.DispositionShelved,
		RelativePath: corruptLibRel,
		Author:       "Corrupt Author",
		Title:        "Broken Book",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook corrupt: %v", err)
	}
	corruptArchDir := filepath.Join(archDir, "Broken Book MP3s")
	if err := os.MkdirAll(corruptArchDir, 0o755); err != nil {
		t.Fatalf("mkdir corrupt arch: %v", err)
	}
	if err := os.WriteFile(filepath.Join(corruptArchDir, "01.mp3"), []byte("fake-mp3"), 0o644); err != nil {
		t.Fatalf("write corrupt arch mp3: %v", err)
	}
	snapCorrupt, _ := json.Marshal(pipeline.ConvertSnapshot{
		SourcePath:  filepath.Join(inDir, "Broken Book MP3s"),
		ArchivePath: corruptArchDir,
	})
	if _, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:   corruptID,
		Operation: store.OperationConvert,
		Source:    store.SourceAuto,
		AfterJSON: string(snapCorrupt),
	}); err != nil {
		t.Fatalf("RecordOperation corrupt: %v", err)
	}

	// 3. Shelved book missing on disk linked to archived copy.
	missingID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      missingID,
		Disposition:  store.DispositionShelved,
		RelativePath: "Ghost Author/Ghost Book/Ghost Book.m4b",
		Author:       "Ghost Author",
		Title:        "Ghost Book",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook missing: %v", err)
	}
	missingArchPath := filepath.Join(archDir, "Ghost Book.mp3")
	if err := os.WriteFile(missingArchPath, []byte("ghost-mp3"), 0o644); err != nil {
		t.Fatalf("write ghost mp3: %v", err)
	}
	snapMissing, _ := json.Marshal(pipeline.ConvertSnapshot{
		SourcePath:  filepath.Join(inDir, "Ghost Book.mp3"),
		ArchivePath: missingArchPath,
	})
	if _, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:   missingID,
		Operation: store.OperationConvert,
		Source:    store.SourceAuto,
		AfterJSON: string(snapMissing),
	}); err != nil {
		t.Fatalf("RecordOperation missing: %v", err)
	}

	// Verify 4-tab primary nav order (Incoming, Library, Review, Holding) followed by right-aligned Jobs & Settings.
	// Also verify legacy GET /archive alias works seamlessly.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/archive", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /archive status = %d, want 200", pageRec.Code)
	}
	html := pageRec.Body.String()

	reviewPos := strings.Index(html, `href="/review"`)
	archPos := strings.Index(html, `href="/holding"`)
	jobsPos := strings.Index(html, `href="/jobs"`)
	settingsPos := strings.Index(html, `href="/settings"`)
	if !(reviewPos > 0 && archPos > reviewPos && jobsPos > archPos && settingsPos > jobsPos) {
		t.Errorf("expected 4-tab nav ending with Holding followed by right-aligned Jobs & Settings (review=%d holding=%d jobs=%d settings=%d)", reviewPos, archPos, jobsPos, settingsPos)
	}

	validEntryID := pipeline.ArchiveEntryID("Dune Original.m4b")
	corruptEntryID := pipeline.ArchiveEntryID("Broken Book MP3s")
	for _, want := range []string{
		`id="nav-pill-archive" class="pill">3</span>`,
		`✓ Shelved`,
		`✓ Valid M4B`,
		`✕ Invalid M4B`,
		`Missing on Disk`,
		`openPlayer('` + validID + `')`,
		`/ui/archive/` + validEntryID + `/compare`,
		`/ui/archive/` + validEntryID + `/delete`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /archive HTML missing %q", want)
		}
	}

	// Verify /ui/nav/counts includes #nav-pill-archive with 3 items.
	navRec := httptest.NewRecorder()
	srv.ServeHTTP(navRec, httptest.NewRequest(http.MethodGet, "/ui/nav/counts", nil))
	if !strings.Contains(navRec.Body.String(), `<span id="nav-pill-archive" class="pill" hx-swap-oob="outerHTML">3</span>`) {
		t.Errorf("/ui/nav/counts missing archive pill=3: %s", navRec.Body.String())
	}

	// Verify side-by-side metadata comparison modal reads live tags from both copies.
	cmpRec := httptest.NewRecorder()
	srv.ServeHTTP(cmpRec, httptest.NewRequest(http.MethodGet, "/ui/archive/"+validEntryID+"/compare", nil))
	if cmpRec.Code != http.StatusOK {
		t.Fatalf("GET compare status = %d, want 200", cmpRec.Code)
	}
	cmpHTML := cmpRec.Body.String()
	for _, want := range []string{
		"SHELVED LIBRARY COPY",
		"ARCHIVED ORIGINAL (archive_dir)",
		"Frank Herbert",
		"Herbert, Frank",
		"Dune (Unabridged)",
		"✓ Valid M4B",
		`openPlayer('` + validID + `')`,
		`/ui/archive/` + validEntryID + `/delete`,
	} {
		if !strings.Contains(cmpHTML, want) {
			t.Errorf("compare modal missing %q", want)
		}
	}

	// Delete archived copy via HTMX POST: removes archive file, keeps shelved M4B, decrements nav pill to 2.
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, httptest.NewRequest(http.MethodPost, "/ui/archive/"+validEntryID+"/delete", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("POST delete archive status = %d, want 200", delRec.Code)
	}
	if _, err := os.Stat(validArchPath); !os.IsNotExist(err) {
		t.Fatalf("expected archived file deleted, stat err = %v", err)
	}
	if _, err := os.Stat(validLibFull); err != nil {
		t.Fatalf("shelved M4B must remain untouched: %v", err)
	}
	if !strings.Contains(delRec.Header().Get("HX-Trigger"), `"forgeArchiveUpdated"`) {
		t.Errorf("expected forgeArchiveUpdated HX-Trigger, got %q", delRec.Header().Get("HX-Trigger"))
	}
	if !strings.Contains(delRec.Body.String(), `<span id="nav-pill-archive" class="pill" hx-swap-oob="outerHTML">2</span>`) {
		t.Errorf("expected nav-pill-archive OOB=2, got %s", delRec.Body.String())
	}

	// Delete second archived folder via REST API DELETE /api/archive/{id}.
	apiDelReq := httptest.NewRequest(http.MethodDelete, "/api/archive/"+corruptEntryID, nil)
	apiDelRec := httptest.NewRecorder()
	srv.ServeHTTP(apiDelRec, apiDelReq)
	if apiDelRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/archive/{id} status = %d, want 200", apiDelRec.Code)
	}
	if _, err := os.Stat(corruptArchDir); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt archived folder deleted, stat err = %v", err)
	}

	// Unknown / traversal IDs return 404.
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, httptest.NewRequest(http.MethodDelete, "/api/archive/..%2F..%2Fetc%2Fpasswd", nil))
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("DELETE traversal id status = %d, want 404", badRec.Code)
	}
}

func TestArchiveTab_ReviewedToggleAndDeleteReviewed(t *testing.T) {
	t.Parallel()
	srv, _, _, archDir, _ := setupArchiveTestServer(t)

	fileA := filepath.Join(archDir, "Book A.mp3")
	fileB := filepath.Join(archDir, "Book B.mp3")
	if err := os.WriteFile(fileA, []byte("aaaa-bytes"), 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}
	if err := os.WriteFile(fileB, []byte("bbbb-bytes"), 0o644); err != nil {
		t.Fatalf("write B: %v", err)
	}
	idA := pipeline.ArchiveEntryID("Book A.mp3")
	idB := pipeline.ArchiveEntryID("Book B.mp3")

	// Initial GET /archive renders leftmost Reviewed header and disabled Delete Reviewed button right of #archive-status.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/archive", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /archive status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	statusPos := strings.Index(html, `id="archive-status"`)
	btnPos := strings.Index(html, `id="btn-delete-reviewed-archive"`)
	revHeaderPos := strings.Index(html, `data-sort="reviewed"`)
	archHeaderPos := strings.Index(html, `data-sort="archive"`)
	if !(statusPos > 0 && btnPos > statusPos) {
		t.Errorf("expected Delete Reviewed button to the right of #archive-status (status=%d btn=%d)", statusPos, btnPos)
	}
	if !(revHeaderPos > 0 && archHeaderPos > revHeaderPos) {
		t.Errorf("expected Reviewed column to be leftmost before Archived Source (rev=%d arch=%d)", revHeaderPos, archHeaderPos)
	}

	// Toggle Book A reviewed via HTMX UI endpoint: swaps button in place + OOB toolbar button without triggering full-table reload.
	togRec := httptest.NewRecorder()
	srv.ServeHTTP(togRec, httptest.NewRequest(http.MethodPost, "/ui/archive/"+idA+"/reviewed", nil))
	if togRec.Code != http.StatusOK {
		t.Fatalf("POST /ui/archive/{id}/reviewed status = %d, want 200", togRec.Code)
	}
	togHTML := togRec.Body.String()
	for _, want := range []string{
		`id="arch-rev-` + idA + `"`,
		`class="btn-ready is-on"`,
		`>✓</button>`,
		`Delete Reviewed (1 ·`,
	} {
		if !strings.Contains(togHTML, want) {
			t.Errorf("expected toggle response to contain %q, got:\n%s", want, togHTML)
		}
	}
	if trig := togRec.Header().Get("HX-Trigger"); strings.Contains(trig, "forgeArchiveUpdated") {
		t.Errorf("toggle reviewed should swap in-place without triggering a full-table forgeArchiveUpdated reload, got HX-Trigger=%q", trig)
	}

	// Table endpoint reflects Book A checked (is-on) and Book B unchecked.
	tblRec := httptest.NewRecorder()
	srv.ServeHTTP(tblRec, httptest.NewRequest(http.MethodGet, "/ui/archive/table?status=reviewed", nil))
	if tblRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/archive/table?status=reviewed status = %d", tblRec.Code)
	}
	tblHTML := tblRec.Body.String()
	if !strings.Contains(tblHTML, "Book A.mp3") || strings.Contains(tblHTML, "Book B.mp3") {
		t.Errorf("status=reviewed filter mismatch:\n%s", tblHTML)
	}

	// Bulk Delete Reviewed deletes only Book A, keeps Book B, resets button to disabled, and updates nav pill to 1.
	bulkRec := httptest.NewRecorder()
	srv.ServeHTTP(bulkRec, httptest.NewRequest(http.MethodPost, "/ui/archive/delete-reviewed", nil))
	if bulkRec.Code != http.StatusOK {
		t.Fatalf("POST /ui/archive/delete-reviewed status = %d, want 200", bulkRec.Code)
	}
	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Fatalf("expected reviewed Book A deleted, stat err = %v", err)
	}
	if _, err := os.Stat(fileB); err != nil {
		t.Fatalf("expected unreviewed Book B kept: %v", err)
	}
	bulkHTML := bulkRec.Body.String()
	for _, want := range []string{
		`Deleted 1 reviewed archived item`,
		`<span id="nav-pill-archive" class="pill" hx-swap-oob="outerHTML">1</span>`,
		`id="btn-delete-reviewed-archive"`,
	} {
		if !strings.Contains(bulkHTML, want) {
			t.Errorf("bulk delete response missing %q\nbody:\n%s", want, bulkHTML)
		}
	}

	// REST API toggle + bulk delete works on remaining Book B.
	apiTog := httptest.NewRecorder()
	srv.ServeHTTP(apiTog, httptest.NewRequest(http.MethodPost, "/api/archive/"+idB+"/reviewed", nil))
	if apiTog.Code != http.StatusOK {
		t.Fatalf("POST /api/archive/{id}/reviewed status = %d, want 200", apiTog.Code)
	}
	apiBulk := httptest.NewRecorder()
	srv.ServeHTTP(apiBulk, httptest.NewRequest(http.MethodPost, "/api/archive/delete-reviewed", nil))
	if apiBulk.Code != http.StatusOK {
		t.Fatalf("POST /api/archive/delete-reviewed status = %d, want 200", apiBulk.Code)
	}
	if _, err := os.Stat(fileB); !os.IsNotExist(err) {
		t.Fatalf("expected Book B deleted via REST bulk delete, stat err = %v", err)
	}
}

func TestHoldingTab_ArchiveAndDuplicatesLensesAudioAndIsolation(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	srv, st, inDir, archDir, libDir := setupArchiveTestServer(t)
	ctx := context.Background()

	dupDir := filepath.Join(inDir, "duplicates")
	if err := os.MkdirAll(dupDir, 0o755); err != nil {
		t.Fatalf("mkdir dupDir: %v", err)
	}

	// 1 archived item in archive_dir
	archFile := filepath.Join(archDir, "ArchivedBook.mp3")
	if err := os.WriteFile(archFile, []byte("archived-bytes"), 0o644); err != nil {
		t.Fatalf("write archFile: %v", err)
	}
	archID := pipeline.HoldingEntryID(pipeline.HoldingBucketArchive, "ArchivedBook.mp3")

	// 2 duplicate items in duplicates_dir (one matched to a real shelved M4B, one unmatched MP3)
	shelvedID, _ := identity.NewForgeID()
	shelvedRel := "Frank Herbert/Dune/Dune.m4b"
	shelvedFull := filepath.Join(libDir, filepath.FromSlash(shelvedRel))
	createTestM4BFile(t, shelvedFull, "Dune", "Frank Herbert")
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      shelvedID,
		Disposition:  store.DispositionShelved,
		RelativePath: shelvedRel,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	dupM4B := filepath.Join(dupDir, "Dune Dup.m4b")
	createTestM4BFile(t, dupM4B, "Dune", "Frank Herbert")
	dupMP3 := filepath.Join(dupDir, "Unmatched Dup.mp3")
	if err := os.WriteFile(dupMP3, []byte("unmatched-dup-bytes"), 0o644); err != nil {
		t.Fatalf("write dupMP3: %v", err)
	}
	dupM4BID := pipeline.HoldingEntryID(pipeline.HoldingBucketDuplicates, "Dune Dup.m4b")
	dupMP3ID := pipeline.HoldingEntryID(pipeline.HoldingBucketDuplicates, "Unmatched Dup.mp3")

	// 1. GET /holding?lens=duplicates renders combined Holding nav count (3), lens pills (1 Archive, 2 Duplicates),
	// Duplicate Source columns, direct holding player for unmatched duplicate, and keeps #mini-player outside </main>.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/holding?lens=duplicates", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /holding?lens=duplicates status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`id="holding-lens-root"`,
		`data-active-lens="duplicates"`,
		`id="nav-pill-archive" class="pill">3</span>`,
		`id="holding-lens-pill-archive" class="pill">1</span>`,
		`id="holding-lens-pill-duplicates" class="pill">2</span>`,
		`Duplicate Source`,
		`Dune Dup.m4b`,
		`Unmatched Dup.mp3`,
		`openPlayer('` + shelvedID + `')`,
		`openHoldingPlayer('` + dupMP3ID + `', 'duplicates')`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /holding?lens=duplicates missing %q", want)
		}
	}
	if strings.Index(html, `</main>`) > strings.Index(html, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player outside </main>")
	}

	// 2. HTMX lens fragment endpoint swaps cleanly without full page chrome or #mini-player.
	lensRec := httptest.NewRecorder()
	srv.ServeHTTP(lensRec, httptest.NewRequest(http.MethodGet, "/ui/holding/lens?lens=duplicates", nil))
	if lensRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/holding/lens?lens=duplicates status = %d, want 200", lensRec.Code)
	}
	lensHTML := lensRec.Body.String()
	if !strings.Contains(lensHTML, `Dune Dup.m4b`) || strings.Contains(lensHTML, `<html`) || strings.Contains(lensHTML, `id="mini-player"`) {
		t.Errorf("unexpected /ui/holding/lens fragment")
	}

	// 3. Compare modal for duplicates lens shows SET-ASIDE DUPLICATE and Sample Duplicate button.
	cmpRec := httptest.NewRecorder()
	srv.ServeHTTP(cmpRec, httptest.NewRequest(http.MethodGet, "/ui/archive/"+dupM4BID+"/compare?lens=duplicates", nil))
	if cmpRec.Code != http.StatusOK {
		t.Fatalf("GET compare duplicates status = %d, want 200", cmpRec.Code)
	}
	cmpHTML := cmpRec.Body.String()
	for _, want := range []string{
		`Duplicate vs. Shelved Metadata`,
		`SET-ASIDE DUPLICATE (duplicates_dir)`,
		`openHoldingPlayer('` + dupM4BID + `', 'duplicates')`,
		`Delete Copy in duplicates_dir`,
	} {
		if !strings.Contains(cmpHTML, want) {
			t.Errorf("duplicates compare modal missing %q", want)
		}
	}

	// 4. Direct holding audio streaming supports Content-Type: audio/mp4 for M4B and HTTP Range 206.
	audRec := httptest.NewRecorder()
	srv.ServeHTTP(audRec, httptest.NewRequest(http.MethodGet, "/api/archive/"+dupM4BID+"/audio?lens=duplicates", nil))
	if audRec.Code != http.StatusOK || audRec.Header().Get("Content-Type") != "audio/mp4" {
		t.Fatalf("GET holding audio = (%d, %q), want (200, audio/mp4)", audRec.Code, audRec.Header().Get("Content-Type"))
	}
	rangeReq := httptest.NewRequest(http.MethodGet, "/api/archive/"+dupM4BID+"/audio?lens=duplicates", nil)
	rangeReq.Header.Set("Range", "bytes=0-15")
	rangeRec := httptest.NewRecorder()
	srv.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range holding audio status = %d, want 206", rangeRec.Code)
	}
	plyRec := httptest.NewRecorder()
	srv.ServeHTTP(plyRec, httptest.NewRequest(http.MethodGet, "/ui/archive/"+dupM4BID+"/player?lens=duplicates", nil))
	if plyRec.Code != http.StatusOK || !strings.Contains(plyRec.Body.String(), `/api/archive/`+dupM4BID+`/audio?lens=duplicates`) {
		t.Fatalf("GET holding player unexpected: code=%d body=%s", plyRec.Code, plyRec.Body.String())
	}

	// 5. Mark 1 archive item and 1 duplicate item reviewed; batch-delete duplicates ONLY.
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/ui/archive/"+archID+"/reviewed?lens=archive", nil))
	srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/ui/archive/"+dupMP3ID+"/reviewed?lens=duplicates", nil))

	bulkRec := httptest.NewRecorder()
	srv.ServeHTTP(bulkRec, httptest.NewRequest(http.MethodPost, "/ui/archive/delete-reviewed?lens=duplicates", nil))
	if bulkRec.Code != http.StatusOK {
		t.Fatalf("POST delete-reviewed duplicates status = %d, want 200", bulkRec.Code)
	}
	if _, err := os.Stat(dupMP3); !os.IsNotExist(err) {
		t.Fatalf("expected reviewed duplicate deleted")
	}
	if _, err := os.Stat(dupM4B); err != nil {
		t.Fatalf("expected unreviewed duplicate kept: %v", err)
	}
	if _, err := os.Stat(archFile); err != nil {
		t.Fatalf("expected archived file untouched: %v", err)
	}
	bulkHTML := bulkRec.Body.String()
	for _, want := range []string{
		`Deleted 1 reviewed duplicate item`,
		`<span id="nav-pill-archive" class="pill" hx-swap-oob="outerHTML">2</span>`,
		`<span id="holding-lens-pill-archive" class="pill" hx-swap-oob="outerHTML">1</span>`,
		`<span id="holding-lens-pill-duplicates" class="pill" hx-swap-oob="outerHTML">1</span>`,
	} {
		if !strings.Contains(bulkHTML, want) {
			t.Errorf("duplicates bulk delete missing %q\nbody:\n%s", want, bulkHTML)
		}
	}
}
