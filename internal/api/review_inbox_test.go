package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestReviewInbox_AcknowledgeAndClearResolved(t *testing.T) {
	t.Parallel()
	srv, st, _, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	bookID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionIncoming,
		RelativePath: "Mistborn.m4b",
		Author:       "Sanderson",
		Title:        "Mistborn",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	strPtr := func(s string) *string { return &s }
	propJSON, _ := json.Marshal(ai.CleanProposal{
		ForgeID:    bookID,
		Confidence: 0.94,
		Reasoning:  "Expand author name.",
		Changes:    ai.ProposedMetadata{Author: strPtr("Brandon Sanderson")},
	})

	pPending, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:       bookID,
		Status:        store.ProposalPending,
		Confidence:    0.76,
		Provider:      "local",
		Model:         "qwen2.5",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propJSON),
		DiffSummary:   "author: Sanderson -> Brandon Sanderson",
	})
	if err != nil {
		t.Fatalf("CreateProposal pending: %v", err)
	}
	pAuto, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:       bookID,
		Status:        store.ProposalAutoApplied,
		Confidence:    0.96,
		Provider:      "local",
		Model:         "qwen2.5",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propJSON),
		DiffSummary:   "author: Sanderson -> Brandon Sanderson",
	})
	if err != nil {
		t.Fatalf("CreateProposal auto: %v", err)
	}
	pApproved, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:       bookID,
		Status:        store.ProposalApproved,
		Confidence:    0.92,
		Provider:      "local",
		Model:         "qwen2.5",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propJSON),
		DiffSummary:   "author: Sanderson -> Brandon Sanderson",
	})
	if err != nil {
		t.Fatalf("CreateProposal approved: %v", err)
	}

	// 1. GET /review shows all 3 unacknowledged items and Clear Resolved (2).
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/review", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /review status = %d, want 200", rec.Code)
	}
	pageHTML := rec.Body.String()
	for _, want := range []string{
		"Clear Resolved (2)",
		fmt.Sprintf(`/ui/proposals/%d/acknowledge`, pApproved.ID),
		`id="btn-acknowledge-proposal"`,
		`id="nav-pill-review"`,
		`id="active-proposal-id"`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("GET /review HTML missing %q", want)
		}
	}

	// 2. Dismissing a non-selected item (pAuto) while pApproved is active keeps pApproved selected in right pane.
	form := url.Values{"active_id": {fmt.Sprintf("%d", pApproved.ID)}}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/ui/proposals/%d/acknowledge", pAuto.ID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST acknowledge status = %d, want 200", rec.Code)
	}
	ackHTML := rec.Body.String()
	for _, want := range []string{
		fmt.Sprintf(`id="active-proposal-id" name="active_id" value="%d"`, pApproved.ID),
		`id="proposal-list" hx-swap-oob="innerHTML"`,
		`Clear Resolved (1)`,
		fmt.Sprintf(`Acknowledged proposal #%d`, pAuto.ID),
	} {
		if !strings.Contains(ackHTML, want) {
			t.Errorf("acknowledge non-active response missing %q\nbody:\n%s", want, ackHTML)
		}
	}
	if strings.Contains(ackHTML, fmt.Sprintf(`#%d`, pAuto.ID)) && strings.Contains(ackHTML, fmt.Sprintf(`/ui/proposals/%d/acknowledge`, pAuto.ID)) {
		t.Errorf("acknowledged proposal #%d still present in OOB proposal list", pAuto.ID)
	}

	// 3. Clear Resolved removes pApproved while keeping pPending selected and visible.
	form = url.Values{"active_id": {fmt.Sprintf("%d", pApproved.ID)}}
	req = httptest.NewRequest(http.MethodPost, "/ui/proposals/acknowledge-resolved", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST acknowledge-resolved status = %d, want 200", rec.Code)
	}
	clearHTML := rec.Body.String()
	for _, want := range []string{
		fmt.Sprintf(`id="active-proposal-id" name="active_id" value="%d"`, pPending.ID),
		`Cleared 1 resolved proposal from inbox`,
		`id="nav-pill-review" class="pill pill-warn" hx-swap-oob="outerHTML">1</span>`,
	} {
		if !strings.Contains(clearHTML, want) {
			t.Errorf("clear-resolved response missing %q\nbody:\n%s", want, clearHTML)
		}
	}

	// 4. GET /api/proposals?unacknowledged=true returns only pPending; full /api/proposals retains all 3.
	apiRec := httptest.NewRecorder()
	srv.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/api/proposals?unacknowledged=true", nil))
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/proposals?unacknowledged=true status = %d", apiRec.Code)
	}
	var inboxResp struct {
		Count     int                `json:"count"`
		Proposals []store.AIProposal `json:"proposals"`
	}
	if err := json.Unmarshal(apiRec.Body.Bytes(), &inboxResp); err != nil {
		t.Fatalf("unmarshal inbox response: %v", err)
	}
	if inboxResp.Count != 1 || inboxResp.Proposals[0].ID != pPending.ID {
		t.Fatalf("inbox proposals = %+v, want only pending #%d", inboxResp.Proposals, pPending.ID)
	}

	// 5. Acknowledging remaining pending proposal via REST API rejects + clears it from inbox and updates nav pill to 0.
	apiAckRec := httptest.NewRecorder()
	srv.ServeHTTP(apiAckRec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/proposals/%d/acknowledge", pPending.ID), nil))
	if apiAckRec.Code != http.StatusOK {
		t.Fatalf("POST /api/proposals/{id}/acknowledge status = %d", apiAckRec.Code)
	}
	gotPending, err := st.GetProposal(ctx, pPending.ID)
	if err != nil {
		t.Fatalf("GetProposal: %v", err)
	}
	if gotPending.Status != store.ProposalRejected || gotPending.AcknowledgedAt == nil {
		t.Fatalf("expected pending proposal transitioned to rejected+acknowledged, got %+v", gotPending)
	}

	// Full history still has all 3 proposals.
	allRec := httptest.NewRecorder()
	srv.ServeHTTP(allRec, httptest.NewRequest(http.MethodGet, "/api/proposals", nil))
	var allResp struct {
		Count int `json:"count"`
	}
	_ = json.Unmarshal(allRec.Body.Bytes(), &allResp)
	if allResp.Count != 3 {
		t.Fatalf("full proposal history count = %d, want 3", allResp.Count)
	}

	// 404 on nonexistent proposal ID.
	nfRec := httptest.NewRecorder()
	srv.ServeHTTP(nfRec, httptest.NewRequest(http.MethodPost, "/api/proposals/999999/acknowledge", nil))
	if nfRec.Code != http.StatusNotFound {
		t.Fatalf("acknowledge nonexistent status = %d, want 404", nfRec.Code)
	}
}

func TestNavCountsUI_LiveSSETriggerAndOOBPills(t *testing.T) {
	t.Parallel()
	srv, st, _, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// Layout renders all 4 nav pill IDs and the SSE /ui/nav/counts trigger (without job.progress).
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`hx-get="/ui/nav/counts"`,
		`hx-swap="none"`,
		`sse:book.updated`,
		`sse:proposal.created`,
		`sse:job.queued`,
		`sse:job.completed`,
		`id="nav-pill-incoming"`,
		`id="nav-pill-library"`,
		`id="nav-pill-review"`,
		`id="nav-pill-jobs"`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("layout HTML missing %q", want)
		}
	}
	if strings.Contains(pageHTML, `hx-get="/ui/nav/counts"`) && strings.Contains(pageHTML, `sse:job.progress`) {
		t.Errorf("nav counts trigger should not subscribe to high-frequency sse:job.progress")
	}

	// Empty state: all zero, jobs status pill renders calm Idle state.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/nav/counts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/nav/counts status = %d, want 200", rec.Code)
	}
	emptyHTML := rec.Body.String()
	for _, want := range []string{
		`<span id="nav-pill-incoming" class="pill" hx-swap-oob="outerHTML">0</span>`,
		`<span id="nav-pill-library" class="pill" hx-swap-oob="outerHTML">0</span>`,
		`<span id="nav-pill-review" class="pill" hx-swap-oob="outerHTML">0</span>`,
		`<span id="nav-pill-jobs" class="jobs-pill is-idle" title="Job queue idle - click for Jobs &amp; History" hx-swap-oob="outerHTML"><span class="jobs-dot" aria-hidden="true"></span><span class="jobs-label">Jobs</span><span class="jobs-idle-tag">Idle</span></span>`,
	} {
		if !strings.Contains(emptyHTML, want) {
			t.Errorf("empty /ui/nav/counts missing %q\nbody:\n%s", want, emptyHTML)
		}
	}

	// Seed 1 incoming book, 1 shelved library book, 1 pending proposal, and 1 queued job.
	inID, _ := identity.NewForgeID()
	libID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{ForgeID: inID, Disposition: store.DispositionIncoming, RelativePath: "in.m4b"}); err != nil {
		t.Fatalf("CreateBook incoming: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{ForgeID: libID, Disposition: store.DispositionShelved, RelativePath: "lib/book.m4b"}); err != nil {
		t.Fatalf("CreateBook library: %v", err)
	}
	if _, err := st.CreateProposal(ctx, store.AIProposal{ForgeID: inID, Status: store.ProposalPending, Confidence: 0.8, Provider: "local", Model: "m"}); err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	if _, err := st.CreateJob(ctx, store.Job{Type: store.JobTypeScan, Status: store.JobStatusQueued}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/nav/counts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/nav/counts populated status = %d, want 200", rec.Code)
	}
	popHTML := rec.Body.String()
	for _, want := range []string{
		`<span id="nav-pill-incoming" class="pill" hx-swap-oob="outerHTML">1</span>`,
		`<span id="nav-pill-library" class="pill" hx-swap-oob="outerHTML">1</span>`,
		`<span id="nav-pill-review" class="pill pill-warn" hx-swap-oob="outerHTML">1</span>`,
		`<span id="nav-pill-jobs" class="jobs-pill is-active" title="1 active (0 running, 1 queued) - click for Jobs &amp; History" hx-swap-oob="outerHTML"><span class="jobs-dot is-pulsing" aria-hidden="true"></span><span class="jobs-label">Jobs</span><span class="pill pill-ok">1 active</span></span>`,
	} {
		if !strings.Contains(popHTML, want) {
			t.Errorf("populated /ui/nav/counts missing %q\nbody:\n%s", want, popHTML)
		}
	}
}

func TestFaviconEndpointsAndLayoutLinks(t *testing.T) {
	t.Parallel()
	srv, _, _, _ := setupPlayerTestServer(t)

	// Layout links SVG, 32x32 PNG, and Apple touch icon.
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", pageRec.Code)
	}
	pageHTML := pageRec.Body.String()
	for _, want := range []string{
		`<link rel="icon" type="image/svg+xml" href="/static/favicon.svg">`,
		`<link rel="icon" type="image/png" sizes="32x32" href="/static/favicon-32x32.png">`,
		`<link rel="apple-touch-icon" sizes="180x180" href="/static/apple-touch-icon.png">`,
	} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("layout HTML missing %q", want)
		}
	}

	// All favicon endpoints serve non-empty assets with expected Content-Type.
	cases := []struct {
		path     string
		wantType string
	}{
		{path: "/static/favicon.svg", wantType: "image/svg+xml"},
		{path: "/static/favicon-32x32.png", wantType: "image/png"},
		{path: "/static/apple-touch-icon.png", wantType: "image/png"},
		{path: "/favicon.ico", wantType: "image/x-icon"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", tc.path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, tc.wantType) {
			t.Errorf("GET %s Content-Type = %q, want substring %q", tc.path, ct, tc.wantType)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("GET %s returned empty body", tc.path)
		}
	}
}

func TestJobsQueueColumns_StartedEndDurationAndErrorOrder(t *testing.T) {
	t.Parallel()
	srv, st, _, _ := setupPlayerTestServer(t)
	ctx := context.Background()

	// Seed completed (2m05s), sub-second completed (<1s), failed (1h02m03s), and running jobs.
	tStartDone := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	tEndDone := tStartDone.Add(2*time.Minute + 5*time.Second)
	if _, err := st.CreateJob(ctx, store.Job{
		Type:        store.JobTypeConvert,
		Status:      store.JobStatusDone,
		ProgressPct: 100,
		StartedAt:   &tStartDone,
		FinishedAt:  &tEndDone,
	}); err != nil {
		t.Fatalf("CreateJob done: %v", err)
	}

	tStartFast := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	tEndFast := tStartFast.Add(350 * time.Millisecond)
	if _, err := st.CreateJob(ctx, store.Job{
		Type:        store.JobTypeScan,
		Status:      store.JobStatusDone,
		ProgressPct: 100,
		StartedAt:   &tStartFast,
		FinishedAt:  &tEndFast,
	}); err != nil {
		t.Fatalf("CreateJob fast: %v", err)
	}

	tStartFail := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	tEndFail := tStartFail.Add(time.Hour + 2*time.Minute + 3*time.Second)
	errMsg := "ffmpeg exited with status 1"
	if _, err := st.CreateJob(ctx, store.Job{
		Type:        store.JobTypeConvert,
		Status:      store.JobStatusFailed,
		ProgressPct: 42,
		Error:       &errMsg,
		StartedAt:   &tStartFail,
		FinishedAt:  &tEndFail,
	}); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	tStartRun := time.Now().UTC().Add(-15 * time.Second)
	if _, err := st.CreateJob(ctx, store.Job{
		Type:        store.JobTypeLibrarySync,
		Status:      store.JobStatusRunning,
		ProgressPct: 50,
		StartedAt:   &tStartRun,
	}); err != nil {
		t.Fatalf("CreateJob running: %v", err)
	}

	// Verify header column order on GET /jobs.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /jobs status = %d, want 200", rec.Code)
	}
	html := rec.Body.String()
	headers := []string{
		">Current Book</th>",
		">Started</th>",
		">End</th>",
		">Duration</th>",
		">Error</th>",
		">Action</th>",
	}
	lastPos := -1
	for _, h := range headers {
		pos := strings.Index(html, h)
		if pos == -1 {
			t.Fatalf("GET /jobs missing header %q", h)
		}
		if pos <= lastPos {
			t.Errorf("header %q appeared out of order (pos=%d, prev=%d)", h, pos, lastPos)
		}
		lastPos = pos
	}

	// Verify formatted start, end, duration, error, and Cancel button on GET /ui/jobs/table.
	tblRec := httptest.NewRecorder()
	srv.ServeHTTP(tblRec, httptest.NewRequest(http.MethodGet, "/ui/jobs/table", nil))
	if tblRec.Code != http.StatusOK {
		t.Fatalf("GET /ui/jobs/table status = %d, want 200", tblRec.Code)
	}
	tblHTML := tblRec.Body.String()
	for _, want := range []string{
		"2026-12-26 10:00:00",
		"2026-12-26 10:02:05",
		">2m05s</td>",
		">&lt;1s</td>",
		"2026-12-26 13:02:03",
		">1h02m03s</td>",
		"ffmpeg exited with status 1",
		">Cancel</button>",
	} {
		if !strings.Contains(tblHTML, want) {
			t.Errorf("GET /ui/jobs/table missing %q\nbody:\n%s", want, tblHTML)
		}
	}
}
