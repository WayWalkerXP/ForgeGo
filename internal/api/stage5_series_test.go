package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStage5_SeriesLensEndpointsExpansionNovellaToggleAndInlineEditRefresh(t *testing.T) {
	t.Parallel()
	srv, st, libDir := setupStage3TestServer(t)
	ctx := context.Background()

	ch20 := 20
	bTrue := true

	// 1. Complete series using an omnibus ("1-3") + "4".
	idCradleOmn, _ := identity.NewForgeID()
	idCradle4, _ := identity.NewForgeID()

	// 2. Gapped series ("The Expanse"): prequel #0, Book 1, duplicate Book 2 (standard + dramatized),
	// novella #2.5, missing Book 3, Book 4, and an unnumbered real M4B that we'll fix inline to #3!
	idExp0, _ := identity.NewForgeID()
	idExp1, _ := identity.NewForgeID()
	idExp2Std, _ := identity.NewForgeID()
	idExp2Dram, _ := identity.NewForgeID()
	idExp25, _ := identity.NewForgeID()
	idExp4, _ := identity.NewForgeID()
	idExpUnnum, _ := identity.NewForgeID()

	unnumRel := "James S. A. Corey/The Expanse/Abaddon's Gate.m4b"
	makeSmallM4B(t, filepath.Join(libDir, unnumRel), "James S. A. Corey", "Abaddon's Gate")

	// 3. Unnumbered-only series.
	idAnth, _ := identity.NewForgeID()

	for _, b := range []store.Book{
		{ForgeID: idCradleOmn, Disposition: store.DispositionShelved, Author: "Will Wight", Title: "Cradle Foundation", Series: "Cradle", SeriesIndex: "Books 1-3", Format: "m4b", BitrateKbps: 128, DurationSec: 90000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: "Will Wight/Cradle/Foundation.m4b"},
		{ForgeID: idCradle4, Disposition: store.DispositionShelved, Author: "Will Wight", Title: "Skysworn", Series: "Cradle", SeriesIndex: "4", Format: "m4b", BitrateKbps: 128, DurationSec: 30000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: "Will Wight/Cradle/Skysworn.m4b"},

		{ForgeID: idExp0, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Drive", Series: "The Expanse", SeriesIndex: "0", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 64, DurationSec: 3600, RelativePath: "James S. A. Corey/The Expanse/00 - Drive.m4b"},
		{ForgeID: idExp1, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Leviathan Wakes", Series: "The Expanse", SeriesIndex: "1", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 128, DurationSec: 72000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: "James S. A. Corey/The Expanse/01 - Leviathan Wakes.m4b"},
		{ForgeID: idExp2Std, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Caliban's War", Series: "The Expanse", SeriesIndex: "2", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 128, DurationSec: 74000, ChapterCount: &ch20, HasCover: &bTrue, RelativePath: "James S. A. Corey/The Expanse/02 - Caliban's War.m4b"},
		{ForgeID: idExp2Dram, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Caliban's War (Dramatized Adaptation)", Series: "The Expanse", SeriesIndex: "Book 2", Narrator: "GraphicAudio", Format: "m4b", BitrateKbps: 64, DurationSec: 52000, RelativePath: "James S. A. Corey/The Expanse/02 - Caliban's War GA.m4b"},
		{ForgeID: idExp25, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Gods of Risk", Series: "The Expanse", SeriesIndex: "2.5", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 64, DurationSec: 7200, RelativePath: "James S. A. Corey/The Expanse/2.5 - Gods of Risk.m4b"},
		{ForgeID: idExp4, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Cibola Burn", Series: "The Expanse", SeriesIndex: "4", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 128, DurationSec: 75000, RelativePath: "James S. A. Corey/The Expanse/04 - Cibola Burn.m4b"},
		{ForgeID: idExpUnnum, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Abaddon's Gate", Series: "The Expanse", SeriesIndex: "", Narrator: "Jefferson Mays", Format: "m4b", BitrateKbps: 64, DurationSec: 71000, RelativePath: unnumRel},

		{ForgeID: idAnth, Disposition: store.DispositionShelved, Author: "Various", Title: "Tales of the Rim", Series: "Anthology Tales", SeriesIndex: "Anthology", Format: "m4b", BitrateKbps: 64, DurationSec: 18000, RelativePath: "Various/Anthology Tales/Tales.m4b"},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	// 1. GET /library?lens=series renders 4 lenses in exact final order, filter chips, status badges,
	// and keeps #mini-player strictly outside </main>.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/library?lens=series", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=series status=%d", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, want := range []string{
		`data-active-lens="series"`,
		`All Series`,
		`Has Gaps`,
		`Complete`,
		`Show .5 / 0 novellas &amp; prequels`,
		`Complete (1–4)`,
		`7 owned · 1 gap`,
		`Unnumbered`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /library?lens=series missing %q", want)
		}
	}
	// Verify final 0.2 lens order: All Books | Series | Duplicates | Health.
	idxAll := strings.Index(html, `data-lens="all"`)
	idxSeries := strings.Index(html, `data-lens="series"`)
	idxDup := strings.Index(html, `data-lens="duplicates"`)
	idxHealth := strings.Index(html, `data-lens="health"`)
	if !(idxAll >= 0 && idxAll < idxSeries && idxSeries < idxDup && idxDup < idxHealth) {
		t.Errorf("unexpected lens order positions: all=%d series=%d dup=%d health=%d", idxAll, idxSeries, idxDup, idxHealth)
	}
	if strings.Index(html, `</main>`) > strings.Index(html, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player strictly outside </main>")
	}

	// 2. Filter chips & search/sort via HTMX /ui/library/series/list.
	gapsRec := httptest.NewRecorder()
	srv.ServeHTTP(gapsRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?status=has_gaps", nil))
	if gapsRec.Code != http.StatusOK {
		t.Fatalf("GET series list status=has_gaps status=%d", gapsRec.Code)
	}
	gapsHTML := gapsRec.Body.String()
	if !strings.Contains(gapsHTML, "The Expanse") || strings.Contains(gapsHTML, "Cradle") {
		t.Errorf("status=has_gaps filter mismatch")
	}

	compRec := httptest.NewRecorder()
	srv.ServeHTTP(compRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?status=complete", nil))
	if compRec.Code != http.StatusOK || !strings.Contains(compRec.Body.String(), "Cradle") || strings.Contains(compRec.Body.String(), "The Expanse") {
		t.Errorf("status=complete filter mismatch")
	}

	searchRec := httptest.NewRecorder()
	srv.ServeHTTP(searchRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?q=wight", nil))
	if searchRec.Code != http.StatusOK || !strings.Contains(searchRec.Body.String(), "Cradle") || strings.Contains(searchRec.Body.String(), "The Expanse") {
		t.Errorf("author search mismatch")
	}

	sortOwnedRec := httptest.NewRecorder()
	srv.ServeHTTP(sortOwnedRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?sort=owned", nil))
	if sortOwnedRec.Code != http.StatusOK {
		t.Fatalf("sort=owned status=%d", sortOwnedRec.Code)
	}
	if strings.Index(sortOwnedRec.Body.String(), "The Expanse") > strings.Index(sortOwnedRec.Body.String(), "Cradle") {
		t.Errorf("sort=owned should place The Expanse (7) before Cradle (2)")
	}

	// 3. Lazy-loaded expansion GET /ui/library/series/{key}/books with novellas=0 vs novellas=1.
	expURLKey := store.EncodeSeriesURLKey("the expanse")
	expOffRec := httptest.NewRecorder()
	srv.ServeHTTP(expOffRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/"+expURLKey+"/books?novellas=0", nil))
	if expOffRec.Code != http.StatusOK {
		t.Fatalf("GET series books novellas=0 status=%d", expOffRec.Code)
	}
	expOffHTML := expOffRec.Body.String()
	for _, want := range []string{
		`Leviathan Wakes`,
		`Caliban&#39;s War`,
		`Missing: Book 3`,
		`Cibola Burn`,
		`Abaddon&#39;s Gate`,
		`openPlayer('` + idExp1 + `')`,
		`hx-get="/ui/books/` + idExpUnnum + `/modal?tab=library&amp;mode=edit"`,
		`2 novellas/prequels hidden`,
	} {
		if !strings.Contains(expOffHTML, want) {
			t.Errorf("expanded series (novellas=0) missing %q", want)
		}
	}
	if strings.Contains(expOffHTML, "Gods of Risk") || strings.Contains(expOffHTML, ">Drive<") {
		t.Errorf("novellas=0 should hide #0 Drive and #2.5 Gods of Risk")
	}

	expOnRec := httptest.NewRecorder()
	srv.ServeHTTP(expOnRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/"+expURLKey+"/books?novellas=1", nil))
	if expOnRec.Code != http.StatusOK {
		t.Fatalf("GET series books novellas=1 status=%d", expOnRec.Code)
	}
	expOnHTML := expOnRec.Body.String()
	if !strings.Contains(expOnHTML, "Drive") || !strings.Contains(expOnHTML, "Gods of Risk") {
		t.Errorf("novellas=1 should include #0 Drive and #2.5 Gods of Risk")
	}
	if strings.Index(expOnHTML, "Drive") > strings.Index(expOnHTML, "Leviathan Wakes") ||
		strings.Index(expOnHTML, "Gods of Risk") > strings.Index(expOnHTML, "Missing: Book 3") {
		t.Errorf("novellas=1 sequence ordering mismatch")
	}

	// 4. Inline metadata fix via book_modal (assign Series # = 3 to Abaddon's Gate) -> resolves Missing: Book 3!
	saveForm := url.Values{
		"tab":          {"library"},
		"author":       {"James S. A. Corey"},
		"title":        {"Abaddon's Gate"},
		"series":       {"The Expanse"},
		"series_index": {"3"},
		"narrator":     {"Jefferson Mays"},
	}
	saveReq := httptest.NewRequest(http.MethodPost, "/ui/books/"+idExpUnnum+"/metadata", strings.NewReader(saveForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRec := httptest.NewRecorder()
	srv.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST /ui/books/%s/metadata status=%d body=%s", idExpUnnum, saveRec.Code, saveRec.Body.String())
	}
	if !strings.Contains(saveRec.Header().Get("HX-Trigger"), "forgeBookSaved") {
		t.Errorf("expected HX-Trigger forgeBookSaved on modal save, got %q", saveRec.Header().Get("HX-Trigger"))
	}

	// Refreshing /ui/library/series/list with open=<expURLKey> shows The Expanse expanded & Complete (1–4) with NO Missing: Book 3!
	refRec := httptest.NewRecorder()
	srv.ServeHTTP(refRec, httptest.NewRequest(http.MethodGet, "/ui/library/series/list?open="+url.QueryEscape(expURLKey), nil))
	if refRec.Code != http.StatusOK {
		t.Fatalf("GET refreshed series list status=%d", refRec.Code)
	}
	refHTML := refRec.Body.String()
	if strings.Contains(refHTML, "Missing: Book 3") {
		t.Errorf("Missing: Book 3 should be resolved after tagging Abaddon's Gate as #3")
	}
	if !strings.Contains(refHTML, "Abaddon&#39;s Gate") || !strings.Contains(refHTML, "Complete (1–4)") {
		t.Errorf("expected expanded The Expanse marked Complete (1–4) after inline edit")
	}

	// 5. REST JSON endpoints GET /api/library/series and GET /api/library/series/{key}.
	apiListRec := httptest.NewRecorder()
	srv.ServeHTTP(apiListRec, httptest.NewRequest(http.MethodGet, "/api/library/series?sort=gaps", nil))
	if apiListRec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/series status=%d", apiListRec.Code)
	}
	var listResp struct {
		Counts store.SeriesCounts `json:"counts"`
		Count  int                `json:"count"`
	}
	if err := json.Unmarshal(apiListRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/library/series: %v", err)
	}
	if listResp.Counts.AllSeries != 3 || listResp.Counts.Complete != 2 || listResp.Counts.HasGaps != 0 || listResp.Count != 3 {
		t.Fatalf("unexpected /api/library/series response after fix: %+v", listResp)
	}

	apiDetRec := httptest.NewRecorder()
	srv.ServeHTTP(apiDetRec, httptest.NewRequest(http.MethodGet, "/api/library/series/"+expURLKey+"?novellas=1", nil))
	if apiDetRec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/series/%s status=%d", expURLKey, apiDetRec.Code)
	}
	var detResp store.SeriesDetail
	if err := json.Unmarshal(apiDetRec.Body.Bytes(), &detResp); err != nil {
		t.Fatalf("decode /api/library/series/{key}: %v", err)
	}
	if detResp.Summary.Status != store.SeriesStatusComplete || detResp.Summary.GapCount != 0 || len(detResp.Items) != 7 {
		t.Fatalf("unexpected /api/library/series/{key} detail: status=%s gaps=%d items=%d", detResp.Summary.Status, detResp.Summary.GapCount, len(detResp.Items))
	}
}
