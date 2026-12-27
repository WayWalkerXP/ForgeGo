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
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupStage6TestServer(t *testing.T, audibleSrvURL string) (*api.Server, *store.Store) {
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
		Audible: config.AudibleConfig{
			Enabled: true,
			Region:  audible.RegionUS,
		},
	}

	audClient := audible.NewClient(audible.ClientOptions{
		Store:              st,
		DefaultRegion:      audible.RegionUS,
		MinRequestInterval: -1,
		RequestTimeout:     5 * time.Second,
		BaseURLOverrides: map[string]string{
			audible.RegionUS: audibleSrvURL,
			audible.RegionUK: audibleSrvURL,
		},
	})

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
		Config:  cfg,
		Store:   st,
		Runner:  runner,
		Bus:     bus,
		Audible: audClient,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, st
}

func waitForJobTerminal(t *testing.T, st *store.Store, jobID int64) store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := st.GetJob(context.Background(), jobID)
		if err == nil && (j.Status == store.JobStatusDone || j.Status == store.JobStatusFailed || j.Status == store.JobStatusCancelled) {
			return j
		}
		time.Sleep(15 * time.Millisecond)
	}
	j, _ := st.GetJob(context.Background(), jobID)
	t.Fatalf("timed out waiting for job #%d to complete (last status=%s)", jobID, j.Status)
	return j
}

func TestStage6_WatchlistCheckWatchedFaultIsolationOverrideAndIgnore(t *testing.T) {
	t.Parallel()

	// Mock Audible API:
	//  - "The Expanse" (B008Y45GCQ): succeeds with Book 1 (owned), Book 2 (missing released), Book 3 (UPCOMING 2099).
	//  - "Broken Series" (B00BROKEN1): returns HTTP 500 to verify per-series fault isolation during Check Watched!
	//  - "Cradle" (B07GVRN95T): unwatched series used to test single-series "Check Now" and manual override.
	audSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1.0/catalog/products/B073H9PF2D":
			_, _ = w.Write([]byte(`{"product":{"asin":"B073H9PF2D","title":"Leviathan Wakes","series":[{"asin":"B008Y45GCQ","title":"The Expanse","sequence":"1"}]}}`))
		case "/1.0/catalog/products/B008Y45GCQ":
			_, _ = w.Write([]byte(`{"product":{"asin":"B008Y45GCQ","title":"The Expanse","relationships":[
				{"asin":"B073H9PF2D","relationship_type":"series","relationship_to_product":"child","sequence":"1"},
				{"asin":"B0085SE64S","relationship_type":"series","relationship_to_product":"child","sequence":"2"},
				{"asin":"B09FUTUR99","relationship_type":"series","relationship_to_product":"child","sequence":"3"}
			]}}`))
		case "/1.0/catalog/products/B00BROKEN1":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream failure"}`))
		case "/1.0/catalog/products/B07CRADLE1":
			_, _ = w.Write([]byte(`{"product":{"asin":"B07CRADLE1","title":"Unsouled","series":[{"asin":"B07GVRN95T","title":"Cradle","sequence":"1"}]}}`))
		case "/1.0/catalog/products/B07GVRN95T":
			_, _ = w.Write([]byte(`{"product":{"asin":"B07GVRN95T","title":"Cradle","relationships":[
				{"asin":"B07CRADLE1","relationship_type":"series","relationship_to_product":"child","sequence":"1"},
				{"asin":"B07CRADLE2","relationship_type":"series","relationship_to_product":"child","sequence":"2"}
			]}}`))
		case "/1.0/catalog/products":
			asins := r.URL.Query().Get("asins")
			var prods []map[string]any
			for _, a := range strings.Split(asins, ",") {
				switch a {
				case "B073H9PF2D":
					prods = append(prods, map[string]any{"asin": "B073H9PF2D", "title": "Leviathan Wakes", "release_date": "2011-06-02", "runtime_length_min": 1200, "narrators": []map[string]string{{"name": "Jefferson Mays"}}, "series": []map[string]string{{"asin": "B008Y45GCQ", "sequence": "1"}}})
				case "B0085SE64S":
					prods = append(prods, map[string]any{"asin": "B0085SE64S", "title": "Caliban's War", "release_date": "2012-06-25", "runtime_length_min": 1240, "narrators": []map[string]string{{"name": "Jefferson Mays"}}, "series": []map[string]string{{"asin": "B008Y45GCQ", "sequence": "2"}}})
				case "B09FUTUR99":
					prods = append(prods, map[string]any{"asin": "B09FUTUR99", "title": "Future Expanse", "release_date": "2099-05-01", "runtime_length_min": 900, "narrators": []map[string]string{{"name": "Jefferson Mays"}}, "series": []map[string]string{{"asin": "B008Y45GCQ", "sequence": "3"}}})
				case "B07CRADLE1":
					prods = append(prods, map[string]any{"asin": "B07CRADLE1", "title": "Unsouled", "release_date": "2016-06-14", "runtime_length_min": 540, "narrators": []map[string]string{{"name": "Travis Baldree"}}, "series": []map[string]string{{"asin": "B07GVRN95T", "sequence": "1"}}})
				case "B07CRADLE2":
					prods = append(prods, map[string]any{"asin": "B07CRADLE2", "title": "Soulsmith", "release_date": "2016-09-29", "runtime_length_min": 560, "narrators": []map[string]string{{"name": "Travis Baldree"}}, "series": []map[string]string{{"asin": "B07GVRN95T", "sequence": "2"}}})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"products": prods})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer audSrv.Close()

	srv, st := setupStage6TestServer(t, audSrv.URL)
	ctx := context.Background()

	idExp, _ := identity.NewForgeID()
	idBrk, _ := identity.NewForgeID()
	idCrd, _ := identity.NewForgeID()
	for _, b := range []store.Book{
		{ForgeID: idExp, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Leviathan Wakes", Series: "The Expanse", SeriesIndex: "1", AudibleASIN: "B073H9PF2D", Format: "m4b", RelativePath: "Corey/Expanse/01.m4b"},
		{ForgeID: idBrk, Disposition: store.DispositionShelved, Author: "Faulty Author", Title: "Broken Book 1", Series: "Broken Series", SeriesIndex: "1", Format: "m4b", RelativePath: "Faulty/Broken/01.m4b"},
		{ForgeID: idCrd, Disposition: store.DispositionShelved, Author: "Will Wight", Title: "Unsouled", Series: "Cradle", SeriesIndex: "1", AudibleASIN: "B07CRADLE1", Format: "m4b", RelativePath: "Wight/Cradle/01.m4b"},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	expKey := store.EncodeSeriesURLKey("the expanse")
	brkKey := store.EncodeSeriesURLKey("broken series")
	crdKey := store.EncodeSeriesURLKey("cradle")

	// 1. Watch "The Expanse" via UI toggle, and watch "Broken Series" + override its ID to B00BROKEN1 via REST API.
	watchReq := httptest.NewRequest(http.MethodPost, "/ui/library/series/"+expKey+"/watch", strings.NewReader("watched=true"))
	watchReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	watchRec := httptest.NewRecorder()
	srv.ServeHTTP(watchRec, watchReq)
	if watchRec.Code != http.StatusOK || !strings.Contains(watchRec.Body.String(), "Watching") {
		t.Fatalf("POST UI watch failed: status=%d", watchRec.Code)
	}

	apiWatchRec := httptest.NewRecorder()
	srv.ServeHTTP(apiWatchRec, httptest.NewRequest(http.MethodPost, "/api/library/series/"+brkKey+"/watch", bytes.NewBufferString(`{"watched":true}`)))
	if apiWatchRec.Code != http.StatusOK {
		t.Fatalf("POST API watch failed: status=%d body=%s", apiWatchRec.Code, apiWatchRec.Body.String())
	}

	apiOvRec := httptest.NewRecorder()
	srv.ServeHTTP(apiOvRec, httptest.NewRequest(http.MethodPost, "/api/library/series/"+brkKey+"/audible-id", bytes.NewBufferString(`{"audible_series_id":"B00BROKEN1","audible_region":"us"}`)))
	if apiOvRec.Code != http.StatusOK {
		t.Fatalf("POST API audible-id override failed: status=%d body=%s", apiOvRec.Code, apiOvRec.Body.String())
	}

	// 2. Trigger batch "Check Watched" via REST /api/library/series/sync -> waits for completion.
	syncRec := httptest.NewRecorder()
	srv.ServeHTTP(syncRec, httptest.NewRequest(http.MethodPost, "/api/library/series/sync", bytes.NewBufferString(`{}`)))
	if syncRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/library/series/sync status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}
	var syncResp struct {
		Job store.Job `json:"job"`
	}
	if err := json.Unmarshal(syncRec.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("decode sync response: %v", err)
	}
	doneJob := waitForJobTerminal(t, st, syncResp.Job.ID)
	if doneJob.Status != store.JobStatusDone {
		t.Fatalf("expected batch Check Watched job to succeed with per-series fault isolation, got status=%s err=%v", doneJob.Status, doneJob.Error)
	}

	// Verify per-series fault isolation:
	//  - Broken Series recorded last_error
	//  - The Expanse succeeded (1 missing released + 1 upcoming)
	//  - Unwatched Cradle was NOT checked during Check Watched!
	brkWatch, err := st.GetSeriesWatch(ctx, "broken series")
	if err != nil || brkWatch.LastError == "" {
		t.Fatalf("expected Broken Series last_error populated, got watch=%+v err=%v", brkWatch, err)
	}
	if _, err := st.GetSeriesWatch(ctx, "cradle"); err == nil {
		t.Errorf("unwatched series Cradle should NOT have been checked during batch Check Watched")
	}

	// 3. Verify Library Series page shows Stage 6 chips, badges, Check Watched, and #mini-player outside </main>.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/library?lens=series", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=series status=%d", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`Watched`,
		`Missing / New Releases`,
		`Check Watched`,
		`1 missing on Audible`,
		`1 upcoming`,
		`Sync error`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("GET /library?lens=series missing %q", want)
		}
	}
	if strings.Index(pageHTML, `</main>`) > strings.Index(pageHTML, `<div id="mini-player"></div>`) {
		t.Error("#mini-player must stay strictly outside </main>")
	}

	// Verify Missing / New Releases chip filter returns The Expanse only.
	missListRec := httptest.NewRecorder()
	srv.ServeHTTP(missListRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?status=missing", nil))
	if missListRec.Code != http.StatusOK || !strings.Contains(missListRec.Body.String(), "The Expanse") || strings.Contains(missListRec.Body.String(), "Cradle") {
		t.Errorf("status=missing filter mismatch")
	}

	// 4. Verify expanded series view shows Audible strip, Caliban's War (Missing), Future Expanse (UPCOMING), and outbound link.
	expBooksRec := httptest.NewRecorder()
	srv.ServeHTTP(expBooksRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/"+expKey+"/books", nil))
	if expBooksRec.Code != http.StatusOK {
		t.Fatalf("GET Expanse books status=%d", expBooksRec.Code)
	}
	expHTML := expBooksRec.Body.String()
	for _, want := range []string{
		`B008Y45GCQ`,
		`Caliban&#39;s War`,
		`Future Expanse`,
		`UPCOMING`,
		`https://www.audible.com/pd/B0085SE64S`,
		`Override ID`,
		`Check Now`,
	} {
		if !strings.Contains(expHTML, want) {
			t.Errorf("expanded Expanse missing %q", want)
		}
	}

	// 5. Ignore & Un-ignore Caliban's War via UI endpoints.
	ignForm := url.Values{"entry_key": {"B0085SE64S"}, "open": {expKey}}
	ignReq := httptest.NewRequest(http.MethodPost, "/ui/library/series/"+expKey+"/ignore", strings.NewReader(ignForm.Encode()))
	ignReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ignRec := httptest.NewRecorder()
	srv.ServeHTTP(ignRec, ignReq)
	if ignRec.Code != http.StatusOK || strings.Contains(ignRec.Body.String(), "1 missing on Audible") {
		t.Fatalf("expected Caliban's War ignored and missing count cleared: status=%d", ignRec.Code)
	}

	// Show ignored=1 reveals Caliban's War with Un-ignore button.
	showIgnRec := httptest.NewRecorder()
	srv.ServeHTTP(showIgnRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/"+expKey+"/books?ignored=1", nil))
	if showIgnRec.Code != http.StatusOK || !strings.Contains(showIgnRec.Body.String(), "Un-ignore") {
		t.Fatalf("expected Un-ignore button when ignored=1")
	}

	// Un-ignore via REST DELETE restores missing entry.
	unignRec := httptest.NewRecorder()
	srv.ServeHTTP(unignRec, httptest.NewRequest(http.MethodDelete, "/api/library/series/"+expKey+"/ignore?entry_key=B0085SE64S", nil))
	if unignRec.Code != http.StatusOK {
		t.Fatalf("DELETE ignore status=%d", unignRec.Code)
	}
	afterUnign, _ := st.GetSeriesDetailWithOptions(ctx, "the expanse", store.SeriesDetailOptions{})
	if afterUnign.Summary.AudibleMissingCount != 1 {
		t.Fatalf("expected missing count restored to 1 after un-ignore, got %d", afterUnign.Summary.AudibleMissingCount)
	}

	// 6. Single-series "Check Now" works even on unwatched Cradle!
	chkRec := httptest.NewRecorder()
	srv.ServeHTTP(chkRec, httptest.NewRequest(http.MethodPost, "/api/library/series/"+crdKey+"/check", nil))
	if chkRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/library/series/{cradle}/check status=%d body=%s", chkRec.Code, chkRec.Body.String())
	}
	var chkResp struct {
		Job store.Job `json:"job"`
	}
	_ = json.Unmarshal(chkRec.Body.Bytes(), &chkResp)
	waitForJobTerminal(t, st, chkResp.Job.ID)

	crdDet, err := st.GetSeriesDetailWithOptions(ctx, "cradle", store.SeriesDetailOptions{})
	if err != nil || crdDet.Summary.AudibleSeriesID != "B07GVRN95T" || crdDet.Summary.AudibleMissingCount != 1 {
		t.Fatalf("expected unwatched Cradle synced via Check Now with 1 missing (Soulsmith), got %+v err=%v", crdDet.Summary, err)
	}

	// 7. UI Reset of Audible Series ID clears linked ID and cached entries.
	rstForm := url.Values{"reset": {"true"}, "open": {crdKey}}
	rstReq := httptest.NewRequest(http.MethodPost, "/ui/library/series/"+crdKey+"/audible-id", strings.NewReader(rstForm.Encode()))
	rstReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rstRec := httptest.NewRecorder()
	srv.ServeHTTP(rstRec, rstReq)
	if rstRec.Code != http.StatusOK || !strings.Contains(rstRec.Body.String(), "Reset Audible Series ID") {
		t.Fatalf("UI reset audible-id failed: status=%d", rstRec.Code)
	}
	crdWatchAfterReset, _ := st.GetSeriesWatch(ctx, "cradle")
	if crdWatchAfterReset.AudibleSeriesID != "" {
		t.Errorf("expected AudibleSeriesID cleared after reset, got %q", crdWatchAfterReset.AudibleSeriesID)
	}
}
