package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

// HealthResponse is returned by GET /api/health.
type HealthResponse struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	Built         string `json:"built"`
	JournalMode   string `json:"journal_mode"`
	SchemaVersion int    `json:"schema_version"`
	SecretBackend string `json:"secret_backend"`
}

// Client is a thin HTTP/JSON + SSE client over a running `forge serve` daemon.
// Both the Bubble Tea TUI and headless CLI commands consume this client so all
// interfaces share one API surface and stay in sync.
type Client struct {
	baseURL    string
	httpClient *http.Client
	sseClient  *http.Client
}

// NewClient constructs a Client targeting baseURL (e.g. "http://127.0.0.1:8484").
func NewClient(baseURL string, httpClient *http.Client) *Client {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	// Separate client with no overall request timeout for long-lived SSE streams.
	sseClient := &http.Client{Transport: httpClient.Transport}
	return &Client{
		baseURL:    base,
		httpClient: httpClient,
		sseClient:  sseClient,
	}
}

// BaseURL returns the normalized daemon URL.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// Health checks whether the target forge daemon is reachable and healthy.
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	var resp HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/health", nil, &resp); err != nil {
		return HealthResponse{}, err
	}
	return resp, nil
}

// ListBooks fetches books matching optional search query and disposition.
func (c *Client) ListBooks(ctx context.Context, search string, disposition store.Disposition) ([]store.Book, error) {
	params := url.Values{}
	if strings.TrimSpace(search) != "" {
		params.Set("q", strings.TrimSpace(search))
	}
	if disposition != "" {
		params.Set("disposition", string(disposition))
	}
	path := "/api/books"
	if encoded := params.Encode(); encoded != "" {
		path += "?" + encoded
	}

	var envelope struct {
		Books []store.Book `json:"books"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return nil, err
	}
	return envelope.Books, nil
}

// CleanBook queues an AI metadata cleanup job for forgeID on the daemon.
func (c *Client) CleanBook(ctx context.Context, forgeID string) (store.Job, error) {
	var envelope struct {
		Job store.Job `json:"job"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/books/"+url.PathEscape(forgeID)+"/clean", nil, &envelope); err != nil {
		return store.Job{}, err
	}
	return envelope.Job, nil
}

// ListProposals fetches AI proposals with optional status and forgeID filters.
func (c *Client) ListProposals(ctx context.Context, status store.ProposalStatus, forgeID string) ([]store.AIProposal, error) {
	params := url.Values{}
	if status != "" {
		params.Set("status", string(status))
	}
	if forgeID != "" {
		params.Set("forge_id", forgeID)
	}
	path := "/api/proposals"
	if encoded := params.Encode(); encoded != "" {
		path += "?" + encoded
	}

	var envelope struct {
		Proposals []store.AIProposal `json:"proposals"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return nil, err
	}
	return envelope.Proposals, nil
}

// ApproveProposal approves and applies a proposal, optionally supplying edited changes.
func (c *Client) ApproveProposal(ctx context.Context, proposalID int64, override *ai.ProposedMetadata) (store.Operation, error) {
	var body any
	if override != nil {
		body = map[string]any{"changes": override}
	}
	var envelope struct {
		Operation store.Operation `json:"operation"`
	}
	path := fmt.Sprintf("/api/proposals/%d/approve", proposalID)
	if err := c.doJSON(ctx, http.MethodPost, path, body, &envelope); err != nil {
		return store.Operation{}, err
	}
	return envelope.Operation, nil
}

// RejectProposal marks a proposal rejected.
func (c *Client) RejectProposal(ctx context.Context, proposalID int64) error {
	path := fmt.Sprintf("/api/proposals/%d/reject", proposalID)
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// ListInboxProposals fetches unacknowledged AI proposals for the active Review Inbox.
func (c *Client) ListInboxProposals(ctx context.Context) ([]store.AIProposal, error) {
	var envelope struct {
		Proposals []store.AIProposal `json:"proposals"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/proposals?unacknowledged=true", nil, &envelope); err != nil {
		return nil, err
	}
	return envelope.Proposals, nil
}

// AcknowledgeProposal acknowledges and clears a single proposal from the Review Inbox.
func (c *Client) AcknowledgeProposal(ctx context.Context, proposalID int64) error {
	path := fmt.Sprintf("/api/proposals/%d/acknowledge", proposalID)
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// AcknowledgeResolvedProposals clears all non-pending resolved proposals from the Review Inbox.
func (c *Client) AcknowledgeResolvedProposals(ctx context.Context) (int64, error) {
	var envelope struct {
		Acknowledged int64 `json:"acknowledged"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/proposals/acknowledge-resolved", nil, &envelope); err != nil {
		return 0, err
	}
	return envelope.Acknowledged, nil
}

// ListJobs fetches queued, running, and recent jobs.
func (c *Client) ListJobs(ctx context.Context, status store.JobStatus) ([]store.Job, error) {
	path := "/api/jobs"
	if status != "" {
		path += "?status=" + url.QueryEscape(string(status))
	}
	var envelope struct {
		Jobs []store.Job `json:"jobs"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return nil, err
	}
	return envelope.Jobs, nil
}

// CancelJob requests cancellation of a queued or running job.
func (c *Client) CancelJob(ctx context.Context, jobID int64) (bool, error) {
	var envelope struct {
		Cancelled bool `json:"cancelled"`
	}
	path := fmt.Sprintf("/api/jobs/%d/cancel", jobID)
	if err := c.doJSON(ctx, http.MethodPost, path, nil, &envelope); err != nil {
		return false, err
	}
	return envelope.Cancelled, nil
}

// TriggerScan enqueues a scan job on the daemon.
func (c *Client) TriggerScan(ctx context.Context) (store.Job, error) {
	var envelope struct {
		Job store.Job `json:"job"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/pipeline/scan", nil, &envelope); err != nil {
		return store.Job{}, err
	}
	return envelope.Job, nil
}

// TriggerRun enqueues a gated pipeline run job on the daemon (processes ready incoming books).
func (c *Client) TriggerRun(ctx context.Context, skipSettle bool) (store.Job, error) {
	path := "/api/pipeline/run"
	if skipSettle {
		path += "?skip_settle=true"
	}
	var envelope struct {
		Job store.Job `json:"job"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, nil, &envelope); err != nil {
		return store.Job{}, err
	}
	return envelope.Job, nil
}

// TriggerLibrarySync enqueues an on-demand library_dir import/sync job on the daemon.
func (c *Client) TriggerLibrarySync(ctx context.Context) (store.Job, error) {
	var envelope struct {
		Job store.Job `json:"job"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/library/sync", nil, &envelope); err != nil {
		return store.Job{}, err
	}
	return envelope.Job, nil
}

// ToggleBookReady toggles include_in_run for an incoming book on the daemon.
func (c *Client) ToggleBookReady(ctx context.Context, forgeID string, include *bool) (store.Book, error) {
	var body any
	if include != nil {
		body = map[string]any{"include_in_run": *include}
	}
	var envelope struct {
		Book store.Book `json:"book"`
	}
	path := "/api/books/" + url.PathEscape(forgeID) + "/ready"
	if err := c.doJSON(ctx, http.MethodPost, path, body, &envelope); err != nil {
		return store.Book{}, err
	}
	return envelope.Book, nil
}

// UpdateBookMetadata saves metadata edits for a book via the daemon.
func (c *Client) UpdateBookMetadata(ctx context.Context, forgeID string, req BookMetadataUpdateRequest) (store.Book, error) {
	var envelope struct {
		Book store.Book `json:"book"`
	}
	path := "/api/books/" + url.PathEscape(forgeID) + "/metadata"
	if err := c.doJSON(ctx, http.MethodPut, path, req, &envelope); err != nil {
		return store.Book{}, err
	}
	return envelope.Book, nil
}

// SearchBookAudible queries Audible for ranked matches for a book.
func (c *Client) SearchBookAudible(ctx context.Context, forgeID string, req AudibleSearchRequest) (AudibleSearchResponse, error) {
	var resp AudibleSearchResponse
	path := "/api/books/" + url.PathEscape(forgeID) + "/audible/search"
	if err := c.doJSON(ctx, http.MethodPost, path, req, &resp); err != nil {
		return AudibleSearchResponse{}, err
	}
	return resp, nil
}

// ListOperations fetches recent operations (optionally scoped to one forgeID).
func (c *Client) ListOperations(ctx context.Context, forgeID string, limit int) ([]store.Operation, error) {
	params := url.Values{}
	if forgeID != "" {
		params.Set("forge_id", forgeID)
	}
	if limit > 0 {
		params.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/operations"
	if encoded := params.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var envelope struct {
		Operations []store.Operation `json:"operations"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &envelope); err != nil {
		return nil, err
	}
	return envelope.Operations, nil
}

// RevertOperation reverts a recorded operation on the daemon.
func (c *Client) RevertOperation(ctx context.Context, opID int64) (store.Operation, error) {
	var envelope struct {
		RevertOperation store.Operation `json:"revert_operation"`
	}
	path := fmt.Sprintf("/api/operations/%d/revert", opID)
	if err := c.doJSON(ctx, http.MethodPost, path, nil, &envelope); err != nil {
		return store.Operation{}, err
	}
	return envelope.RevertOperation, nil
}

// GetSettings fetches redacted runtime AI settings.
func (c *Client) GetSettings(ctx context.Context) (SettingsResponse, error) {
	var resp SettingsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/settings", nil, &resp); err != nil {
		return SettingsResponse{}, err
	}
	return resp, nil
}

// SubscribeEvents connects to /api/events and streams live jobs.Event values until
// ctx is cancelled or the server closes the stream.
func (c *Client) SubscribeEvents(ctx context.Context) (<-chan jobs.Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/events", nil)
	if err != nil {
		return nil, fmt.Errorf("building SSE request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.sseClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connecting to SSE stream %s: %w", c.baseURL+"/api/events", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("SSE endpoint returned HTTP %d", resp.StatusCode)
	}

	out := make(chan jobs.Event, 32)
	go func() {
		defer close(out)
		defer resp.Body.Close()

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)

		var dataLines []string
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if len(dataLines) > 0 {
					raw := strings.Join(dataLines, "\n")
					dataLines = dataLines[:0]
					var evt jobs.Event
					if err := json.Unmarshal([]byte(raw), &evt); err == nil {
						select {
						case out <- evt:
						case <-ctx.Done():
							return
						}
					}
				}
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if payload, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimSpace(payload))
			}
		}
	}()

	return out, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, dest any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request body: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("building %s %s request: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s failed: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("reading response from %s %s: %w", method, path, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errEnv) == nil && errEnv.Error != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errEnv.Error)
		}
		return fmt.Errorf("HTTP %d from %s %s: %s", resp.StatusCode, method, path, strings.TrimSpace(string(raw)))
	}

	if dest != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, dest); err != nil {
			return fmt.Errorf("decoding response from %s %s: %w", method, path, err)
		}
	}
	return nil
}
