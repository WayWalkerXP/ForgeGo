package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestStore_BooksCRUDAndFilters(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	year := 1982
	created, err := st.CreateBook(ctx, store.Book{
		ForgeID:      "01920000-0000-7000-8000-000000000001",
		Fingerprint:  "sha256:abc123",
		RelativePath: "incoming/pawn.m4b",
		Author:       "David Eddings",
		Title:        "Pawn of Prophecy",
		Series:       "The Belgariad",
		SeriesIndex:  "01",
		Narrator:     "Cameron Beierle",
		Year:         &year,
		DurationSec:  32400.5,
		Format:       "m4b",
		AudibleASIN:  "B002V0QUOA",
	})
	if err != nil {
		t.Fatalf("CreateBook: %v", err)
	}
	if created.Disposition != store.DispositionIncoming {
		t.Errorf("default Disposition = %q, want incoming", created.Disposition)
	}
	if created.Year == nil || *created.Year != 1982 {
		t.Errorf("Year = %v, want 1982", created.Year)
	}

	// Duplicate FORGE_ID must return ErrConflict.
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      created.ForgeID,
		RelativePath: "incoming/dup.m4b",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate CreateBook err = %v, want ErrConflict", err)
	}

	// Lookup by fingerprint.
	byFP, err := st.FindBooksByFingerprint(ctx, "sha256:abc123")
	if err != nil {
		t.Fatalf("FindBooksByFingerprint: %v", err)
	}
	if len(byFP) != 1 || byFP[0].ForgeID != created.ForgeID {
		t.Fatalf("FindBooksByFingerprint = %+v, want 1 match", byFP)
	}

	// Update metadata and disposition.
	created.Disposition = store.DispositionShelved
	created.RelativePath = "David Eddings/The Belgariad/01 - Pawn of Prophecy.m4b"
	updated, err := st.UpdateBook(ctx, created)
	if err != nil {
		t.Fatalf("UpdateBook: %v", err)
	}
	if updated.Disposition != store.DispositionShelved {
		t.Errorf("updated Disposition = %q, want shelved", updated.Disposition)
	}

	// Create second book to test search & disposition filtering.
	_, err = st.CreateBook(ctx, store.Book{
		ForgeID:      "01920000-0000-7000-8000-000000000002",
		RelativePath: "incoming/dune.mp3",
		Disposition:  store.DispositionPendingReview,
		Author:       "Frank Herbert",
		Title:        "Dune",
		Format:       "mp3",
	})
	if err != nil {
		t.Fatalf("CreateBook 2: %v", err)
	}

	shelved, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved})
	if err != nil {
		t.Fatalf("ListBooks shelved: %v", err)
	}
	if len(shelved) != 1 || shelved[0].Title != "Pawn of Prophecy" {
		t.Fatalf("shelved list = %+v, want Pawn of Prophecy", shelved)
	}

	searched, err := st.ListBooks(ctx, store.BookFilter{Search: "Herbert"})
	if err != nil {
		t.Fatalf("ListBooks search: %v", err)
	}
	if len(searched) != 1 || searched[0].Title != "Dune" {
		t.Fatalf("search list = %+v, want Dune", searched)
	}

	// UpdateBookDisposition.
	if err := st.UpdateBookDisposition(ctx, "01920000-0000-7000-8000-000000000002", store.DispositionQuarantined); err != nil {
		t.Fatalf("UpdateBookDisposition: %v", err)
	}
	got, err := st.GetBook(ctx, "01920000-0000-7000-8000-000000000002")
	if err != nil {
		t.Fatalf("GetBook: %v", err)
	}
	if got.Disposition != store.DispositionQuarantined {
		t.Errorf("Disposition = %q, want quarantined", got.Disposition)
	}

	// DeleteBook and verify ErrNotFound afterward.
	if err := st.DeleteBook(ctx, created.ForgeID); err != nil {
		t.Fatalf("DeleteBook: %v", err)
	}
	if _, err := st.GetBook(ctx, created.ForgeID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetBook after delete err = %v, want ErrNotFound", err)
	}
	if err := st.DeleteBook(ctx, created.ForgeID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second DeleteBook err = %v, want ErrNotFound", err)
	}
}

func TestStore_BookValidationErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	tests := []struct {
		name string
		book store.Book
	}{
		{
			name: "missing forge_id",
			book: store.Book{RelativePath: "a.m4b"},
		},
		{
			name: "missing relative_path",
			book: store.Book{ForgeID: "id-1"},
		},
		{
			name: "invalid disposition",
			book: store.Book{ForgeID: "id-1", RelativePath: "a.m4b", Disposition: "bogus"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := st.CreateBook(ctx, tt.book); !errors.Is(err, store.ErrInvalidInput) {
				t.Fatalf("CreateBook err = %v, want ErrInvalidInput", err)
			}
		})
	}
}
