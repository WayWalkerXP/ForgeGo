package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_DuplicateConflictsCRUD(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01970000-0000-7000-8000-000000000001",
		RelativePath: "library/book.m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	c, err := st.CreateDuplicateConflict(ctx, store.DuplicateConflict{
		ForgeID: book.ForgeID,
		PathA:   "library/book.m4b",
		PathB:   "incoming/book-copy.m4b",
	})
	if err != nil {
		t.Fatalf("CreateDuplicateConflict: %v", err)
	}

	open, err := st.ListDuplicateConflicts(ctx, true)
	if err != nil {
		t.Fatalf("ListDuplicateConflicts open: %v", err)
	}
	if len(open) != 1 || open[0].ID != c.ID {
		t.Fatalf("open conflicts = %+v, want [c]", open)
	}

	if err := st.ResolveDuplicateConflict(ctx, c.ID, time.Now().UTC()); err != nil {
		t.Fatalf("ResolveDuplicateConflict: %v", err)
	}

	openAfter, err := st.ListDuplicateConflicts(ctx, true)
	if err != nil {
		t.Fatalf("ListDuplicateConflicts open after resolve: %v", err)
	}
	if len(openAfter) != 0 {
		t.Fatalf("expected 0 open conflicts, got %d", len(openAfter))
	}

	allAfter, err := st.ListDuplicateConflicts(ctx, false)
	if err != nil {
		t.Fatalf("ListDuplicateConflicts all: %v", err)
	}
	if len(allAfter) != 1 || allAfter[0].ResolvedAt == nil {
		t.Fatalf("all conflicts = %+v, want 1 resolved", allAfter)
	}

	if err := st.ResolveDuplicateConflict(ctx, 999999, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ResolveDuplicateConflict missing err = %v, want ErrNotFound", err)
	}
}
