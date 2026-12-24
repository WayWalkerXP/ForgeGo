package ai_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/config"
)

func TestOpenAICompatAdapter_ListModelsAndPropose(t *testing.T) {
	t.Parallel()

	var (
		gotAuth           string
		gotResponseFormat string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen2.5-14b-instruct","owned_by":"local"},{"id":"llama3.1:8b","owned_by":"local"}]}`))
		case "/v1/chat/completions":
			var body struct {
				ResponseFormat struct {
					Type string `json:"type"`
				} `json:"response_format"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotResponseFormat = body.ResponseFormat.Type
			_, _ = w.Write([]byte(`{
				"choices": [{
					"message": {
						"content": "{\"forge_id\":\"01920000-0000-7000-8000-000000000010\",\"confidence\":0.93,\"reasoning\":\"Stripped Unabridged suffix.\",\"changes\":{\"album\":\"The Rise of the Mech Smith\",\"series_index\":\"1\"}}"
					}
				}]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter := ai.NewOpenAICompatAdapter(ai.OpenAICompatOptions{
		BaseURL: srv.URL + "/v1",
		Model:   "qwen2.5-14b-instruct",
		APIKey:  config.Secret("test-local-token"),
	})

	ctx := context.Background()
	models, err := adapter.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 2 || models[0].ID != "llama3.1:8b" || models[1].ID != "qwen2.5-14b-instruct" {
		t.Fatalf("unexpected sorted models: %+v", models)
	}
	if gotAuth != "Bearer test-local-token" {
		t.Errorf("Authorization header = %q, want Bearer test-local-token", gotAuth)
	}

	prop, err := adapter.Propose(ctx, ai.CleanRequest{
		ForgeID:  "01920000-0000-7000-8000-000000000010",
		Filename: "The Rise of the Mech Smith Book 1.m4b",
	})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if gotResponseFormat != "json_object" {
		t.Errorf("response_format.type = %q, want json_object", gotResponseFormat)
	}
	if prop.Provider != config.ProviderLocal || prop.Model != "qwen2.5-14b-instruct" || prop.Confidence != 0.93 {
		t.Fatalf("unexpected proposal: %+v", prop)
	}
	if prop.Changes.Album == nil || *prop.Changes.Album != "The Rise of the Mech Smith" {
		t.Errorf("unexpected proposed album: %v", prop.Changes.Album)
	}
}

func TestGeminiAdapter_ListModelsAndPropose(t *testing.T) {
	t.Parallel()

	var (
		gotAPIKey   string
		gotMimeType string
		hasSchema   bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1beta/models":
			_, _ = w.Write([]byte(`{
				"models": [
					{"name":"models/gemini-2.5-flash","displayName":"Gemini 2.5 Flash","supportedGenerationMethods":["generateContent"]},
					{"name":"models/text-embedding-004","displayName":"Embedding","supportedGenerationMethods":["embedContent"]}
				]
			}`))
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			var body struct {
				GenerationConfig struct {
					ResponseMimeType string         `json:"responseMimeType"`
					ResponseSchema   map[string]any `json:"responseSchema"`
				} `json:"generationConfig"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotMimeType = body.GenerationConfig.ResponseMimeType
			hasSchema = len(body.GenerationConfig.ResponseSchema) > 0

			_, _ = w.Write([]byte(`{
				"candidates": [{
					"content": {
						"parts": [{
							"text": "{\"forge_id\":\"01920000-0000-7000-8000-000000000020\",\"confidence\":0.96,\"reasoning\":\"Matched Audible title.\",\"changes\":{\"title\":\"Empire in Black and Gold\",\"album\":\"Empire in Black and Gold\",\"author\":\"Adrian Tchaikovsky\",\"series\":\"Shadows of the Apt\",\"series_index\":\"1\"}}"
						}]
					}
				}]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter := ai.NewGeminiAdapter(ai.GeminiOptions{
		BaseURL: srv.URL,
		Model:   "gemini-2.5-flash",
		APIKey:  config.Secret("test-gemini-key"),
	})

	ctx := context.Background()
	models, err := adapter.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 1 || models[0].ID != "gemini-2.5-flash" {
		t.Fatalf("unexpected gemini models: %+v", models)
	}
	if gotAPIKey != "test-gemini-key" {
		t.Errorf("x-goog-api-key = %q, want test-gemini-key", gotAPIKey)
	}

	prop, err := adapter.Propose(ctx, ai.CleanRequest{
		ForgeID:  "01920000-0000-7000-8000-000000000020",
		Filename: "Book 1 - Empire in Black and Gold.m4b",
	})
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if gotMimeType != "application/json" || !hasSchema {
		t.Errorf("expected responseMimeType=application/json and responseSchema, got mime=%q hasSchema=%v", gotMimeType, hasSchema)
	}
	if prop.Provider != config.ProviderGemini || prop.Changes.Author == nil || *prop.Changes.Author != "Adrian Tchaikovsky" {
		t.Fatalf("unexpected gemini proposal: %+v", prop)
	}
}
