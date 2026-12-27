package store_test

import (
	"context"
	"testing"

	"github.com/waywalkerxp/forgego/internal/store"
)

func TestIncomingTrackOverrides_CRUDAndLifecycleCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestStore(t)

	bookA := "01950000-0000-7000-8000-000000000001"
	bookB := "01950000-0000-7000-8000-000000000002"
	for _, id := range []string{bookA, bookB} {
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      id,
			RelativePath: "Folder-" + id[len(id)-4:],
			Disposition:  store.DispositionIncoming,
			Author:       "Author",
			Title:        "Title",
			Format:       "mp3",
		}); err != nil {
			t.Fatalf("CreateBook(%s): %v", id, err)
		}
	}

	// Replace overrides for bookA (inserted out of track order to verify ORDER BY track_number).
	if err := st.ReplaceIncomingTrackOverrides(ctx, bookA, []store.IncomingTrackOverride{
		{RelPath: "b.mp3", TrackNumber: 2, ChapterTitle: "Second"},
		{RelPath: "a.mp3", TrackNumber: 1, ChapterTitle: "First"},
		{RelPath: "c.mp3", TrackNumber: 3, ChapterTitle: "Third"},
	}); err != nil {
		t.Fatalf("ReplaceIncomingTrackOverrides(bookA): %v", err)
	}
	if err := st.ReplaceIncomingTrackOverrides(ctx, bookB, []store.IncomingTrackOverride{
		{RelPath: "01.mp3", TrackNumber: 1, ChapterTitle: "Opening"},
	}); err != nil {
		t.Fatalf("ReplaceIncomingTrackOverrides(bookB): %v", err)
	}

	got, err := st.ListIncomingTrackOverrides(ctx, bookA)
	if err != nil {
		t.Fatalf("ListIncomingTrackOverrides: %v", err)
	}
	if len(got) != 3 || got[0].RelPath != "a.mp3" || got[1].RelPath != "b.mp3" || got[2].RelPath != "c.mp3" {
		t.Fatalf("unexpected ordered overrides: %+v", got)
	}

	idSet, err := st.IncomingTrackOverrideBookIDs(ctx)
	if err != nil {
		t.Fatalf("IncomingTrackOverrideBookIDs: %v", err)
	}
	if !idSet[bookA] || !idSet[bookB] || len(idSet) != 2 {
		t.Fatalf("IncomingTrackOverrideBookIDs = %+v, want both books", idSet)
	}

	// Selective prune by rel_path.
	if err := st.DeleteIncomingTrackOverridesByRelPaths(ctx, bookA, []string{"c.mp3"}); err != nil {
		t.Fatalf("DeleteIncomingTrackOverridesByRelPaths: %v", err)
	}
	got, _ = st.ListIncomingTrackOverrides(ctx, bookA)
	if len(got) != 2 {
		t.Fatalf("len after prune = %d, want 2", len(got))
	}

	// Shelving bookA via UpdateBookDisposition must automatically purge its overrides via trigger.
	if err := st.UpdateBookDisposition(ctx, bookA, store.DispositionShelved); err != nil {
		t.Fatalf("UpdateBookDisposition(shelved): %v", err)
	}
	got, _ = st.ListIncomingTrackOverrides(ctx, bookA)
	if len(got) != 0 {
		t.Fatalf("expected 0 overrides after shelving bookA, got %d", len(got))
	}

	// Re-insert on bookA (move back to incoming first) and test UpdateBook -> shelved trigger too.
	if err := st.UpdateBookDisposition(ctx, bookA, store.DispositionIncoming); err != nil {
		t.Fatalf("UpdateBookDisposition(incoming): %v", err)
	}
	if err := st.ReplaceIncomingTrackOverrides(ctx, bookA, []store.IncomingTrackOverride{
		{RelPath: "a.mp3", TrackNumber: 1, ChapterTitle: "Again"},
	}); err != nil {
		t.Fatalf("re-insert override: %v", err)
	}
	bA, _ := st.GetBook(ctx, bookA)
	bA.Disposition = store.DispositionShelved
	if _, err := st.UpdateBook(ctx, bA); err != nil {
		t.Fatalf("UpdateBook(shelved): %v", err)
	}
	got, _ = st.ListIncomingTrackOverrides(ctx, bookA)
	if len(got) != 0 {
		t.Fatalf("expected 0 overrides after UpdateBook(shelved), got %d", len(got))
	}

	// Deleting bookB must cascade-delete its overrides.
	if err := st.DeleteBook(ctx, bookB); err != nil {
		t.Fatalf("DeleteBook(bookB): %v", err)
	}
	gotB, _ := st.ListIncomingTrackOverrides(ctx, bookB)
	if len(gotB) != 0 {
		t.Fatalf("expected 0 overrides after DeleteBook(bookB), got %d", len(gotB))
	}
}
