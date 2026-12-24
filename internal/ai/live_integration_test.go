//go:build integration

package ai_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
)

func TestLiveLocalOpenAICompatAdapter(t *testing.T) {
	baseURL := os.Getenv("FORGE_TEST_AI_BASE_URL")
	model := os.Getenv("FORGE_TEST_AI_MODEL")
	apiKey := os.Getenv("FORGE_TEST_AI_API_KEY")
	if baseURL == "" || model == "" {
		t.Skip("set FORGE_TEST_AI_BASE_URL and FORGE_TEST_AI_MODEL (and optional FORGE_TEST_AI_API_KEY) to run live local AI test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	adapter := ai.NewOpenAICompatAdapter(ai.OpenAICompatOptions{
		BaseURL: baseURL,
		Model:   model,
		APIKey:  config.Secret(apiKey),
		Timeout: 90 * time.Second,
	})

	// 1. Verify model discovery works against the live endpoint.
	models, err := adapter.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels(%s): %v", baseURL, err)
	}
	if len(models) == 0 {
		t.Fatal("ListModels returned 0 models")
	}
	t.Logf("discovered %d models on local endpoint", len(models))

	// 2. Verify structured cleanup proposal on real-world messy audiobook tags.
	forgeID, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	year := 2026
	req := ai.CleanRequest{
		ForgeID:       forgeID,
		Filename:      "The Rise of the Mech Smith Book 1.m4b",
		PromptVersion: "metadata_cleanup:v1",
		CurrentTags: media.Metadata{
			ForgeID:     forgeID,
			Author:      "Matthew Kent",
			Title:       "The Rise of the Mech Smith",
			Album:       "The Rise of the Mech Smith (Unabridged)",
			Subtitle:    "The Forge",
			Series:      "The Rise of the Mech Smith",
			SeriesIndex: "1",
			Narrator:    "Sean Redfield",
			Year:        &year,
			Genre:       "Abenteuer, Space Opera",
			Publisher:   "Peregrineepress",
			Language:    "English",
			AudibleASIN: "B0HK1B4BBF",
		},
	}

	prop, err := adapter.Propose(ctx, req)
	if err != nil {
		t.Fatalf("Propose(%s): %v", model, err)
	}
	t.Logf("live proposal: confidence=%.2f reasoning=%q diff=%q", prop.Confidence, prop.Reasoning, prop.DiffSummary(req.CurrentTags))
	if prop.ForgeID != forgeID {
		t.Errorf("ForgeID = %q, want %q", prop.ForgeID, forgeID)
	}
	if prop.Confidence < 0 || prop.Confidence > 1 {
		t.Errorf("Confidence out of range: %v", prop.Confidence)
	}
}
