package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_ProposalsCRUD(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01940000-0000-7000-8000-000000000001",
		RelativePath: "incoming/messy.m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	p1, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:       book.ForgeID,
		Confidence:    0.72,
		Provider:      "local",
		Model:         "qwen2.5:14b",
		PromptVersion: "v1",
		ProposedJSON:  `{"author":"Brandon Sanderson","title":"Mistborn"}`,
		DiffSummary:   "author: Sanderson -> Brandon Sanderson",
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	if p1.Status != store.ProposalPending {
		t.Errorf("default status = %q, want pending", p1.Status)
	}

	p2, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:      book.ForgeID,
		Status:       store.ProposalAutoApplied,
		Confidence:   0.96,
		Provider:     "gemini",
		Model:        "gemini-2.5-flash",
		ProposedJSON: `{"series":"Mistborn","series_index":"01"}`,
	})
	if err != nil {
		t.Fatalf("CreateProposal 2: %v", err)
	}

	pending, err := st.ListProposals(ctx, store.ProposalFilter{Status: store.ProposalPending})
	if err != nil {
		t.Fatalf("ListProposals pending: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != p1.ID {
		t.Fatalf("pending proposals = %+v, want p1 only", pending)
	}

	if err := st.UpdateProposalStatus(ctx, p1.ID, store.ProposalApproved, nil); err != nil {
		t.Fatalf("UpdateProposalStatus: %v", err)
	}
	updated, err := st.GetProposal(ctx, p1.ID)
	if err != nil {
		t.Fatalf("GetProposal: %v", err)
	}
	if updated.Status != store.ProposalApproved || updated.ResolvedAt == nil {
		t.Fatalf("expected approved with ResolvedAt set, got %+v", updated)
	}

	allForBook, err := st.ListProposals(ctx, store.ProposalFilter{ForgeID: book.ForgeID})
	if err != nil {
		t.Fatalf("ListProposals by book: %v", err)
	}
	if len(allForBook) != 2 || allForBook[0].ID != p2.ID {
		t.Fatalf("allForBook = %+v, want newest-first [p2, p1]", allForBook)
	}

	// Confidence out of bounds fails validation.
	if _, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:    book.ForgeID,
		Confidence: 1.5,
		Provider:   "local",
		Model:      "m",
	}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("out-of-range confidence err = %v, want ErrInvalidInput", err)
	}
}

func TestStore_AcknowledgeProposals(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01940000-0000-7000-8000-000000000002",
		RelativePath: "incoming/ack.m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	pPending1, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:    book.ForgeID,
		Status:     store.ProposalPending,
		Confidence: 0.75,
		Provider:   "local",
		Model:      "m",
	})
	if err != nil {
		t.Fatalf("CreateProposal pending 1: %v", err)
	}
	pPending2, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:    book.ForgeID,
		Status:     store.ProposalPending,
		Confidence: 0.80,
		Provider:   "local",
		Model:      "m",
	})
	if err != nil {
		t.Fatalf("CreateProposal pending 2: %v", err)
	}
	pAuto, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:    book.ForgeID,
		Status:     store.ProposalAutoApplied,
		Confidence: 0.95,
		Provider:   "local",
		Model:      "m",
	})
	if err != nil {
		t.Fatalf("CreateProposal auto: %v", err)
	}
	pApproved, err := st.CreateProposal(ctx, store.AIProposal{
		ForgeID:    book.ForgeID,
		Status:     store.ProposalApproved,
		Confidence: 0.90,
		Provider:   "local",
		Model:      "m",
	})
	if err != nil {
		t.Fatalf("CreateProposal approved: %v", err)
	}

	// Acknowledge single auto_applied proposal: keeps status and hides from inbox filter.
	ackedAuto, err := st.AcknowledgeProposal(ctx, pAuto.ID)
	if err != nil {
		t.Fatalf("AcknowledgeProposal auto: %v", err)
	}
	if ackedAuto.Status != store.ProposalAutoApplied || ackedAuto.AcknowledgedAt == nil {
		t.Fatalf("unexpected acknowledged auto proposal: %+v", ackedAuto)
	}

	// Acknowledge single pending proposal: transitions to rejected and clears pending status.
	ackedPending, err := st.AcknowledgeProposal(ctx, pPending1.ID)
	if err != nil {
		t.Fatalf("AcknowledgeProposal pending: %v", err)
	}
	if ackedPending.Status != store.ProposalRejected || ackedPending.ResolvedAt == nil || ackedPending.AcknowledgedAt == nil {
		t.Fatalf("unexpected acknowledged pending proposal: %+v", ackedPending)
	}

	inbox, err := st.ListProposals(ctx, store.ProposalFilter{UnacknowledgedOnly: true})
	if err != nil {
		t.Fatalf("ListProposals inbox: %v", err)
	}
	if len(inbox) != 2 {
		t.Fatalf("inbox len = %d, want 2 (pApproved, pPending2)", len(inbox))
	}

	// AcknowledgeResolvedProposals clears pApproved while keeping pPending2 intact.
	cleared, err := st.AcknowledgeResolvedProposals(ctx)
	if err != nil {
		t.Fatalf("AcknowledgeResolvedProposals: %v", err)
	}
	if cleared != 1 {
		t.Fatalf("cleared = %d, want 1 (pApproved)", cleared)
	}

	inboxAfter, err := st.ListProposals(ctx, store.ProposalFilter{UnacknowledgedOnly: true})
	if err != nil {
		t.Fatalf("ListProposals inbox after clear: %v", err)
	}
	if len(inboxAfter) != 1 || inboxAfter[0].ID != pPending2.ID {
		t.Fatalf("inboxAfter = %+v, want [pPending2]", inboxAfter)
	}

	// Full history (UnacknowledgedOnly: false) still retains all 4 rows.
	all, err := st.ListProposals(ctx, store.ProposalFilter{ForgeID: book.ForgeID})
	if err != nil {
		t.Fatalf("ListProposals all: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("all len = %d, want 4", len(all))
	}
	if _, err := st.GetProposal(ctx, pApproved.ID); err != nil {
		t.Fatalf("GetProposal approved: %v", err)
	}

	// Nonexistent proposal returns ErrNotFound.
	if _, err := st.AcknowledgeProposal(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AcknowledgeProposal missing err = %v, want ErrNotFound", err)
	}
}
