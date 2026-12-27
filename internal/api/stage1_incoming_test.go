package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func createMultipartUploadRequest(t *testing.T, filename string, payload []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/incoming/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestIncomingUploadAPI_StreamsCollisionAndIndexes(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	srv, st, inDir, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// Generate a tiny real MP3 so ScanIncoming probes and indexes it cleanly into SQLite.
	tmpMP3 := filepath.Join(t.TempDir(), "SampleBook.mp3")
	if out, err := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono", "-t", "1", "-c:a", "libmp3lame", "-b:a", "64k", "-metadata", "title=Uploaded Tale", "-metadata", "artist=Jane Doe", tmpMP3).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg sample: %v (%s)", err, string(out))
	}
	mp3Bytes, err := os.ReadFile(tmpMP3)
	if err != nil {
		t.Fatalf("read sample mp3: %v", err)
	}

	// 1. First upload succeeds (201) and indexes the book immediately.
	req1 := createMultipartUploadRequest(t, "Uploaded Tale.mp3", mp3Bytes)
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("upload 1 status = %d, want 201 (body=%s)", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		File struct {
			FinalName        string `json:"final_name"`
			CollisionRenamed bool   `json:"collision_renamed"`
			ForgeID          string `json:"forge_id"`
		} `json:"file"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if resp1.File.FinalName != "Uploaded Tale.mp3" || resp1.File.CollisionRenamed || resp1.File.ForgeID == "" {
		t.Fatalf("unexpected upload 1 response: %+v", resp1)
	}
	if _, err := st.GetBook(ctx, resp1.File.ForgeID); err != nil {
		t.Fatalf("expected uploaded book indexed in SQLite: %v", err)
	}

	// 2. Uploading the same filename again auto-suffixes to "Uploaded Tale (1).mp3".
	req2 := createMultipartUploadRequest(t, "Uploaded Tale.mp3", mp3Bytes)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("upload 2 status = %d, want 201 (body=%s)", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		File struct {
			FinalName        string `json:"final_name"`
			CollisionRenamed bool   `json:"collision_renamed"`
		} `json:"file"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.File.FinalName != "Uploaded Tale (1).mp3" || !resp2.File.CollisionRenamed {
		t.Fatalf("unexpected upload 2 response: %+v", resp2)
	}

	// 3. Disallowed extension is rejected with 400.
	badReq := createMultipartUploadRequest(t, "archive.zip", []byte("PK\x03\x04"))
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("disallowed extension status = %d, want 400", badRec.Code)
	}

	// Verify no .upload-*.part files remain in incoming_dir.
	entries, _ := os.ReadDir(inDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".upload-") || strings.HasSuffix(e.Name(), ".part") {
			t.Errorf("leftover temp file in incoming_dir: %q", e.Name())
		}
	}
}

func TestStage1B_TracksModalSaveAndPerTrackStreaming(t *testing.T) {
	t.Parallel()
	srv, st, inDir, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// Create a multi-file folder book and a single-file book in incoming_dir.
	folderDir := filepath.Join(inDir, "MultiChapterBook")
	if err := os.MkdirAll(folderDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folderDir, "01 - Opening.mp3"), []byte("track-one-audio"), 0o644); err != nil {
		t.Fatalf("write track 1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(folderDir, "02 - Climax.mp3"), []byte("track-two-audio"), 0o644); err != nil {
		t.Fatalf("write track 2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "SingleFile.m4b"), []byte("single-audio"), 0o644); err != nil {
		t.Fatalf("write single: %v", err)
	}

	folderBookID, _ := identity.NewForgeID()
	singleBookID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      folderBookID,
		RelativePath: "MultiChapterBook",
		Disposition:  store.DispositionIncoming,
		Author:       "Author A",
		Title:        "Folder Book",
		Format:       "mp3",
	}); err != nil {
		t.Fatalf("CreateBook folder: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      singleBookID,
		RelativePath: "SingleFile.m4b",
		Disposition:  store.DispositionIncoming,
		Author:       "Author B",
		Title:        "Single Book",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook single: %v", err)
	}

	// 1. Incoming page renders Upload button, clickable Title + "2 tracks" badge on folder row,
	// and does NOT render tracks trigger on single-file row.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`forgeOpenUploadModal()`,
		`/ui/incoming/` + folderBookID + `/tracks`,
		`2 tracks`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("GET / missing %q", want)
		}
	}
	if strings.Contains(pageHTML, `/ui/incoming/`+singleBookID+`/tracks`) {
		t.Errorf("single-file book should not link to folder tracks modal")
	}

	// 2. GET /ui/incoming/{id}/tracks renders the tracks modal with helper buttons and Play hooks.
	modalRec := httptest.NewRecorder()
	srv.ServeHTTP(modalRec, httptest.NewRequest(http.MethodGet, "/ui/incoming/"+folderBookID+"/tracks", nil))
	if modalRec.Code != http.StatusOK {
		t.Fatalf("GET tracks modal status = %d, want 200", modalRec.Code)
	}
	modalHTML := modalRec.Body.String()
	for _, want := range []string{
		"Auto-number 1..N",
		"Fill titles from filenames",
		"Number as Chapter 1..N",
		"Reset to detected",
		"01 - Opening.mp3",
		"02 - Climax.mp3",
		"openPlayer(this.dataset.bookId, this.dataset.relPath)",
	} {
		if !strings.Contains(modalHTML, want) {
			t.Errorf("tracks modal missing %q", want)
		}
	}

	// 3. POST /api/incoming/{id}/tracks via HTMX form saves reordered tracks and returns ASCII HX-Trigger.
	form := url.Values{}
	form.Add("rel_path", "02 - Climax.mp3")
	form.Add("track_number", "1")
	form.Add("chapter_title", "First Chapter")
	form.Add("rel_path", "01 - Opening.mp3")
	form.Add("track_number", "2")
	form.Add("chapter_title", "Second Chapter")

	saveReq := httptest.NewRequest(http.MethodPost, "/api/incoming/"+folderBookID+"/tracks", strings.NewReader(form.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveReq.Header.Set("HX-Request", "true")
	saveRec := httptest.NewRecorder()
	srv.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("HTMX save status = %d, want 200 (body=%s)", saveRec.Code, saveRec.Body.String())
	}
	if !strings.Contains(saveRec.Header().Get("HX-Trigger"), "forgeBookSaved") {
		t.Errorf("missing forgeBookSaved HX-Trigger: %q", saveRec.Header().Get("HX-Trigger"))
	}

	// Verify persisted via GET /api/incoming/{id}/tracks JSON.
	getRec := httptest.NewRecorder()
	srv.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/incoming/"+folderBookID+"/tracks", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET tracks API status = %d, want 200", getRec.Code)
	}
	var tracksResp struct {
		HasOverrides bool `json:"has_overrides"`
		Tracks       []struct {
			RelPath      string `json:"rel_path"`
			TrackNumber  int    `json:"track_number"`
			ChapterTitle string `json:"chapter_title"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &tracksResp); err != nil {
		t.Fatalf("decode tracks JSON: %v", err)
	}
	if !tracksResp.HasOverrides || len(tracksResp.Tracks) != 2 || tracksResp.Tracks[0].RelPath != "02 - Climax.mp3" || tracksResp.Tracks[0].ChapterTitle != "First Chapter" {
		t.Fatalf("unexpected tracks response: %+v", tracksResp)
	}

	// 4. Safe per-track streaming via /api/audio/{id}?track=... and /ui/player/{id}?track=...
	streamReq := httptest.NewRequest(http.MethodGet, "/api/audio/"+folderBookID+"?track="+url.QueryEscape("02 - Climax.mp3"), nil)
	streamRec := httptest.NewRecorder()
	srv.ServeHTTP(streamRec, streamReq)
	if streamRec.Code != http.StatusOK {
		t.Fatalf("per-track stream status = %d, want 200", streamRec.Code)
	}
	if got := streamRec.Body.String(); got != "track-two-audio" {
		t.Fatalf("per-track stream body = %q, want %q", got, "track-two-audio")
	}

	// Range request on specific track returns 206 Partial Content.
	rangeReq := httptest.NewRequest(http.MethodGet, "/api/audio/"+folderBookID+"?track="+url.QueryEscape("02 - Climax.mp3"), nil)
	rangeReq.Header.Set("Range", "bytes=0-4")
	rangeRec := httptest.NewRecorder()
	srv.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "track" {
		t.Fatalf("per-track range = (%d, %q), want (206, %q)", rangeRec.Code, rangeRec.Body.String(), "track")
	}

	// Player partial for specific track points <audio> to ?track=... without <script>.
	playerRec := httptest.NewRecorder()
	srv.ServeHTTP(playerRec, httptest.NewRequest(http.MethodGet, "/ui/player/"+folderBookID+"?track="+url.QueryEscape("02 - Climax.mp3"), nil))
	if playerRec.Code != http.StatusOK {
		t.Fatalf("per-track player partial status = %d, want 200", playerRec.Code)
	}
	pBody, _ := io.ReadAll(playerRec.Body)
	if !strings.Contains(string(pBody), `/api/audio/`+folderBookID+`?track=02%20-%20Climax.mp3`) {
		t.Errorf("player partial missing track audio src:\n%s", string(pBody))
	}
	if strings.Contains(strings.ToLower(string(pBody)), "<script") {
		t.Errorf("per-track player partial must not contain <script> tags")
	}

	// Path traversal in ?track= must be rejected with 400.
	travRec := httptest.NewRecorder()
	srv.ServeHTTP(travRec, httptest.NewRequest(http.MethodGet, "/api/audio/"+folderBookID+"?track="+url.QueryEscape("../SingleFile.m4b"), nil))
	if travRec.Code != http.StatusBadRequest {
		t.Fatalf("traversal ?track= status = %d, want 400", travRec.Code)
	}

	// Single-file book rejects /api/incoming/{id}/tracks with 400.
	singleTrackRec := httptest.NewRecorder()
	srv.ServeHTTP(singleTrackRec, httptest.NewRequest(http.MethodGet, "/api/incoming/"+singleBookID+"/tracks", nil))
	if singleTrackRec.Code != http.StatusBadRequest {
		t.Fatalf("single-file tracks API status = %d, want 400", singleTrackRec.Code)
	}
}
