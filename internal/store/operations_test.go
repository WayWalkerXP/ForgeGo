package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_OperationsCRUD(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01930000-0000-7000-8000-000000000001",
		RelativePath: "incoming/book.m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	conf := 0.94
	op, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:    book.ForgeID,
		Operation:  store.OperationAIApply,
		Source:     store.SourceAI,
		ModelName:  "gemini-2.5-flash",
		Confidence: &conf,
		BeforeJSON: `{"title":"Book (Unabridged)"}`,
		AfterJSON:  `{"title":"Book"}`,
	})
	if err != nil {
		t.Fatalf("RecordOperation: %v", err)
	}
	if op.ID <= 0 || op.Confidence == nil || *op.Confidence != 0.94 {
		t.Fatalf("unexpected recorded operation: %+v", op)
	}
	if op.RevertedAt != nil {
		t.Errorf("expected nil RevertedAt initially, got %v", op.RevertedAt)
	}

	revertedAt := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.MarkOperationReverted(ctx, op.ID, revertedAt); err != nil {
		t.Fatalf("MarkOperationReverted: %v", err)
	}

	fetched, err := st.GetOperation(ctx, op.ID)
	if err != nil {
		t.Fatalf("GetOperation: %v", err)
	}
	if fetched.RevertedAt == nil || !fetched.RevertedAt.Equal(revertedAt) {
		t.Fatalf("RevertedAt = %v, want %v", fetched.RevertedAt, revertedAt)
	}

	byBook, err := st.ListOperationsByBook(ctx, book.ForgeID, 10)
	if err != nil {
		t.Fatalf("ListOperationsByBook: %v", err)
	}
	if len(byBook) != 1 || byBook[0].ID != op.ID {
		t.Fatalf("ListOperationsByBook = %+v, want 1 match", byBook)
	}

	if err := st.MarkOperationReverted(ctx, 999999, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("MarkOperationReverted missing err = %v, want ErrNotFound", err)
	}
	if _, err := st.RecordOperation(ctx, store.Operation{
		ForgeID:   "non-existent-book",
		Operation: store.OperationMove,
		Source:    store.SourceManual,
	}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("RecordOperation FK violation err = %v, want ErrInvalidInput", err)
	}
}
