package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_PromptRevisionsAndAISettings(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	rev1, created, err := st.SavePromptRevision(ctx, "metadata_cleanup", "Clean metadata carefully.\n")
	if err != nil {
		t.Fatalf("SavePromptRevision v1: %v", err)
	}
	if !created || rev1.Version != 1 || rev1.Label() != "metadata_cleanup:v1" {
		t.Fatalf("unexpected v1: %+v created=%v", rev1, created)
	}

	// Saving identical text (ignoring trailing whitespace) must NOT mint a new revision.
	rev1Again, createdAgain, err := st.SavePromptRevision(ctx, "metadata_cleanup", "Clean metadata carefully.   ")
	if err != nil {
		t.Fatalf("SavePromptRevision duplicate: %v", err)
	}
	if createdAgain || rev1Again.ID != rev1.ID || rev1Again.Version != 1 {
		t.Fatalf("expected unchanged revision, got %+v created=%v", rev1Again, createdAgain)
	}

	rev2, created2, err := st.SavePromptRevision(ctx, "metadata_cleanup", "Clean metadata even more strictly.")
	if err != nil {
		t.Fatalf("SavePromptRevision v2: %v", err)
	}
	if !created2 || rev2.Version != 2 {
		t.Fatalf("expected v2, got %+v created=%v", rev2, created2)
	}

	history, err := st.ListPromptRevisions(ctx, "metadata_cleanup")
	if err != nil {
		t.Fatalf("ListPromptRevisions: %v", err)
	}
	if len(history) != 2 || history[0].Version != 2 || history[1].Version != 1 {
		t.Fatalf("unexpected history: %+v", history)
	}

	// Singleton AI settings.
	if _, err := st.GetAISettings(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("initial GetAISettings err = %v, want ErrNotFound", err)
	}

	saved, err := st.SaveAISettings(ctx, store.AISettings{
		Enabled:            true,
		ActiveProvider:     "local",
		FallbackProvider:   "gemini",
		AutoApplyThreshold: 0.92,
		LocalBaseURL:       "http://172.28.0.1:8081/v1",
		LocalModel:         "qwen2.5-14b-instruct",
		ActivePromptID:     &rev2.ID,
	})
	if err != nil {
		t.Fatalf("SaveAISettings: %v", err)
	}
	if !saved.Enabled || saved.LocalModel != "qwen2.5-14b-instruct" || saved.ActivePromptID == nil || *saved.ActivePromptID != rev2.ID {
		t.Fatalf("unexpected saved settings: %+v", saved)
	}
}
