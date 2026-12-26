package api_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFullPagesDisableBFCache(t *testing.T) {
	t.Parallel()
	srv, _, _, _, _ := setupArchiveTestServer(t)

	for _, path := range []string{"/", "/library", "/review", "/jobs", "/archive", "/settings"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("GET %s Cache-Control = %q, want no-store", path, cc)
		}
	}
}

func TestSSE_EvictsOldestBrowserStreamPerIP(t *testing.T) {
	t.Parallel()
	srv, _, _, _, _ := setupArchiveTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	openBrowserSSE := func() (*http.Response, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
		if err != nil {
			cancel()
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Chrome/130.0.0.0")
		resp, err := ts.Client().Do(req)
		if err != nil {
			cancel()
			t.Fatalf("GET /api/events: %v", err)
		}
		// Wait for initial ": connected" line so stream is registered.
		line, err := bufio.NewReader(resp.Body).ReadString('\n')
		if err != nil || !strings.Contains(line, "connected") {
			_ = resp.Body.Close()
			cancel()
			t.Fatalf("expected connected comment, got %q (err=%v)", line, err)
		}
		return resp, cancel
	}

	// Open 3 concurrent browser SSE streams (within cap).
	resp1, cancel1 := openBrowserSSE()
	defer func() { cancel1(); _ = resp1.Body.Close() }()
	resp2, cancel2 := openBrowserSSE()
	defer func() { cancel2(); _ = resp2.Body.Close() }()
	resp3, cancel3 := openBrowserSSE()
	defer func() { cancel3(); _ = resp3.Body.Close() }()

	// Monitor stream #1 for server-side EOF eviction.
	closedCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			_, err := resp1.Body.Read(buf)
			if err != nil {
				closedCh <- err
				return
			}
		}
	}()

	// Opening a 4th browser SSE stream from the same IP must evict stream #1 immediately.
	resp4, cancel4 := openBrowserSSE()
	defer func() { cancel4(); _ = resp4.Body.Close() }()

	select {
	case <-closedCh:
		// Stream #1 was cleanly evicted.
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for oldest browser SSE stream to be evicted when cap exceeded")
	}
}
