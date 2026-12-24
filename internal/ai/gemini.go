package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
)

const defaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

// GeminiAdapter targets Google's Gemini REST API with native JSON responseSchema enforcement.
type GeminiAdapter struct {
	baseURL    string
	model      string
	apiKey     config.Secret
	httpClient *http.Client
}

// GeminiOptions configures a GeminiAdapter.
type GeminiOptions struct {
	BaseURL    string
	Model      string
	APIKey     config.Secret
	Timeout    time.Duration
	HTTPClient *http.Client
}

// NewGeminiAdapter constructs a Gemini API provider adapter.
func NewGeminiAdapter(opts GeminiOptions) *GeminiAdapter {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = defaultGeminiBaseURL
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "gemini-2.5-flash"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	return &GeminiAdapter{
		baseURL:    base,
		model:      model,
		apiKey:     opts.APIKey,
		httpClient: client,
	}
}

// Name returns the canonical provider name ("gemini").
func (g *GeminiAdapter) Name() string {
	return config.ProviderGemini
}

// Model returns the configured Gemini model name.
func (g *GeminiAdapter) Model() string {
	return g.model
}

// ListModels queries GET {baseURL}/v1beta/models and returns models supporting generateContent.
func (g *GeminiAdapter) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if g.apiKey.IsEmpty() {
		return nil, fmt.Errorf("%w: gemini api_key is required", ErrProviderUnavailable)
	}
	endpoint := g.baseURL + "/v1beta/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building gemini models request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-goog-api-key", g.apiKey.Value())

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listing gemini models: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("reading gemini models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gemini models returned HTTP %d: %s", resp.StatusCode, truncateText(string(body), 300))
	}

	var parsed struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decoding gemini models JSON: %w", err)
	}

	models := make([]ModelInfo, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		supportsGenerate := false
		for _, method := range m.SupportedGenerationMethods {
			if method == "generateContent" {
				supportsGenerate = true
				break
			}
		}
		if !supportsGenerate {
			continue
		}
		id := strings.TrimPrefix(strings.TrimSpace(m.Name), "models/")
		if id == "" {
			continue
		}
		display := strings.TrimSpace(m.DisplayName)
		if display == "" {
			display = id
		}
		models = append(models, ModelInfo{
			ID:          id,
			DisplayName: display,
			OwnedBy:     "google",
		})
	}
	sort.Slice(models, func(i, j int) bool {
		return models[i].ID < models[j].ID
	})
	return models, nil
}

// Propose invokes Gemini's generateContent endpoint with structured JSON schema enforcement.
func (g *GeminiAdapter) Propose(ctx context.Context, req CleanRequest) (CleanProposal, error) {
	if g.apiKey.IsEmpty() {
		return CleanProposal{}, fmt.Errorf("%w: gemini api_key is required", ErrProviderUnavailable)
	}

	systemPrompt, userPrompt := BuildMessages(req)
	payload := map[string]any{
		"systemInstruction": map[string]any{
			"parts": []map[string]string{
				{"text": systemPrompt},
			},
		},
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]string{
					{"text": userPrompt},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      0.1,
			"responseMimeType": "application/json",
			"responseSchema":   geminiProposalSchema(),
		},
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return CleanProposal{}, fmt.Errorf("marshaling gemini request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", g.baseURL, url.PathEscape(g.model))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return CleanProposal{}, fmt.Errorf("building gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("x-goog-api-key", g.apiKey.Value())

	resp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return CleanProposal{}, fmt.Errorf("calling gemini endpoint: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return CleanProposal{}, fmt.Errorf("reading gemini response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return CleanProposal{}, fmt.Errorf("gemini endpoint returned HTTP %d: %s", resp.StatusCode, truncateText(string(respBody), 400))
	}

	var envelope struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return CleanProposal{}, fmt.Errorf("decoding gemini response envelope: %w", err)
	}
	if len(envelope.Candidates) == 0 || len(envelope.Candidates[0].Content.Parts) == 0 {
		return CleanProposal{}, fmt.Errorf("%w: gemini returned no candidates", ErrInvalidProposal)
	}

	text := envelope.Candidates[0].Content.Parts[0].Text
	proposal, err := ParseAndValidateProposal(text, req)
	if err != nil {
		return CleanProposal{}, err
	}
	proposal.Provider = g.Name()
	proposal.Model = g.Model()
	return proposal, nil
}

func geminiProposalSchema() map[string]any {
	return map[string]any{
		"type": "OBJECT",
		"properties": map[string]any{
			"forge_id":   map[string]any{"type": "STRING"},
			"confidence": map[string]any{"type": "NUMBER"},
			"reasoning":  map[string]any{"type": "STRING"},
			"changes": map[string]any{
				"type": "OBJECT",
				"properties": map[string]any{
					"author":       map[string]any{"type": "STRING"},
					"title":        map[string]any{"type": "STRING"},
					"album":        map[string]any{"type": "STRING"},
					"subtitle":     map[string]any{"type": "STRING"},
					"series":       map[string]any{"type": "STRING"},
					"series_index": map[string]any{"type": "STRING"},
					"narrator":     map[string]any{"type": "STRING"},
					"year":         map[string]any{"type": "INTEGER"},
					"genre":        map[string]any{"type": "STRING"},
					"publisher":    map[string]any{"type": "STRING"},
					"language":     map[string]any{"type": "STRING"},
					"audible_asin": map[string]any{"type": "STRING"},
				},
			},
		},
		"required": []string{"forge_id", "confidence", "reasoning", "changes"},
	}
}
