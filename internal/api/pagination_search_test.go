package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestUI_PaginationAndFieldScopedSearch(t *testing.T) {
	t.Parallel()

	fx := newTestFixture(t)
	ctx := context.Background()

	// Seed 260 Library books and 260 Incoming books so both tabs span 2 pages (250 + 10).
	for i := 1; i <= 260; i++ {
		libID := fmt.Sprintf("01920000-0000-7000-8000-1000000%05d", i)
		author := fmt.Sprintf("Author %03d", i)
		title := fmt.Sprintf("Library Book %03d", i)
		narrator := "Standard Narrator"
		series := "Standard Series"
		if i == 1 {
			author = "Needle Author"
		}
		if i == 2 {
			title = "Needle Title"
		}
		if i == 3 {
			narrator = "Needle Narrator"
		}
		if i == 4 {
			series = "Needle Series"
		}
		if _, err := fx.store.CreateBook(ctx, store.Book{
			ForgeID:      libID,
			RelativePath: fmt.Sprintf("lib/book_%03d.m4b", i),
			Disposition:  store.DispositionShelved,
			Author:       author,
			Title:        title,
			Narrator:     narrator,
			Series:       series,
			Format:       "m4b",
		}); err != nil {
			t.Fatalf("CreateBook lib %d: %v", i, err)
		}

		incID := fmt.Sprintf("01920000-0000-7000-8000-2000000%05d", i)
		incAuthor := fmt.Sprintf("IncAuthor %03d", i)
		incTitle := fmt.Sprintf("Incoming Book %03d", i)
		incNarrator := "Voice"
		if i == 5 {
			incNarrator = "Cobalt Voice"
		}
		if i == 6 {
			incTitle = "Cobalt Title"
		}
		if _, err := fx.store.CreateBook(ctx, store.Book{
			ForgeID:      incID,
			RelativePath: fmt.Sprintf("inc_%03d.m4b", i),
			Disposition:  store.DispositionIncoming,
			Author:       incAuthor,
			Title:        incTitle,
			Narrator:     incNarrator,
			Format:       "m4b",
		}); err != nil {
			t.Fatalf("CreateBook inc %d: %v", i, err)
		}
	}

	// 1. Library page 1 renders 250 rows, pager summary, and search field dropdown.
	rec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/library?sort=title&dir=asc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library status = %d, want 200", rec.Code)
	}
	libHTML := rec.Body.String()
	if gotRows := strings.Count(libHTML, `data-row="01920000-0000-7000-8000-1000000`); gotRows != 250 {
		t.Fatalf("Library page 1 row count = %d, want 250", gotRows)
	}
	for _, want := range []string{
		`id="book-search-field"`,
		`All fields`,
		`Showing 1-250 of 260 books`,
		`id="btn-page-next"`,
		`/ 2`,
	} {
		if !strings.Contains(libHTML, want) {
			t.Errorf("GET /library missing %q", want)
		}
	}

	// 2. Library page 2 returns remaining 10 rows + OOB pager & hidden page=2 sync.
	rec2 := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/ui/books/table?sort=title&dir=asc&page=2", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /ui/books/table?page=2 status = %d, want 200", rec2.Code)
	}
	p2HTML := rec2.Body.String()
	if gotRows := strings.Count(p2HTML, `data-row="01920000-0000-7000-8000-1000000`); gotRows != 10 {
		t.Fatalf("Library page 2 row count = %d, want 10", gotRows)
	}
	for _, want := range []string{
		`Showing 251-260 of 260 books`,
		`id="book-page" type="hidden" name="page" value="2" hx-swap-oob="outerHTML"`,
	} {
		if !strings.Contains(p2HTML, want) {
			t.Errorf("Library page 2 missing %q", want)
		}
	}

	// 3. Out-of-range page clamps cleanly to the last page (page 2) instead of empty results.
	recClamp := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(recClamp, httptest.NewRequest(http.MethodGet, "/ui/books/table?sort=title&dir=asc&page=99", nil))
	if gotRows := strings.Count(recClamp.Body.String(), `data-row="01920000-0000-7000-8000-1000000`); gotRows != 10 {
		t.Fatalf("Clamped page 99 row count = %d, want 10", gotRows)
	}
	if !strings.Contains(recClamp.Body.String(), `id="book-page" type="hidden" name="page" value="2" hx-swap-oob="outerHTML"`) {
		t.Errorf("expected clamped hidden page=2 OOB swap")
	}

	// 4. Field-scoped search on Library UI: "All" matches 4, "narrator" matches 1, "author" matches 1.
	allRec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(allRec, httptest.NewRequest(http.MethodGet, "/ui/books/table?q=Needle&field=", nil))
	if got := strings.Count(allRec.Body.String(), `data-row="01920000-0000-7000-8000-1000000`); got != 4 {
		t.Fatalf("Library field=all matches = %d, want 4", got)
	}

	narRec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(narRec, httptest.NewRequest(http.MethodGet, "/ui/books/table?q=Needle&field=narrator", nil))
	if got := strings.Count(narRec.Body.String(), `data-row="01920000-0000-7000-8000-1000000`); got != 1 {
		t.Fatalf("Library field=narrator matches = %d, want 1", got)
	}
	if !strings.Contains(narRec.Body.String(), `01920000-0000-7000-8000-100000000003`) {
		t.Errorf("expected narrator match book #3, got %s", narRec.Body.String())
	}

	// 5. REST API supports ?field= filtering and rejects invalid fields with 400.
	apiRec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/books?scope=library&q=Needle&field=series", nil))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/books field=series status = %d, want 200", apiRec.Code)
	}
	var apiPayload struct {
		Count int          `json:"count"`
		Books []store.Book `json:"books"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &apiPayload); err != nil {
		t.Fatalf("unmarshal /api/books: %v", err)
	}
	if apiPayload.Count != 1 || apiPayload.Books[0].Series != "Needle Series" {
		t.Fatalf("GET /api/books field=series = %+v, want 1 match with Needle Series", apiPayload)
	}

	badAPIRec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(badAPIRec, httptest.NewRequest(http.MethodGet, "/api/books?q=Needle&field=invalid_col", nil))
	if badAPIRec.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/books invalid field status = %d, want 400", badAPIRec.Code)
	}

	// 6. Incoming tab pagination works for both SQL fast path and Go-computed status filter/sort paths.
	incP2 := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(incP2, httptest.NewRequest(http.MethodGet, "/ui/incoming/table?page=2", nil))
	if got := strings.Count(incP2.Body.String(), `data-row="01920000-0000-7000-8000-2000000`); got != 10 {
		t.Fatalf("Incoming fast-path page 2 rows = %d, want 10", got)
	}
	if !strings.Contains(incP2.Body.String(), `Showing 251-260 of 260 books`) {
		t.Errorf("Incoming page 2 missing range summary")
	}

	incStatusP2 := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(incStatusP2, httptest.NewRequest(http.MethodGet, "/ui/incoming/table?status=unmatched&sort=status&page=2", nil))
	if got := strings.Count(incStatusP2.Body.String(), `data-row="01920000-0000-7000-8000-2000000`); got != 10 {
		t.Fatalf("Incoming status-filtered page 2 rows = %d, want 10", got)
	}

	incFieldRec := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(incFieldRec, httptest.NewRequest(http.MethodGet, "/ui/incoming/table?q=Cobalt&field=narrator", nil))
	if got := strings.Count(incFieldRec.Body.String(), `data-row="01920000-0000-7000-8000-2000000`); got != 1 {
		t.Fatalf("Incoming field=narrator matches = %d, want 1", got)
	}
	if !strings.Contains(incFieldRec.Body.String(), `01920000-0000-7000-8000-200000000005`) {
		t.Errorf("expected incoming narrator match #5")
	}

	// 7. Archive tab paginates at 250 items per page too.
	for i := 1; i <= 255; i++ {
		p := filepath.Join(fx.cfg.Paths.ArchiveDir, fmt.Sprintf("archived_%03d.mp3", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write archive %d: %v", i, err)
		}
	}
	archP1 := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(archP1, httptest.NewRequest(http.MethodGet, "/archive", nil))
	if archP1.Code != http.StatusOK {
		t.Fatalf("GET /archive status = %d, want 200", archP1.Code)
	}
	if got := strings.Count(archP1.Body.String(), `class="col-arch-reviewed"`); got != 250 {
		t.Fatalf("Archive page 1 row count = %d, want 250", got)
	}
	if !strings.Contains(archP1.Body.String(), `Showing 1-250 of 255 archived items`) {
		t.Errorf("Archive page 1 missing range summary")
	}

	archP2 := httptest.NewRecorder()
	fx.srv.Handler().ServeHTTP(archP2, httptest.NewRequest(http.MethodGet, "/ui/archive/table?page=2", nil))
	if got := strings.Count(archP2.Body.String(), `class="col-arch-reviewed"`); got != 5 {
		t.Fatalf("Archive page 2 row count = %d, want 5", got)
	}
	if !strings.Contains(archP2.Body.String(), `Showing 251-255 of 255 archived items`) {
		t.Errorf("Archive page 2 missing range summary")
	}
}

func TestUI_KeysButtonReplacesInlineShortcutHints(t *testing.T) {
	t.Parallel()

	fx := newTestFixture(t)
	for _, route := range []string{"/", "/library", "/archive", "/review"} {
		rec := httptest.NewRecorder()
		fx.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", route, rec.Code)
		}
		html := rec.Body.String()
		if !strings.Contains(html, `onclick="forgeOpenKeysModal()"`) {
			t.Errorf("GET %s missing Keys modal button", route)
		}
		if strings.Contains(html, `<span class="kbd">/</span> search`) {
			t.Errorf("GET %s still contains legacy inline shortcut hint text", route)
		}
	}
}
