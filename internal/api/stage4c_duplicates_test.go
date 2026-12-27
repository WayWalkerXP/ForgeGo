package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStage4C_RationaleModalDramatizedBadgesIgnoredViewAndExport(t *testing.T) {
	t.Parallel()
	srv, st, _, _, _ := setupStage4BTestServer(t)
	ctx := context.Background()

	ch30 := 30
	ch15 := 15
	bTrue := true

	// Group 1: Dramatized / Full-Cast vs Standard narration pair (tests badge + preset chip + note + snapshot).
	idDramStd, _ := identity.NewForgeID()
	idDramGA, _ := identity.NewForgeID()

	// Group 2: Blank quick-dismiss pair.
	idBlankA, _ := identity.NewForgeID()
	idBlankB, _ := identity.NewForgeID()

	// Group 3: 3-copy group to test "All Not Duplicates" multi-pair rationale + snapshot capture.
	idTri1, _ := identity.NewForgeID()
	idTri2, _ := identity.NewForgeID()
	idTri3, _ := identity.NewForgeID()

	for _, b := range []store.Book{
		{
			ForgeID:      idDramStd,
			Disposition:  store.DispositionShelved,
			Author:       "Brandon Sanderson",
			Title:        "Elantris",
			Subtitle:     "10th Anniversary Edition",
			Narrator:     "Jack Garrett",
			Series:       "Elantris",
			SeriesIndex:  "1",
			AudibleASIN:  "B015Y8S39O",
			Format:       "m4b",
			BitrateKbps:  128,
			Channels:     2,
			DurationSec:  102000,
			ChapterCount: &ch30,
			HasCover:     &bTrue,
			RelativePath: "Brandon Sanderson/Elantris/Elantris.m4b",
		},
		{
			ForgeID:      idDramGA,
			Disposition:  store.DispositionShelved,
			Author:       "Brandon Sanderson",
			Title:        "Elantris (Dramatized Adaptation)",
			Subtitle:     "GraphicAudio Full Cast",
			Narrator:     "GraphicAudio",
			Series:       "Elantris",
			SeriesIndex:  "1",
			AudibleASIN:  "B09V5R1111",
			Format:       "m4b",
			BitrateKbps:  64,
			Channels:     2,
			DurationSec:  75000,
			ChapterCount: &ch15,
			HasCover:     &bTrue,
			RelativePath: "Brandon Sanderson/Elantris (GraphicAudio)/Elantris.m4b",
		},
		{
			ForgeID:      idBlankA,
			Disposition:  store.DispositionShelved,
			Author:       "Frank Herbert",
			Title:        "Dune",
			Narrator:     "Scott Brick",
			AudibleASIN:  "B002V1OF70",
			Format:       "m4b",
			BitrateKbps:  128,
			DurationSec:  75600,
			ChapterCount: &ch30,
			RelativePath: "Frank Herbert/Dune/Dune.m4b",
		},
		{
			ForgeID:      idBlankB,
			Disposition:  store.DispositionShelved,
			Author:       "Frank Herbert",
			Title:        "Dune (Old Narrator)",
			Narrator:     "George Guidall",
			AudibleASIN:  "B002V1OF70",
			Format:       "m4b",
			BitrateKbps:  64,
			DurationSec:  76000,
			ChapterCount: &ch15,
			RelativePath: "Frank Herbert/Dune Alt/Dune.m4b",
		},
		{
			ForgeID:      idTri1,
			Disposition:  store.DispositionShelved,
			Author:       "Terry Pratchett",
			Title:        "Guards! Guards!",
			AudibleASIN:  "B0TRIO0001",
			Format:       "m4b",
			BitrateKbps:  128,
			DurationSec:  40000,
			ChapterCount: &ch30,
			RelativePath: "Terry Pratchett/Guards 1/Guards.m4b",
		},
		{
			ForgeID:      idTri2,
			Disposition:  store.DispositionShelved,
			Author:       "Terry Pratchett",
			Title:        "Guards! Guards! (Narrator B)",
			AudibleASIN:  "B0TRIO0001",
			Format:       "m4b",
			BitrateKbps:  96,
			DurationSec:  40500,
			ChapterCount: &ch30,
			RelativePath: "Terry Pratchett/Guards 2/Guards.m4b",
		},
		{
			ForgeID:      idTri3,
			Disposition:  store.DispositionShelved,
			Author:       "Terry Pratchett",
			Title:        "Guards! Guards! (Narrator C)",
			AudibleASIN:  "B0TRIO0001",
			Format:       "mp3",
			BitrateKbps:  64,
			DurationSec:  41000,
			RelativePath: "Terry Pratchett/Guards 3/Guards.mp3",
		},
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
		t.Fatalf("no group containing %s", id)
		return 0
	}
	dramGroupID := groupByMember(idDramStd)
	blankGroupID := groupByMember(idBlankA)
	triGroupID := groupByMember(idTri1)

	// 1. GET /library?lens=duplicates shows DRAMATIZED / FULL CAST VS STANDARD warning,
	// wires Not Duplicates to /ignore-modal, and keeps #mini-player outside </main>.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/library?lens=duplicates", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /library?lens=duplicates status=%d", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`DRAMATIZED / FULL CAST VS STANDARD`,
		`Dramatized / Full Cast`,
		`/ui/library/duplicates/groups/` + strconv.FormatInt(dramGroupID, 10) + `/ignore-modal`,
		`All Not Duplicates`,
		`<div id="mini-player"></div>`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("GET /library?lens=duplicates missing %q", want)
		}
	}
	if strings.Index(pageHTML, `</main>`) > strings.Index(pageHTML, `<div id="mini-player"></div>`) {
		t.Errorf("expected #mini-player strictly outside </main>")
	}

	// 2. GET /ui/library/duplicates/groups/{id}/ignore-modal renders all 7 preset reason chips and title summary.
	modRec := httptest.NewRecorder()
	srv.ServeHTTP(modRec, httptest.NewRequest(http.MethodGet, "/ui/library/duplicates/groups/"+strconv.FormatInt(dramGroupID, 10)+"/ignore-modal?tier=all", nil))
	if modRec.Code != http.StatusOK {
		t.Fatalf("GET ignore-modal status=%d", modRec.Code)
	}
	modHTML := modRec.Body.String()
	for _, want := range []string{
		`Different Book in Series`,
		`Dramatized / Full Cast vs. Standard`,
		`Different Narrator`,
		`Abridged vs. Unabridged`,
		`Omnibus vs. Single`,
		`Spin-off / Different Edition`,
		`Other`,
		`Elantris`,
		`DRAMATIZED / FULL CAST VS STANDARD`,
		`id="ignore-reason-note"`,
	} {
		if !strings.Contains(modHTML, want) {
			t.Errorf("ignore-modal missing %q", want)
		}
	}

	// 3. Submit rationale modal with preset chip + custom note (from_modal=true -> clears #modal-root + OOB refresh).
	dramForm := url.Values{
		"from_modal":      {"true"},
		"tier":            {"all"},
		"reason_category": {store.IgnoredReasonDramatizedVsStandard},
		"reason_note":     {"Keeping both GraphicAudio full cast and Jack Garrett standard version"},
	}
	dramReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/groups/"+strconv.FormatInt(dramGroupID, 10)+"/ignore", strings.NewReader(dramForm.Encode()))
	dramReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dramRes := httptest.NewRecorder()
	srv.ServeHTTP(dramRes, dramReq)
	if dramRes.Code != http.StatusOK {
		t.Fatalf("POST ignore modal status=%d body=%s", dramRes.Code, dramRes.Body.String())
	}
	if !strings.Contains(dramRes.Body.String(), `id="duplicates-groups-container" hx-swap-oob="innerHTML"`) {
		t.Errorf("expected OOB container refresh on modal submit")
	}

	// 4. Submit blank quick-dismiss on blankGroupID (no chip, no note -> still allowed and captures context_json!).
	blankForm := url.Values{
		"from_modal": {"true"},
		"tier":       {"all"},
	}
	blankReq := httptest.NewRequest(http.MethodPost, "/ui/library/duplicates/groups/"+strconv.FormatInt(blankGroupID, 10)+"/ignore", strings.NewReader(blankForm.Encode()))
	blankReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	blankRes := httptest.NewRecorder()
	srv.ServeHTTP(blankRes, blankReq)
	if blankRes.Code != http.StatusOK {
		t.Fatalf("POST blank quick-dismiss status=%d", blankRes.Code)
	}

	// 5. Submit "All Not Duplicates" on 3-copy group via JSON REST API -> persists all 3 canonical pairs with rationale + context_json.
	triBody, _ := json.Marshal(map[string]string{
		"reason_category": "Different Narrator", // label form -> normalized to different_narrator
		"reason_note":     "Three distinct narrator recordings",
	})
	triReq := httptest.NewRequest(http.MethodPost, "/api/library/duplicates/groups/"+strconv.FormatInt(triGroupID, 10)+"/ignore", bytes.NewReader(triBody))
	triReq.Header.Set("Content-Type", "application/json")
	triRes := httptest.NewRecorder()
	srv.ServeHTTP(triRes, triReq)
	if triRes.Code != http.StatusOK {
		t.Fatalf("POST /api/library/duplicates/groups/%d/ignore status=%d body=%s", triGroupID, triRes.Code, triRes.Body.String())
	}

	// Total ignored pairs: 1 (Elantris) + 1 (Dune) + 3 (Guards! Guards! 3-choose-2) = 5.
	if totalIgn, err := st.CountIgnoredDuplicatePairs(ctx); err != nil || totalIgn != 5 {
		t.Fatalf("CountIgnoredDuplicatePairs = (%d, %v), want 5", totalIgn, err)
	}

	// 6. Verify Ignored (5) view renders reason category badge, reason note, Un-ignore, and Export JSONL.
	ignPage := httptest.NewRecorder()
	srv.ServeHTTP(ignPage, httptest.NewRequest(http.MethodGet, "/library?lens=duplicates&tier=ignored", nil))
	if ignPage.Code != http.StatusOK {
		t.Fatalf("GET ignored view status=%d", ignPage.Code)
	}
	ignHTML := ignPage.Body.String()
	for _, want := range []string{
		`Dramatized / Full Cast vs. Standard`,
		`Keeping both GraphicAudio full cast and Jack Garrett standard version`,
		`Different Narrator`,
		`Three distinct narrator recordings`,
		`Un-ignore`,
		`/api/duplicates/ignored/export?download=1`,
	} {
		if !strings.Contains(ignHTML, want) {
			t.Errorf("Ignored view missing %q", want)
		}
	}

	// 7. Verify GET /api/duplicates/ignored/export returns valid JSONL with immutable context_json snapshots.
	expRec := httptest.NewRecorder()
	srv.ServeHTTP(expRec, httptest.NewRequest(http.MethodGet, "/api/duplicates/ignored/export", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /api/duplicates/ignored/export status=%d", expRec.Code)
	}
	if ct := expRec.Header().Get("Content-Type"); !strings.Contains(ct, "application/x-ndjson") {
		t.Errorf("JSONL Content-Type = %q, want application/x-ndjson", ct)
	}

	type exportedLine struct {
		BookIDA        string                            `json:"book_id_a"`
		BookIDB        string                            `json:"book_id_b"`
		ReasonCategory string                            `json:"reason_category"`
		ReasonLabel    string                            `json:"reason_label"`
		ReasonNote     string                            `json:"reason_note"`
		CreatedAt      string                            `json:"created_at"`
		Context        *store.IgnoredPairContextSnapshot `json:"context"`
	}

	scanner := bufio.NewScanner(bytes.NewReader(expRec.Body.Bytes()))
	var lines []exportedLine
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var item exportedLine
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("invalid JSONL line %q: %v", line, err)
		}
		lines = append(lines, item)
	}
	if len(lines) != 5 {
		t.Fatalf("JSONL export line count = %d, want 5", len(lines))
	}

	// Inspect the Elantris pair's captured context_json snapshot fields thoroughly.
	var foundElantris *exportedLine
	for i := range lines {
		if lines[i].ReasonCategory == store.IgnoredReasonDramatizedVsStandard {
			foundElantris = &lines[i]
			break
		}
	}
	if foundElantris == nil {
		t.Fatalf("Elantris rationale record not found in JSONL export")
	}
	if foundElantris.ReasonLabel != "Dramatized / Full Cast vs. Standard" ||
		foundElantris.ReasonNote != "Keeping both GraphicAudio full cast and Jack Garrett standard version" {
		t.Errorf("unexpected Elantris rationale fields: %+v", foundElantris)
	}
	if foundElantris.Context == nil {
		t.Fatalf("Elantris exported context snapshot is nil")
	}
	snap := foundElantris.Context
	if snap.MatchTier != store.DupTierFuzzy || snap.Confidence <= 0 || !snap.DramatizedMix || snap.DurationDeltaPct == 0 {
		t.Errorf("unexpected Elantris snapshot top-level fields: %+v", snap)
	}
	if snap.BookA.ForgeID == "" || snap.BookB.ForgeID == "" ||
		snap.BookA.Title == "" || snap.BookB.Title == "" ||
		snap.BookA.Subtitle == "" || snap.BookB.Subtitle == "" ||
		snap.BookA.Author == "" || snap.BookB.Author == "" ||
		snap.BookA.Narrator == "" || snap.BookB.Narrator == "" ||
		snap.BookA.Series == "" || snap.BookB.Series == "" ||
		snap.BookA.SeriesSequence != "1" || snap.BookB.SeriesSequence != "1" ||
		snap.BookA.AudibleASIN == "" || snap.BookB.AudibleASIN == "" ||
		snap.BookA.Format == "" || snap.BookB.Format == "" ||
		snap.BookA.BitrateKbps <= 0 || snap.BookB.BitrateKbps <= 0 ||
		snap.BookA.DurationSec <= 0 || snap.BookB.DurationSec <= 0 ||
		snap.BookA.FilePath == "" || snap.BookB.FilePath == "" {
		t.Errorf("Elantris context_json snapshot missing required fields: A=%+v B=%+v", snap.BookA, snap.BookB)
	}

	// Verify context_json immutability: re-inserting same pair with a different context_json preserves original snapshot.
	origCtx := snap.CapturedAt
	if err := st.AddIgnoredDuplicatePairWithRationale(ctx, store.IgnoredDuplicatePairInput{
		BookIDA:        foundElantris.BookIDA,
		BookIDB:        foundElantris.BookIDB,
		ReasonCategory: store.IgnoredReasonDramatizedVsStandard,
		ContextJSON:    `{"captured_at":"mutated"}`,
	}); err != nil {
		t.Fatalf("re-insert ignored pair: %v", err)
	}
	reRecs, _ := st.ListIgnoredDuplicatePairsForExport(ctx)
	for _, r := range reRecs {
		if r.BookIDA == foundElantris.BookIDA && r.BookIDB == foundElantris.BookIDB {
			if !strings.Contains(r.ContextJSON, origCtx) || strings.Contains(r.ContextJSON, "mutated") {
				t.Errorf("context_json was mutated instead of staying immutable: %s", r.ContextJSON)
			}
		}
	}

	// 8. Verify GET /api/duplicates/ignored/export?format=json returns JSON envelope with count=5.
	jsonRec := httptest.NewRecorder()
	srv.ServeHTTP(jsonRec, httptest.NewRequest(http.MethodGet, "/api/duplicates/ignored/export?format=json", nil))
	if jsonRec.Code != http.StatusOK {
		t.Fatalf("GET /api/duplicates/ignored/export?format=json status=%d", jsonRec.Code)
	}
	var jsonEnv struct {
		Count int            `json:"count"`
		Items []exportedLine `json:"items"`
	}
	if err := json.Unmarshal(jsonRec.Body.Bytes(), &jsonEnv); err != nil {
		t.Fatalf("decode JSON export: %v", err)
	}
	if jsonEnv.Count != 5 || len(jsonEnv.Items) != 5 {
		t.Fatalf("JSON export count=%d len=%d, want 5", jsonEnv.Count, len(jsonEnv.Items))
	}
}
