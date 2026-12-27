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
	created.PreserveBitrate = true
	created.ShelfSuffix = "(Cameron Beierle)"
	created.DuplicateIgnoredOf = "01920000-0000-7000-8000-000000000099"
	updated, err := st.UpdateBook(ctx, created)
	if err != nil {
		t.Fatalf("UpdateBook: %v", err)
	}
	if updated.Disposition != store.DispositionShelved {
		t.Errorf("updated Disposition = %q, want shelved", updated.Disposition)
	}
	if !updated.PreserveBitrate || updated.ShelfSuffix != "(Cameron Beierle)" || updated.DuplicateIgnoredOf != "01920000-0000-7000-8000-000000000099" {
		t.Errorf("updated v8 fields = (%v, %q, %q), want (true, '(Cameron Beierle)', '01920000-0000-7000-8000-000000000099')",
			updated.PreserveBitrate, updated.ShelfSuffix, updated.DuplicateIgnoredOf)
	}
	if err := st.ClearDuplicateLinks(ctx, "01920000-0000-7000-8000-000000000099"); err != nil {
		t.Fatalf("ClearDuplicateLinks: %v", err)
	}
	afterClear, err := st.GetBook(ctx, created.ForgeID)
	if err != nil {
		t.Fatalf("GetBook after ClearDuplicateLinks: %v", err)
	}
	if afterClear.DuplicateIgnoredOf != "" {
		t.Errorf("DuplicateIgnoredOf after ClearDuplicateLinks = %q, want empty", afterClear.DuplicateIgnoredOf)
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

func TestStore_ListBooksSorting(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	seed := []store.Book{
		{ForgeID: "01920000-0000-7000-8000-00000000000a", RelativePath: "z.m4b", Disposition: store.DispositionShelved, Author: "Zoe", Title: "Beta", BitrateKbps: 128, Channels: 2, DurationSec: 3600},
		{ForgeID: "01920000-0000-7000-8000-00000000000b", RelativePath: "a.m4b", Disposition: store.DispositionShelved, Author: "Alice", Title: "Alpha", BitrateKbps: 64, Channels: 1, DurationSec: 7200},
		{ForgeID: "01920000-0000-7000-8000-00000000000c", RelativePath: "m.m4b", Disposition: store.DispositionShelved, Author: "Maya", Title: "Gamma", BitrateKbps: 96, Channels: 1, DurationSec: 1800},
	}
	for _, b := range seed {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook %s: %v", b.ForgeID, err)
		}
	}

	ascAuthor, err := st.ListBooks(ctx, store.BookFilter{SortBy: "author", SortDir: "asc"})
	if err != nil {
		t.Fatalf("ListBooks author asc: %v", err)
	}
	if ascAuthor[0].Author != "Alice" || ascAuthor[1].Author != "Maya" || ascAuthor[2].Author != "Zoe" {
		t.Errorf("author asc order = %q, %q, %q", ascAuthor[0].Author, ascAuthor[1].Author, ascAuthor[2].Author)
	}

	descAuthor, err := st.ListBooks(ctx, store.BookFilter{SortBy: "author", SortDir: "desc"})
	if err != nil {
		t.Fatalf("ListBooks author desc: %v", err)
	}
	if descAuthor[0].Author != "Zoe" || descAuthor[1].Author != "Maya" || descAuthor[2].Author != "Alice" {
		t.Errorf("author desc order = %q, %q, %q", descAuthor[0].Author, descAuthor[1].Author, descAuthor[2].Author)
	}

	descAudio, err := st.ListBooks(ctx, store.BookFilter{SortBy: "audio", SortDir: "desc"})
	if err != nil {
		t.Fatalf("ListBooks audio desc: %v", err)
	}
	if descAudio[0].BitrateKbps != 128 || descAudio[1].BitrateKbps != 96 || descAudio[2].BitrateKbps != 64 {
		t.Errorf("audio desc order = %d, %d, %d", descAudio[0].BitrateKbps, descAudio[1].BitrateKbps, descAudio[2].BitrateKbps)
	}

	// Unknown sort key falls back safely without error.
	if _, err := st.ListBooks(ctx, store.BookFilter{SortBy: "DROP TABLE books;", SortDir: "asc"}); err != nil {
		t.Fatalf("unexpected error on unknown sort key: %v", err)
	}
}

func TestStore_LibraryMissingASINAndDuplicatesFilter(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	seed := []store.Book{
		// Same title "Exodus" but DIFFERENT authors -> must NOT be flagged as duplicates!
		{ForgeID: "id-exodus-1", RelativePath: "j1/exodus.m4b", Disposition: store.DispositionShelved, Author: "John Jackson", Title: "Exodus", AudibleASIN: "B00EXODUS1"},
		{ForgeID: "id-exodus-2", RelativePath: "j2/exodus.m4b", Disposition: store.DispositionShelved, Author: "Jim Johnson", Title: "Exodus", AudibleASIN: "B00EXODUS2"},
		// Same ASIN (different casing/title wording) -> MUST be flagged as duplicates!
		{ForgeID: "id-asin-1", RelativePath: "a1/dune.m4b", Disposition: store.DispositionShelved, Author: "Frank Herbert", Title: "Dune", AudibleASIN: "B00DUNEDUP"},
		{ForgeID: "id-asin-2", RelativePath: "a2/dune2.m4b", Disposition: store.DispositionShelved, Author: "Frank Herbert", Title: "Dune (Unabridged)", AudibleASIN: "b00dunedup"},
		// Same Author + Title (case-insensitive), no ASIN -> MUST be flagged as duplicates AND missing ASIN!
		{ForgeID: "id-ta-1", RelativePath: "t1/hobbit.m4b", Disposition: store.DispositionShelved, Author: "J.R.R. Tolkien", Title: "The Hobbit", AudibleASIN: ""},
		{ForgeID: "id-ta-2", RelativePath: "t2/hobbit2.m4b", Disposition: store.DispositionShelved, Author: "j.r.r. tolkien", Title: "the hobbit", AudibleASIN: ""},
	}
	for _, b := range seed {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook %s: %v", b.ForgeID, err)
		}
	}

	missingASIN, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved, MissingASIN: true})
	if err != nil {
		t.Fatalf("ListBooks MissingASIN: %v", err)
	}
	if len(missingASIN) != 2 {
		t.Fatalf("MissingASIN count = %d, want 2", len(missingASIN))
	}

	dups, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved, DuplicatesOnly: true})
	if err != nil {
		t.Fatalf("ListBooks DuplicatesOnly: %v", err)
	}
	if len(dups) != 4 {
		t.Fatalf("DuplicatesOnly count = %d, want 4 (got %+v)", len(dups), dups)
	}
	for _, b := range dups {
		if b.ForgeID == "id-exodus-1" || b.ForgeID == "id-exodus-2" {
			t.Errorf("Exodus with different authors was wrongly returned as duplicate: %s", b.ForgeID)
		}
	}
}

func TestStore_BookSearchFieldScopingAndPagination(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	seed := []store.Book{
		{ForgeID: "01920000-0000-7000-8000-00000000a001", RelativePath: "p1/book1.m4b", Disposition: store.DispositionShelved, Author: "Zircon Author", Title: "Alpha"},
		{ForgeID: "01920000-0000-7000-8000-00000000a002", RelativePath: "p2/book2.m4b", Disposition: store.DispositionShelved, Author: "Beta", Title: "Zircon Title"},
		{ForgeID: "01920000-0000-7000-8000-00000000a003", RelativePath: "p3/book3.m4b", Disposition: store.DispositionShelved, Author: "Gamma", Title: "Gamma Book", Subtitle: "Zircon Subtitle"},
		{ForgeID: "01920000-0000-7000-8000-00000000a004", RelativePath: "p4/book4.m4b", Disposition: store.DispositionShelved, Author: "Delta", Title: "Delta Book", Series: "Zircon Series"},
		{ForgeID: "01920000-0000-7000-8000-00000000a005", RelativePath: "p5/book5.m4b", Disposition: store.DispositionShelved, Author: "Epsilon", Title: "Epsilon Book", Narrator: "Zircon Narrator"},
		{ForgeID: "01920000-0000-7000-8000-00000000a006", RelativePath: "p6/book6.m4b", Disposition: store.DispositionShelved, Author: "Zeta", Title: "Zeta Book", AudibleASIN: "B00ZIRCON1"},
		{ForgeID: "01920000-0000-7000-8000-00000000a007", RelativePath: "folder/zircon_file.m4b", Disposition: store.DispositionShelved, Author: "Eta", Title: "Eta Book"},
		{ForgeID: "01920000-0000-7000-8000-00000000zirc", RelativePath: "p8/book8.m4b", Disposition: store.DispositionShelved, Author: "Theta", Title: "Theta Book"},
	}
	for _, b := range seed {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook %s: %v", b.ForgeID, err)
		}
	}

	// Default ("") and "all" match all 7 "zircon" text rows.
	allMatches, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved, Search: "zircon"})
	if err != nil {
		t.Fatalf("ListBooks all: %v", err)
	}
	if len(allMatches) != 7 {
		t.Fatalf("all search count = %d, want 7", len(allMatches))
	}

	// Each specific SearchField matches only its corresponding column.
	cases := []struct {
		field  string
		query  string
		wantID string
	}{
		{"author", "zircon", "01920000-0000-7000-8000-00000000a001"},
		{"title", "zircon", "01920000-0000-7000-8000-00000000a002"},
		{"subtitle", "zircon", "01920000-0000-7000-8000-00000000a003"},
		{"series", "zircon", "01920000-0000-7000-8000-00000000a004"},
		{"narrator", "zircon", "01920000-0000-7000-8000-00000000a005"},
		{"asin", "zircon", "01920000-0000-7000-8000-00000000a006"},
		{"path", "zircon", "01920000-0000-7000-8000-00000000a007"},
		{"id", "~0000zirc", "01920000-0000-7000-8000-00000000zirc"},
	}
	for _, tc := range cases {
		got, err := st.ListBooks(ctx, store.BookFilter{
			Disposition: store.DispositionShelved,
			Search:      tc.query,
			SearchField: tc.field,
		})
		if err != nil {
			t.Fatalf("ListBooks(field=%q): %v", tc.field, err)
		}
		if len(got) != 1 || got[0].ForgeID != tc.wantID {
			t.Errorf("ListBooks(field=%q, q=%q) = %+v, want only %s", tc.field, tc.query, got, tc.wantID)
		}
	}

	// Unknown search field must fail with ErrInvalidInput.
	if _, err := st.ListBooks(ctx, store.BookFilter{Search: "zircon", SearchField: "password"}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("unknown SearchField err = %v, want ErrInvalidInput", err)
	}

	// Limit + Offset pagination returns disjoint pages in deterministic order.
	p1, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved, SortBy: "title", SortDir: "asc", Limit: 3, Offset: 0})
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	p2, err := st.ListBooks(ctx, store.BookFilter{Disposition: store.DispositionShelved, SortBy: "title", SortDir: "asc", Limit: 3, Offset: 3})
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(p1) != 3 || len(p2) != 3 {
		t.Fatalf("page sizes = (%d, %d), want (3, 3)", len(p1), len(p2))
	}
	if p1[0].ForgeID == p2[0].ForgeID || p1[2].ForgeID == p2[0].ForgeID {
		t.Errorf("pages overlapped: p1=%+v p2=%+v", p1, p2)
	}
}
