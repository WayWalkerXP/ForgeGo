package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/ai"
	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestClient_EndToEndRESTAndSSESync(t *testing.T) {
	t.Parallel()
	fx := newTestFixture(t)
	ctx := context.Background()

	ts := httptest.NewServer(fx.srv.Handler())
	defer ts.Close()

	client := api.NewClient(ts.URL, ts.Client())

	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("client.Health: %v", err)
	}
	if health.Status != "ok" || health.JournalMode != "wal" {
		t.Fatalf("unexpected health: %+v", health)
	}

	m4bPath, forgeID := makeFixtureM4B(t, fx.incoming, "ClientSync.m4b")
	if _, err := fx.store.CreateBook(ctx, store.Book{
		ForgeID:      forgeID,
		RelativePath: filepath.Base(m4bPath),
		Disposition:  store.DispositionPendingReview,
		Author:       "Frank Herbert",
		Title:        "Dune (Unabridged)",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	strPtr := func(s string) *string { return &s }
	propJSON, _ := json.Marshal(ai.CleanProposal{
		ForgeID:    forgeID,
		Confidence: 0.88,
		Reasoning:  "Strip marketing suffix.",
		Changes:    ai.ProposedMetadata{Title: strPtr("Dune"), Album: strPtr("Dune")},
	})
	prop, err := fx.store.CreateProposal(ctx, store.AIProposal{
		ForgeID:       forgeID,
		Status:        store.ProposalPending,
		Confidence:    0.88,
		Provider:      "local",
		Model:         "qwen2.5-14b-instruct",
		PromptVersion: "metadata_cleanup:v1",
		ProposedJSON:  string(propJSON),
		DiffSummary:   `album: "Dune (Unabridged)" -> "Dune"`,
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	sseCtx, sseCancel := context.WithTimeout(ctx, 4*time.Second)
	defer sseCancel()
	eventsCh, err := client.SubscribeEvents(sseCtx)
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}

	books, err := client.ListBooks(ctx, "Herbert", "")
	if err != nil || len(books) != 1 {
		t.Fatalf("ListBooks = %+v (err=%v)", books, err)
	}

	op, err := client.ApproveProposal(ctx, prop.ID, nil)
	if err != nil {
		t.Fatalf("ApproveProposal: %v", err)
	}

	// Confirm SSE client receives the proposal.resolved event live.
	select {
	case evt := <-eventsCh:
		if evt.Type != jobs.EventProposalResolved && evt.Type != jobs.EventOperationRecorded {
			t.Errorf("unexpected SSE event type %q", evt.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live SSE event after ApproveProposal")
	}

	// Revert via client and confirm book title restored.
	if _, err := client.RevertOperation(ctx, op.ID); err != nil {
		t.Fatalf("RevertOperation: %v", err)
	}
	booksAfter, err := client.ListBooks(ctx, "", "")
	if err != nil || len(booksAfter) != 1 || booksAfter[0].Title != "Dune (Unabridged)" {
		t.Fatalf("books after revert = %+v (err=%v)", booksAfter, err)
	}
}
