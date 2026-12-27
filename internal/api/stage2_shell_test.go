package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStage2_FourTabPrimaryNavAndHeaderUtilities(t *testing.T) {
	t.Parallel()
	srv, st, _, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// 1. Initial idle render on GET /
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()

	// Only one SSE EventSource connection on <body> (no redundant SSE streams).
	if got := strings.Count(html, `sse-connect="/api/events"`); got != 1 {
		t.Fatalf("sse-connect count = %d, want 1", got)
	}

	// Primary <nav class="nav-tabs"> contains strictly 4 workflow tabs: Incoming, Library, Review, Holding.
	navStart := strings.Index(html, `<nav class="nav-tabs"`)
	navEnd := strings.Index(html[navStart:], `</nav>`)
	if navStart < 0 || navEnd < 0 {
		t.Fatalf("could not locate <nav class=\"nav-tabs\"> block")
	}
	navHTML := html[navStart : navStart+navEnd]
	if got := strings.Count(navHTML, `class="nav-tab `); got != 4 {
		t.Fatalf("primary nav-tab count = %d, want 4\nnav:\n%s", got, navHTML)
	}
	for _, want := range []string{`href="/"`, `Incoming`, `href="/library"`, `Library`, `href="/review"`, `Review`, `href="/holding"`, `Holding`} {
		if !strings.Contains(navHTML, want) {
			t.Errorf("primary nav missing %q", want)
		}
	}
	for _, forbidden := range []string{`href="/jobs"`, `href="/settings"`, `Review Inbox`, `Jobs &amp; History`} {
		if strings.Contains(navHTML, forbidden) {
			t.Errorf("primary nav must not contain %q", forbidden)
		}
	}

	// Right-aligned header chrome contains idle Jobs pill and accessible Settings gear link.
	rightStart := strings.Index(html, `<div class="topbar-right">`)
	rightEnd := strings.Index(html[rightStart:], `</header>`)
	if rightStart < 0 || rightEnd < 0 {
		t.Fatalf("could not locate .topbar-right block")
	}
	rightHTML := html[rightStart : rightStart+rightEnd]
	for _, want := range []string{
		`id="nav-jobs-link"`,
		`href="/jobs"`,
		`id="nav-pill-jobs" class="jobs-pill is-idle"`,
		`<span class="jobs-idle-tag">Idle</span>`,
		`id="nav-settings-link"`,
		`href="/settings"`,
		`title="Settings"`,
		`aria-label="Settings"`,
		`<svg `,
	} {
		if !strings.Contains(rightHTML, want) {
			t.Errorf(".topbar-right missing %q\nhtml:\n%s", want, rightHTML)
		}
	}

	// 2. Active jobs seeded server-side (1 running + 1 queued -> "2 active" with zero flash).
	if _, err := st.CreateJob(ctx, store.Job{Type: store.JobTypeScan, Status: store.JobStatusRunning}); err != nil {
		t.Fatalf("CreateJob running: %v", err)
	}
	if _, err := st.CreateJob(ctx, store.Job{Type: store.JobTypeConvert, Status: store.JobStatusQueued}); err != nil {
		t.Fatalf("CreateJob queued: %v", err)
	}

	activeRec := httptest.NewRecorder()
	srv.ServeHTTP(activeRec, httptest.NewRequest(http.MethodGet, "/library", nil))
	if activeRec.Code != http.StatusOK {
		t.Fatalf("GET /library status = %d, want 200", activeRec.Code)
	}
	activeHTML := activeRec.Body.String()
	for _, want := range []string{
		`id="nav-pill-jobs" class="jobs-pill is-active"`,
		`jobs-dot is-pulsing`,
		`2 active`,
		`2 active (1 running, 1 queued)`,
	} {
		if !strings.Contains(activeHTML, want) {
			t.Errorf("active SSR page missing %q", want)
		}
	}

	// 3. Preserved /jobs and /settings pages highlight their respective right-aligned controls.
	jobsRec := httptest.NewRecorder()
	srv.ServeHTTP(jobsRec, httptest.NewRequest(http.MethodGet, "/jobs", nil))
	if jobsRec.Code != http.StatusOK {
		t.Fatalf("GET /jobs status = %d, want 200", jobsRec.Code)
	}
	jobsHTML := jobsRec.Body.String()
	if !strings.Contains(jobsHTML, `class="header-jobs-link active"`) || !strings.Contains(jobsHTML, `LIVE JOB QUEUE`) {
		t.Errorf("GET /jobs missing active jobs link highlight or LIVE JOB QUEUE")
	}

	settingsRec := httptest.NewRecorder()
	srv.ServeHTTP(settingsRec, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("GET /settings status = %d, want 200", settingsRec.Code)
	}
	settingsHTML := settingsRec.Body.String()
	if !strings.Contains(settingsHTML, `class="btn btn-icon header-settings-link active"`) || !strings.Contains(settingsHTML, `AI Provider`) {
		t.Errorf("GET /settings missing active settings link highlight or AI Provider card")
	}
}

func TestStage2_LibraryLensShellAndMiniPlayerIsolation(t *testing.T) {
	t.Parallel()
	srv, _, _, _ := setupPlayerTestServer(t)

	// Default /library, explicit ?lens=all, and unrecognized ?lens=unknown all render All Books cleanly.
	for _, path := range []string{"/library", "/library?lens=all", "/library?lens=unknown"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		html := rec.Body.String()

		for _, want := range []string{
			`id="library-lens-root"`,
			`data-active-lens="all"`,
			`class="lens-bar"`,
			`class="lens-seg active"`,
			`hx-get="/ui/library/lens?lens=all"`,
			`hx-target="#library-lens-root"`,
			`>All Books</a>`,
			`<div id="mini-player"></div>`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("GET %s missing %q", path, want)
			}
		}

		// Stage 4A renders All Books + Duplicates + Health lenses (no disabled/dead placeholder lenses for later stages).
		lensBarStart := strings.Index(html, `<div class="lens-bar"`)
		lensBarEnd := strings.Index(html[lensBarStart:], `</div>`)
		lensBarHTML := html[lensBarStart : lensBarStart+lensBarEnd]
		if got := strings.Count(lensBarHTML, `class="lens-seg`); got != 3 {
			t.Errorf("GET %s lens count = %d, want 3 (All Books + Duplicates + Health)\nlens bar:\n%s", path, got, lensBarHTML)
		}
		for _, lbl := range []string{`>Duplicates</a>`, `>Health</a>`} {
			if !strings.Contains(lensBarHTML, lbl) {
				t.Errorf("GET %s lens bar missing %s\nlens bar:\n%s", path, lbl, lensBarHTML)
			}
		}

		// #mini-player MUST sit outside </main> (and thus outside #library-lens-root).
		mainClose := strings.Index(html, `</main>`)
		miniPlayerPos := strings.Index(html, `<div id="mini-player"></div>`)
		if mainClose < 0 || miniPlayerPos < mainClose {
			t.Errorf("GET %s expected #mini-player outside </main> (mainClose=%d, miniPlayerPos=%d)", path, mainClose, miniPlayerPos)
		}
	}

	// HTMX lens fragment endpoint returns inner lens content cleanly without full page chrome or #mini-player.
	fragRec := httptest.NewRecorder()
	srv.ServeHTTP(fragRec, httptest.NewRequest(http.MethodGet, "/ui/library/lens?lens=all", nil))
	if fragRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/library/lens?lens=all status = %d, want 200", fragRec.Code)
	}
	fragHTML := fragRec.Body.String()
	for _, want := range []string{`class="lens-bar"`, `All Books`, `id="books-table-body"`} {
		if !strings.Contains(fragHTML, want) {
			t.Errorf("GET /ui/library/lens missing %q", want)
		}
	}
	if strings.Contains(fragHTML, `<html`) || strings.Contains(fragHTML, `id="mini-player"`) {
		t.Errorf("GET /ui/library/lens should return inner fragment only (no <html> or #mini-player)")
	}
}
