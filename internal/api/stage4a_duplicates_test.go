package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStage4A_LibraryDuplicatesLensScanAndReadOnlyUI(t *testing.T) {
	t.Parallel()
	srv, st, _ := setupStage3TestServer(t)
	ctx := context.Background()

	ch20 := 20
	ch0 := 0
	one := 1
	bTrue := true
	bFalse := false

	// Seed 1 Tier 1 ASIN duplicate pair and 1 Tier 2 Fuzzy duplicate pair.
	idExactA, _ := identity.NewForgeID()
	idExactB, _ := identity.NewForgeID()
	idFuzzyA, _ := identity.NewForgeID()
	idFuzzyB, _ := identity.NewForgeID()

	for _, b := range []store.Book{
		{
			ForgeID:      idExactA,
			Disposition:  store.DispositionShelved,
			Author:       "Frank Herbert",
			Title:        "Dune",
			Series:       "Dune",
			SeriesIndex:  "1",
			Narrator:     "Scott Brick",
			AudibleASIN:  "B002V1OF70",
			Format:       "m4b",
			BitrateKbps:  128,
			Channels:     2,
			DurationSec:  75600,
			FileSize:     600_000_000,
			HasCover:     &bTrue,
			ChapterCount: &ch20,
			TrackCount:   &one,
			RelativePath: "Frank Herbert/Dune/01 - Dune/Dune.m4b",
		},
		{
			ForgeID:      idExactB,
			Disposition:  store.DispositionShelved,
			Author:       "Frank Herbert",
			Title:        "Dune (Old Rip)",
			AudibleASIN:  "B002V1OF70",
			Format:       "mp3",
			BitrateKbps:  64,
			Channels:     1,
			DurationSec:  75700,
			FileSize:     300_000_000,
			HasCover:     &bFalse,
			ChapterCount: &ch0,
			RelativePath: "Frank Herbert/Dune Old/01.mp3",
		},
		{
			ForgeID:      idFuzzyA,
			Disposition:  store.DispositionShelved,
			Author:       "Andy Weir",
			Title:        "Project Hail Mary",
			Narrator:     "Ray Porter",
			Format:       "m4b",
			BitrateKbps:  128,
			Channels:     2,
			DurationSec:  58000,
			FileSize:     450_000_000,
			HasCover:     &bTrue,
			ChapterCount: &ch20,
			TrackCount:   &one,
			RelativePath: "Andy Weir/Project Hail Mary/Project Hail Mary.m4b",
		},
		{
			ForgeID:      idFuzzyB,
			Disposition:  store.DispositionShelved,
			Author:       "Andy Weir",
			Title:        "Project Hail Mary: A Novel (Unabridged)",
			Format:       "m4b",
			BitrateKbps:  64,
			Channels:     1,
			DurationSec:  58100,
			FileSize:     225_000_000,
			HasCover:     &bTrue,
			ChapterCount: &ch20,
			TrackCount:   &one,
			RelativePath: "Andy Weir/Project Hail Mary (Alt)/Project Hail Mary.m4b",
		},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	// 1. Trigger background library_duplicate_scan via POST /api/library/duplicates/scan.
	scanRec := httptest.NewRecorder()
	srv.ServeHTTP(scanRec, httptest.NewRequest(http.MethodPost, "/api/library/duplicates/scan", nil))
	if scanRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/library/duplicates/scan status = %d, want 202 (body=%s)", scanRec.Code, scanRec.Body.String())
	}
	var scanResp struct {
		Job struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"job"`
	}
	if err := json.Unmarshal(scanRec.Body.Bytes(), &scanResp); err != nil {
		t.Fatalf("decode scan response: %v", err)
	}
	if scanResp.Job.Type != string(store.JobTypeLibraryDuplicateScan) {
		t.Fatalf("job type = %q, want %q", scanResp.Job.Type, store.JobTypeLibraryDuplicateScan)
	}

	// Wait for background duplicate scan job to finish.
	deadline := time.Now().Add(10 * time.Second)
	var finalJob store.Job
	for time.Now().Before(deadline) {
		j, err := st.GetJob(ctx, scanResp.Job.ID)
		if err == nil && (j.Status == store.JobStatusDone || j.Status == store.JobStatusFailed) {
			finalJob = j
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalJob.Status != store.JobStatusDone {
		t.Fatalf("duplicate scan job status = %q, want done", finalJob.Status)
	}

	// 2. GET /library?lens=duplicates renders comparison cards, Recommended Keep, Play & Inspect,
	// keeps #mini-player outside </main>, and includes ZERO destructive Stage 4B disposition buttons.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/library?lens=duplicates", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=duplicates status = %d, want 200", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, want := range []string{
		`data-active-lens="duplicates"`,
		`Run Scan`,
		`Exact / ASIN`,
		`Fuzzy`,
		`★ Recommended Keep`,
		`Dune`,
		`Project Hail Mary`,
		`openPlayer('` + idExactA + `')`,
		`hx-get="/ui/books/` + idExactA + `/modal?tab=library&amp;mode=edit"`,
		`Last scan:`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /library?lens=duplicates missing %q", want)
		}
	}
	for _, forbidden := range []string{`Archive Loser`, `Delete Loser`, `Keep Both`, `Move to Holding`, `Transplant`} {
		if strings.Contains(html, forbidden) {
			t.Errorf("Stage 4A read-only lens must not render disposition control %q", forbidden)
		}
	}
	if strings.Index(html, `</main>`) > strings.Index(html, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player strictly outside </main>")
	}

	// 3. Tier filtering on HTMX list endpoint (?tier=exact vs ?tier=fuzzy).
	exactRec := httptest.NewRecorder()
	srv.ServeHTTP(exactRec, httptest.NewRequest(http.MethodGet, "/ui/library/duplicates/list?tier=exact", nil))
	if exactRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/library/duplicates/list?tier=exact status = %d", exactRec.Code)
	}
	exactHTML := exactRec.Body.String()
	if !strings.Contains(exactHTML, "Dune") || strings.Contains(exactHTML, "Project Hail Mary") {
		t.Errorf("tier=exact filter mismatch")
	}

	fuzzyRec := httptest.NewRecorder()
	srv.ServeHTTP(fuzzyRec, httptest.NewRequest(http.MethodGet, "/ui/library/duplicates/list?tier=fuzzy", nil))
	if fuzzyRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/library/duplicates/list?tier=fuzzy status = %d", fuzzyRec.Code)
	}
	fuzzyHTML := fuzzyRec.Body.String()
	if !strings.Contains(fuzzyHTML, "Project Hail Mary") || strings.Contains(fuzzyHTML, "Dune") {
		t.Errorf("tier=fuzzy filter mismatch")
	}

	// 4. REST JSON API GET /api/library/duplicates returns summary counts and filtered groups.
	apiRec := httptest.NewRecorder()
	srv.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/library/duplicates?tier=exact", nil))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/duplicates status = %d", apiRec.Code)
	}
	var apiResp struct {
		Summary struct {
			TotalGroups int `json:"total_groups"`
			ExactGroups int `json:"exact_groups"`
			FuzzyGroups int `json:"fuzzy_groups"`
		} `json:"summary"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &apiResp); err != nil {
		t.Fatalf("decode /api/library/duplicates: %v", err)
	}
	if apiResp.Summary.TotalGroups != 2 || apiResp.Summary.ExactGroups != 1 || apiResp.Summary.FuzzyGroups != 1 || apiResp.Count != 1 {
		t.Fatalf("unexpected /api/library/duplicates response: %+v", apiResp)
	}

	// 5. HTMX POST /ui/library/duplicates/scan returns ok notice + OOB nav pill update.
	uiScanRec := httptest.NewRecorder()
	srv.ServeHTTP(uiScanRec, httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/scan", nil))
	if uiScanRec.Code != http.StatusOK || !strings.Contains(uiScanRec.Body.String(), "library duplicate scan job #") {
		t.Fatalf("POST /ui/library/duplicates/scan unexpected: code=%d body=%s", uiScanRec.Code, uiScanRec.Body.String())
	}
}
