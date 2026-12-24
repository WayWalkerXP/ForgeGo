package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
)

// SettingsResponse is the safe, secret-redacted settings payload returned by GET /api/settings.
type SettingsResponse struct {
	Enabled            bool    `json:"enabled"`
	ActiveProvider     string  `json:"active_provider"`
	FallbackProvider   string  `json:"fallback_provider"`
	AutoApplyThreshold float64 `json:"auto_apply_threshold"`
	LocalBaseURL       string  `json:"local_base_url"`
	LocalModel         string  `json:"local_model"`
	LocalAPIKeySet     bool    `json:"local_api_key_set"`
	GeminiBaseURL      string  `json:"gemini_base_url"`
	GeminiModel        string  `json:"gemini_model"`
	GeminiAPIKeySet    bool    `json:"gemini_api_key_set"`
	SecretBackend      string  `json:"secret_backend"`
	AudibleRegion      string  `json:"audible_region"`
}

// SettingsUpdateRequest is accepted by PUT /api/settings.
type SettingsUpdateRequest struct {
	Enabled            bool    `json:"enabled"`
	ActiveProvider     string  `json:"active_provider"`
	FallbackProvider   string  `json:"fallback_provider"`
	AutoApplyThreshold float64 `json:"auto_apply_threshold"`
	LocalBaseURL       string  `json:"local_base_url"`
	LocalModel         string  `json:"local_model"`
	LocalAPIKey        string  `json:"local_api_key,omitempty"`
	ClearLocalKey      bool    `json:"clear_local_key,omitempty"`
	GeminiBaseURL      string  `json:"gemini_base_url"`
	GeminiModel        string  `json:"gemini_model"`
	GeminiAPIKey       string  `json:"gemini_api_key,omitempty"`
	ClearGeminiKey     bool    `json:"clear_gemini_key,omitempty"`
}

func (s *Server) currentSettingsResponse(ctx context.Context) SettingsResponse {
	cfg := s.effectiveConfig(ctx)
	return SettingsResponse{
		Enabled:            cfg.AI.Enabled,
		ActiveProvider:     cfg.AI.ActiveProvider,
		FallbackProvider:   cfg.AI.FallbackProvider,
		AutoApplyThreshold: cfg.AI.AutoApplyThreshold,
		LocalBaseURL:       cfg.AI.Local.BaseURL,
		LocalModel:         cfg.AI.Local.Model,
		LocalAPIKeySet:     !cfg.AI.Local.APIKey.IsEmpty() || s.secrets.Has(secrets.KeyLocalAI),
		GeminiBaseURL:      cfg.AI.Gemini.BaseURL,
		GeminiModel:        cfg.AI.Gemini.Model,
		GeminiAPIKeySet:    !cfg.AI.Gemini.APIKey.IsEmpty() || s.secrets.Has(secrets.KeyGeminiAI),
		SecretBackend:      s.secrets.Backend(),
		AudibleRegion:      cfg.Audible.Region,
	}
}

func (s *Server) saveSettings(ctx context.Context, req SettingsUpdateRequest) (SettingsResponse, error) {
	if req.AutoApplyThreshold < 0.0 || req.AutoApplyThreshold > 1.0 {
		return SettingsResponse{}, fmt.Errorf("%w: auto_apply_threshold must be between 0.0 and 1.0", store.ErrInvalidInput)
	}
	active := strings.ToLower(strings.TrimSpace(req.ActiveProvider))
	if active == "" {
		active = config.ProviderLocal
	}
	if active != config.ProviderLocal && active != config.ProviderGemini {
		return SettingsResponse{}, fmt.Errorf("%w: active_provider must be local or gemini", store.ErrInvalidInput)
	}
	fallback := strings.ToLower(strings.TrimSpace(req.FallbackProvider))
	if fallback != "" && fallback != config.ProviderLocal && fallback != config.ProviderGemini {
		return SettingsResponse{}, fmt.Errorf("%w: fallback_provider must be empty, local, or gemini", store.ErrInvalidInput)
	}
	if fallback == active {
		fallback = ""
	}

	if req.ClearLocalKey {
		if err := s.secrets.Delete(secrets.KeyLocalAI); err != nil {
			return SettingsResponse{}, fmt.Errorf("clearing local API key: %w", err)
		}
	} else if key := strings.TrimSpace(req.LocalAPIKey); key != "" {
		if err := s.secrets.Set(secrets.KeyLocalAI, key); err != nil {
			return SettingsResponse{}, fmt.Errorf("saving local API key: %w", err)
		}
	}

	if req.ClearGeminiKey {
		if err := s.secrets.Delete(secrets.KeyGeminiAI); err != nil {
			return SettingsResponse{}, fmt.Errorf("clearing gemini API key: %w", err)
		}
	} else if key := strings.TrimSpace(req.GeminiAPIKey); key != "" {
		if err := s.secrets.Set(secrets.KeyGeminiAI, key); err != nil {
			return SettingsResponse{}, fmt.Errorf("saving gemini API key: %w", err)
		}
	}

	var activePromptID *int64
	if existing, err := s.store.GetAISettings(ctx); err == nil {
		activePromptID = existing.ActivePromptID
	}

	_, err := s.store.SaveAISettings(ctx, store.AISettings{
		Enabled:            req.Enabled,
		ActiveProvider:     active,
		FallbackProvider:   fallback,
		AutoApplyThreshold: req.AutoApplyThreshold,
		LocalBaseURL:       strings.TrimSpace(req.LocalBaseURL),
		LocalModel:         strings.TrimSpace(req.LocalModel),
		GeminiBaseURL:      strings.TrimSpace(req.GeminiBaseURL),
		GeminiModel:        strings.TrimSpace(req.GeminiModel),
		ActivePromptID:     activePromptID,
	})
	if err != nil {
		return SettingsResponse{}, err
	}
	return s.currentSettingsResponse(ctx), nil
}

func (s *Server) listProviderModels(ctx context.Context, provider, baseURL, apiKey string) ([]ai.ModelInfo, error) {
	cfg := s.effectiveConfig(ctx)
	provider = strings.ToLower(strings.TrimSpace(provider))

	switch provider {
	case config.ProviderLocal:
		if strings.TrimSpace(baseURL) == "" {
			baseURL = cfg.AI.Local.BaseURL
		}
		key := config.Secret(strings.TrimSpace(apiKey))
		if key.IsEmpty() {
			key = cfg.AI.Local.APIKey
		}
		adapter := ai.NewOpenAICompatAdapter(ai.OpenAICompatOptions{
			BaseURL: baseURL,
			APIKey:  key,
			Timeout: cfg.AI.RequestTimeout,
		})
		return adapter.ListModels(ctx)
	case config.ProviderGemini:
		if strings.TrimSpace(baseURL) == "" {
			baseURL = cfg.AI.Gemini.BaseURL
		}
		key := config.Secret(strings.TrimSpace(apiKey))
		if key.IsEmpty() {
			key = cfg.AI.Gemini.APIKey
		}
		adapter := ai.NewGeminiAdapter(ai.GeminiOptions{
			BaseURL: baseURL,
			APIKey:  key,
			Timeout: cfg.AI.RequestTimeout,
		})
		return adapter.ListModels(ctx)
	default:
		return nil, fmt.Errorf("%w: unknown provider %q", store.ErrInvalidInput, provider)
	}
}

func (s *Server) handleGetSettingsAPI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.currentSettingsResponse(r.Context()))
}

func (s *Server) handleSaveSettingsAPI(w http.ResponseWriter, r *http.Request) {
	var req SettingsUpdateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid settings JSON")
		return
	}
	updated, err := s.saveSettings(r.Context(), req)
	if err != nil {
		if errors.Is(err, store.ErrInvalidInput) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleListModelsAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"base_url"`
		APIKey   string `json:"api_key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid models request JSON")
		return
	}
	models, err := s.listProviderModels(r.Context(), req.Provider, req.BaseURL, req.APIKey)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleGetPromptsAPI(w http.ResponseWriter, r *http.Request) {
	svc := s.buildAIService(r.Context())
	active, err := svc.ActivePrompt(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, err.Error())
		return
	}
	history, _ := s.store.ListPromptRevisions(r.Context(), ai.PromptPurposeMetadataCleanup)
	writeJSON(w, http.StatusOK, map[string]any{
		"active":  active,
		"history": history,
	})
}

func (s *Server) handleSavePromptAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PromptText string `json:"prompt_text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid prompt JSON")
		return
	}
	svc := s.buildAIService(r.Context())
	rev, created, err := svc.SavePrompt(r.Context(), req.PromptText)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revision": rev,
		"created":  created,
	})
}
