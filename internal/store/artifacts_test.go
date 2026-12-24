package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_ArtifactsCRUDAndCascade(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	book, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01960000-0000-7000-8000-000000000001",
		RelativePath: "incoming/book.m4b",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	a1, err := st.CreateArtifact(ctx, store.BookArtifact{
		ForgeID:       book.ForgeID,
		ArtifactType:  store.ArtifactSourceFile,
		Path:          "/data/incoming/book.mp3",
		SizeBytes:     123456,
		SHA256Partial: "deadbeef",
	})
	if err != nil {
		t.Fatalf("CreateArtifact 1: %v", err)
	}
	a2, err := st.CreateArtifact(ctx, store.BookArtifact{
		ForgeID:      book.ForgeID,
		ArtifactType: store.ArtifactConvertedM4B,
		Path:         "/data/output/book.m4b",
		SizeBytes:    98765,
	})
	if err != nil {
		t.Fatalf("CreateArtifact 2: %v", err)
	}

	list, err := st.ListArtifactsByBook(ctx, book.ForgeID)
	if err != nil {
		t.Fatalf("ListArtifactsByBook: %v", err)
	}
	if len(list) != 2 || list[0].ID != a1.ID || list[1].ID != a2.ID {
		t.Fatalf("artifacts = %+v, want [a1, a2]", list)
	}

	if err := st.DeleteArtifact(ctx, a1.ID); err != nil {
		t.Fatalf("DeleteArtifact: %v", err)
	}
	if err := st.DeleteArtifact(ctx, a1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second DeleteArtifact err = %v, want ErrNotFound", err)
	}

	// Deleting the book cascades to remaining artifacts.
	if err := st.DeleteBook(ctx, book.ForgeID); err != nil {
		t.Fatalf("DeleteBook: %v", err)
	}
	after, err := st.ListArtifactsByBook(ctx, book.ForgeID)
	if err != nil {
		t.Fatalf("ListArtifactsByBook after delete: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("expected 0 artifacts after cascade, got %d", len(after))
	}
}
