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
