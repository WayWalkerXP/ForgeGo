package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupStage4BTestServer(t *testing.T) (*api.Server, *store.Store, string, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	dupDir := filepath.Join(base, "duplicates")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, dupDir, libDir, stateDir} {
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
			IncomingDir:   inDir,
			OutputDir:     outDir,
			ArchiveDir:    archDir,
			DuplicatesDir: dupDir,
			LibraryDir:    libDir,
			StateDir:      stateDir,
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
	return srv, st, libDir, dupDir, archDir
}

func runStage4BScanAndWait(t *testing.T, srv *api.Server, st *store.Store) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/library/duplicates/scan", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/library/duplicates/scan status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Job struct {
			ID int64 `json:"id"`
		} `json:"job"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode scan job: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := st.GetJob(context.Background(), resp.Job.ID)
		if err == nil && (j.Status == store.JobStatusDone || j.Status == store.JobStatusFailed) {
			if j.Status != store.JobStatusDone {
				errMsg := ""
				if j.Error != nil {
					errMsg = *j.Error
				}
				t.Fatalf("duplicate scan job failed: %s", errMsg)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for duplicate scan job #%d", resp.Job.ID)
}

func makeSmallM4B(t *testing.T, fullPath, author, title string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "1",
		"-c:a", "aac", "-b:a", "64k",
		"-metadata", "artist=" + author,
		"-metadata", "album_artist=" + author,
		"-metadata", "album=" + title,
		"-metadata", "title=" + title,
		"-f", "ipod", fullPath,
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg(%s): %v (%s)", fullPath, err, string(out))
	}
}

func TestStage4B_DuplicateDispositionUIAndIgnoredView(t *testing.T) {
	t.Parallel()
	srv, st, libDir, dupDir, archDir := setupStage4BTestServer(t)
	ctx := context.Background()

	ch20 := 20
	ch0 := 0
	bTrue := true
	bFalse := false

	// Group 1 (Dune): will test Move to Holding (Duplicates) via HTMX UI.
	idDuneW, _ := identity.NewForgeID()
	idDuneL, _ := identity.NewForgeID()
	duneWRel := "Frank Herbert/Dune/Dune.m4b"
	duneLRel := "Frank Herbert/Dune Old/Dune.m4b"
	for _, rel := range []string{duneWRel, duneLRel} {
		full := filepath.Join(libDir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte("dune-data"), 0o644)
	}

	// Group 2 (Hobbit): will test Swap Keep + Ignore + Ignored chip view + Un-ignore.
	idHobW, _ := identity.NewForgeID()
	idHobL, _ := identity.NewForgeID()
	hobWRel := "J. R. R. Tolkien/The Hobbit/The Hobbit.m4b"
	hobLRel := "J. R. R. Tolkien/The Hobbit Alt/The Hobbit.m4b"
	for _, rel := range []string{hobWRel, hobLRel} {
		full := filepath.Join(libDir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte("hobbit-data"), 0o644)
	}

	// Group 3 (Ender): will test Delete confirmation modal & permanent delete from Duplicates.
	idEndW, _ := identity.NewForgeID()
	idEndL, _ := identity.NewForgeID()
	endWRel := "Orson Scott Card/Ender's Game/Ender's Game.m4b"
	endLRel := "Orson Scott Card/Ender's Game Old/Ender's Game.m4b"
	for _, rel := range []string{endWRel, endLRel} {
		full := filepath.Join(libDir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte("ender-data"), 0o644)
	}

	for _, b := range []store.Book{
		{ForgeID: idDuneW, Disposition: store.DispositionShelved, Author: "Frank Herbert", Title: "Dune", AudibleASIN: "B002V1OF70", Format: "m4b", BitrateKbps: 128, DurationSec: 75600, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: duneWRel},
		{ForgeID: idDuneL, Disposition: store.DispositionShelved, Author: "Frank Herbert", Title: "Dune (Old)", AudibleASIN: "B002V1OF70", Format: "m4b", BitrateKbps: 64, DurationSec: 75610, ChapterCount: &ch0, HasCover: &bFalse, RelativePath: duneLRel},
		{ForgeID: idHobW, Disposition: store.DispositionShelved, Author: "J. R. R. Tolkien", Title: "The Hobbit", AudibleASIN: "B0099RKI5W", Format: "m4b", BitrateKbps: 128, DurationSec: 40000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: hobWRel},
		{ForgeID: idHobL, Disposition: store.DispositionShelved, Author: "J. R. R. Tolkien", Title: "The Hobbit (Alt)", AudibleASIN: "B0099RKI5W", Format: "m4b", BitrateKbps: 64, DurationSec: 40010, ChapterCount: &ch0, HasCover: &bFalse, RelativePath: hobLRel},
		{ForgeID: idEndW, Disposition: store.DispositionShelved, Author: "Orson Scott Card", Title: "Ender's Game", AudibleASIN: "B002V5A12Y", Format: "m4b", BitrateKbps: 128, DurationSec: 43000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: endWRel},
		{ForgeID: idEndL, Disposition: store.DispositionShelved, Author: "Orson Scott Card", Title: "Ender's Game (Old)", AudibleASIN: "B002V5A12Y", Format: "m4b", BitrateKbps: 64, DurationSec: 43010, ChapterCount: &ch0, HasCover: &bFalse, RelativePath: endLRel},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	runStage4BScanAndWait(t, srv, st)

	groups, _, err := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if err != nil || len(groups) != 3 {
		t.Fatalf("expected 3 duplicate groups, got %d err=%v", len(groups), err)
	}
	groupByMember := func(id string) int64 {
		for _, g := range groups {
			for _, m := range g.Members {
				if m.Book.ForgeID == id {
					return g.ID
				}
			}
		}
		t.Fatalf("no group found containing %s", id)
		return 0
	}
	duneGroupID := groupByMember(idDuneW)
	hobGroupID := groupByMember(idHobW)
	endGroupID := groupByMember(idEndW)

	// 1. GET /library?lens=duplicates renders Stage 4B controls and keeps #mini-player outside </main>.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/library?lens=duplicates", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=duplicates status=%d", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`Move to Holding (Duplicates)`,
		`Pull Metadata/Cover…`,
		`Delete…`,
		`Set as Keep`,
		`Not Duplicates`,
		`tier=ignored`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("GET /library?lens=duplicates missing %q", want)
		}
	}
	if strings.Index(pageHTML, `</main>`) > strings.Index(pageHTML, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player strictly outside </main>")
	}

	// 2. HTMX Move to Holding (Duplicates) for Dune loser.
	mvForm := url.Values{
		"winner_id": {idDuneW},
		"loser_id":  {idDuneL},
		"tier":      {"all"},
	}
	mvReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/groups/"+strconv.FormatInt(duneGroupID, 10)+"/move-holding", strings.NewReader(mvForm.Encode()))
	mvReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mvRec := httptest.NewRecorder()
	srv.ServeHTTP(mvRec, mvReq)
	if mvRec.Code != http.StatusOK {
		t.Fatalf("POST move-holding UI status=%d body=%s", mvRec.Code, mvRec.Body.String())
	}
	if !strings.Contains(mvRec.Body.String(), `Holding -&gt; Duplicates`) || !strings.Contains(mvRec.Body.String(), `id="nav-pill-archive"`) {
		t.Errorf("expected toast + OOB nav pill update in move-holding response")
	}
	if _, err := os.Stat(filepath.Join(dupDir, "Dune.m4b")); err != nil {
		t.Errorf("expected Dune.m4b in duplicates_dir, err=%v", err)
	}
	if entries, _ := os.ReadDir(archDir); len(entries) != 0 {
		t.Errorf("archive_dir must remain empty, found %d", len(entries))
	}

	// 3. HTMX Swap Keep + Ignore on Hobbit group -> verify Ignored (1) view & REST API -> Un-ignore.
	recForm := url.Values{"winner_id": {idHobL}, "tier": {"all"}}
	recReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/groups/"+strconv.FormatInt(hobGroupID, 10)+"/recommend", strings.NewReader(recForm.Encode()))
	recReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recRes := httptest.NewRecorder()
	srv.ServeHTTP(recRes, recReq)
	if recRes.Code != http.StatusOK {
		t.Fatalf("POST recommend UI status=%d", recRes.Code)
	}
	if g, err := st.GetDuplicateGroup(ctx, hobGroupID); err != nil || g.RecommendedBookID != idHobL {
		t.Fatalf("expected hobbit group recommended=%s, got %q err=%v", idHobL, g.RecommendedBookID, err)
	}

	ignForm := url.Values{"tier": {"all"}}
	ignReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/groups/"+strconv.FormatInt(hobGroupID, 10)+"/ignore", strings.NewReader(ignForm.Encode()))
	ignReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ignRec := httptest.NewRecorder()
	srv.ServeHTTP(ignRec, ignReq)
	if ignRec.Code != http.StatusOK || !strings.Contains(ignRec.Body.String(), "Not Duplicates") {
		t.Fatalf("POST ignore UI unexpected: code=%d", ignRec.Code)
	}

	// GET /library?lens=duplicates&tier=ignored renders the ignored pair + Un-ignore button.
	ignPage := httptest.NewRecorder()
	srv.ServeHTTP(ignPage, httptest.NewRequest(http.MethodGet, "/library?lens=duplicates&tier=ignored", nil))
	if ignPage.Code != http.StatusOK {
		t.Fatalf("GET ignored view status=%d", ignPage.Code)
	}
	if !strings.Contains(ignPage.Body.String(), "The Hobbit") || !strings.Contains(ignPage.Body.String(), "Un-ignore") {
		t.Errorf("ignored view missing pair or Un-ignore button")
	}

	// REST GET /api/library/duplicates?tier=ignored returns ignored_pairs list and summary.ignored_pairs=1.
	apiIgn := httptest.NewRecorder()
	srv.ServeHTTP(apiIgn, httptest.NewRequest(http.MethodGet, "/api/library/duplicates?tier=ignored", nil))
	if apiIgn.Code != http.StatusOK {
		t.Fatalf("GET /api/library/duplicates?tier=ignored status=%d", apiIgn.Code)
	}
	var ignPayload struct {
		Summary struct {
			IgnoredPairs int `json:"ignored_pairs"`
		} `json:"summary"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(apiIgn.Body.Bytes(), &ignPayload); err != nil {
		t.Fatalf("decode ignored API: %v", err)
	}
	if ignPayload.Summary.IgnoredPairs != 1 || ignPayload.Count != 1 {
		t.Fatalf("unexpected ignored API response: %+v", ignPayload)
	}

	// Un-ignore via HTMX UI.
	unignForm := url.Values{"book_id_a": {idHobW}, "book_id_b": {idHobL}}
	unignReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/ignored/unignore", strings.NewReader(unignForm.Encode()))
	unignReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	unignRec := httptest.NewRecorder()
	srv.ServeHTTP(unignRec, unignReq)
	if unignRec.Code != http.StatusOK {
		t.Fatalf("POST unignore UI status=%d", unignRec.Code)
	}
	if c, _ := st.CountIgnoredDuplicatePairs(ctx); c != 0 {
		t.Fatalf("expected 0 ignored pairs after unignore, got %d", c)
	}

	// 4. Delete confirm modal + permanent delete from Duplicates lens for Ender's Game loser.
	delModalURL := "/ui/books/" + idEndL + "/delete-confirm?tab=library&from=duplicates&group_id=" + strconv.FormatInt(endGroupID, 10) + "&winner_id=" + idEndW
	delModalRec := httptest.NewRecorder()
	srv.ServeHTTP(delModalRec, httptest.NewRequest(http.MethodGet, delModalURL, nil))
	if delModalRec.Code != http.StatusOK {
		t.Fatalf("GET delete-confirm status=%d", delModalRec.Code)
	}
	if !strings.Contains(delModalRec.Body.String(), `name="from" value="duplicates"`) ||
		!strings.Contains(delModalRec.Body.String(), `name="dup_group_id" value="`+strconv.FormatInt(endGroupID, 10)+`"`) {
		t.Errorf("delete-confirm modal missing duplicates hidden fields")
	}

	delForm := url.Values{
		"tab":          {"library"},
		"from":         {"duplicates"},
		"dup_group_id": {strconv.FormatInt(endGroupID, 10)},
		"dup_winner_id": {idEndW},
	}
	delReq := httptest.NewRequest(http.MethodPost, "/ui/books/"+idEndL+"/delete-file", strings.NewReader(delForm.Encode()))
	delReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("POST delete-file from duplicates status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(libDir, endLRel)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected deleted loser removed from disk, stat err=%v", err)
	}
	if _, err := st.GetBook(ctx, idEndL); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expected deleted loser removed from SQLite, err=%v", err)
	}
	if c, _ := st.CountDuplicateGroups(ctx); c.TotalOpen != 0 {
		t.Errorf("expected 0 open groups remaining, got %d", c.TotalOpen)
	}
}

func TestStage4B_TransplantModalAndRESTEndpoints(t *testing.T) {
	t.Parallel()
	srv, st, libDir, dupDir, _ := setupStage4BTestServer(t)
	ctx := context.Background()

	idW, _ := identity.NewForgeID()
	idL, _ := identity.NewForgeID()
	wRel := "Author T/Test Book/Test Book.m4b"
	lRel := "Author T/Test Series/01 - Test Book/Test Book.m4b"
	makeSmallM4B(t, filepath.Join(libDir, wRel), "Author T", "Test Book")
	makeSmallM4B(t, filepath.Join(libDir, lRel), "Author T", "Test Book")

	ch10 := 10
	ch0 := 0
	for _, b := range []store.Book{
		{ForgeID: idW, Disposition: store.DispositionShelved, Author: "Author T", Title: "Test Book", AudibleASIN: "B0TRANSPLNT", Format: "m4b", BitrateKbps: 128, DurationSec: 10000, ChapterCount: &ch10, RelativePath: wRel},
		{ForgeID: idL, Disposition: store.DispositionShelved, Author: "Author T", Title: "Test Book", Series: "Test Series", SeriesIndex: "1", Narrator: "Narrator T", AudibleASIN: "B0TRANSPLNT", Format: "m4b", BitrateKbps: 64, DurationSec: 10000, ChapterCount: &ch0, RelativePath: lRel},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatal(err)
		}
	}

	runStage4BScanAndWait(t, srv, st)
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if len(groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(groups))
	}
	gid := strconv.FormatInt(groups[0].ID, 10)

	// GET transplant modal renders side-by-side comparison.
	modRec := httptest.NewRecorder()
	srv.ServeHTTP(modRec, httptest.NewRequest(http.MethodGet, "/ui/library/duplicates/groups/"+gid+"/transplant?winner_id="+idW+"&loser_id="+idL+"&tier=all", nil))
	if modRec.Code != http.StatusOK || !strings.Contains(modRec.Body.String(), "Pull Metadata / Cover") || !strings.Contains(modRec.Body.String(), "Narrator T") {
		t.Fatalf("GET transplant modal unexpected: code=%d", modRec.Code)
	}

	// Execute transplant via REST API.
	body, _ := json.Marshal(map[string]any{
		"winner_id":          idW,
		"loser_id":           idL,
		"pull_metadata":      true,
		"overwrite_existing": true,
		"pull_cover":         false,
		"dispose_action":     "holding",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/library/duplicates/groups/"+gid+"/transplant", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/library/duplicates/groups/%s/transplant status=%d body=%s", gid, rec.Code, rec.Body.String())
	}

	updatedW, err := st.GetBook(ctx, idW)
	if err != nil {
		t.Fatalf("GetBook(winner): %v", err)
	}
	if updatedW.Series != "Test Series" || updatedW.Narrator != "Narrator T" {
		t.Errorf("winner metadata not updated: series=%q narrator=%q", updatedW.Series, updatedW.Narrator)
	}
	if _, err := os.Stat(filepath.Join(dupDir, "Test Book.m4b")); err != nil {
		t.Errorf("loser not moved to duplicates_dir: %v", err)
	}

	// Test DELETE /api/library/duplicates/ignored removes an ignored pair cleanly.
	idOther, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      idOther,
		Disposition:  store.DispositionShelved,
		Author:       "Author T",
		Title:        "Companion Book",
		Format:       "m4b",
		RelativePath: "Author T/Companion Book/Companion Book.m4b",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddIgnoredDuplicatePair(ctx, idW, idOther); err != nil {
		t.Fatalf("AddIgnoredDuplicatePair: %v", err)
	}
	if c, _ := st.CountIgnoredDuplicatePairs(ctx); c != 1 {
		t.Fatalf("expected 1 ignored pair before DELETE, got %d", c)
	}
	delIgnReq := httptest.NewRequest(http.MethodDelete, "/api/library/duplicates/ignored?book_id_a="+idW+"&book_id_b="+idOther, nil)
	delIgnRec := httptest.NewRecorder()
	srv.ServeHTTP(delIgnRec, delIgnReq)
	if delIgnRec.Code != http.StatusOK {
		t.Errorf("DELETE /api/library/duplicates/ignored status=%d, want 200", delIgnRec.Code)
	}
	if c, _ := st.CountIgnoredDuplicatePairs(ctx); c != 0 {
		t.Errorf("expected 0 ignored pairs after DELETE, got %d", c)
	}
}
