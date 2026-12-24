package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
)

// OpenAICompatAdapter talks to Ollama, llama.cpp, vLLM, Open WebUI, or any
// OpenAI-compatible /v1/chat/completions and /v1/models endpoint.
type OpenAICompatAdapter struct {
	baseURL    string
	model      string
	apiKey     config.Secret
	httpClient *http.Client
}

// OpenAICompatOptions configures an OpenAICompatAdapter.
type OpenAICompatOptions struct {
	BaseURL    string
	Model      string
	APIKey     config.Secret
	Timeout    time.Duration
	HTTPClient *http.Client
}

// NewOpenAICompatAdapter constructs a local/OpenAI-compatible AI provider adapter.
func NewOpenAICompatAdapter(opts OpenAICompatOptions) *OpenAICompatAdapter {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	return &OpenAICompatAdapter{
		baseURL:    normalizeOpenAIBaseURL(opts.BaseURL),
		model:      strings.TrimSpace(opts.Model),
		apiKey:     opts.APIKey,
		httpClient: client,
	}
}

// Name returns the canonical provider name ("local").
func (a *OpenAICompatAdapter) Name() string {
	return config.ProviderLocal
}

// Model returns the configured model identifier.
func (a *OpenAICompatAdapter) Model() string {
	return a.model
}

// ListModels queries GET {baseURL}/models to enumerate available models for selection.
func (a *OpenAICompatAdapter) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if a.baseURL == "" {
		return nil, fmt.Errorf("%w: local base_url is empty", ErrProviderUnavailable)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("building models request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if !a.apiKey.IsEmpty() {
		req.Header.Set("Authorization", "Bearer "+a.apiKey.Value())
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listing models from %s: %w", a.baseURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("reading models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models endpoint returned HTTP %d: %s", resp.StatusCode, truncateText(string(body), 300))
	}

	var parsed struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decoding models JSON: %w", err)
	}

	models := make([]ModelInfo, 0, len(parsed.Data))
	for _, m := range parsed.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			models = append(models, ModelInfo{
				ID:          id,
				DisplayName: id,
				OwnedBy:     m.OwnedBy,
			})
		}
	}
	sort.Slice(models, func(i, j int) bool {
		return models[i].ID < models[j].ID
	})
	return models, nil
}

// Propose sends a structured metadata cleanup request to /chat/completions.
func (a *OpenAICompatAdapter) Propose(ctx context.Context, req CleanRequest) (CleanProposal, error) {
	if a.baseURL == "" || a.model == "" {
		return CleanProposal{}, fmt.Errorf("%w: local base_url and model are required", ErrProviderUnavailable)
	}

	systemPrompt, userPrompt := BuildMessages(req)

	payload := map[string]any{
		"model":       a.model,
		"temperature": 0.1,
		"response_format": map[string]string{
			"type": "json_object",
		},
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return CleanProposal{}, fmt.Errorf("marshaling chat completion request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return CleanProposal{}, fmt.Errorf("building chat completion request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if !a.apiKey.IsEmpty() {
		httpReq.Header.Set("Authorization", "Bearer "+a.apiKey.Value())
	}

	resp, err := a.httpClient.Do(httpReq)
	if err != nil {
		return CleanProposal{}, fmt.Errorf("calling local AI endpoint: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return CleanProposal{}, fmt.Errorf("reading local AI response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return CleanProposal{}, fmt.Errorf("local AI endpoint returned HTTP %d: %s", resp.StatusCode, truncateText(string(respBody), 400))
	}

	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &completion); err != nil {
		return CleanProposal{}, fmt.Errorf("decoding chat completion envelope: %w", err)
	}
	if len(completion.Choices) == 0 || strings.TrimSpace(completion.Choices[0].Message.Content) == "" {
		return CleanProposal{}, fmt.Errorf("%w: local AI returned empty content", ErrInvalidProposal)
	}

	proposal, err := ParseAndValidateProposal(completion.Choices[0].Message.Content, req)
	if err != nil {
		return CleanProposal{}, err
	}
	proposal.Provider = a.Name()
	proposal.Model = a.Model()
	return proposal, nil
}

func normalizeOpenAIBaseURL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return ""
	}
	return u
}

func truncateText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
