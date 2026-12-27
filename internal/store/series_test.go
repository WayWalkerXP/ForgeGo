package store_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func seedSeriesBook(t *testing.T, st *store.Store, b store.Book) string {
	t.Helper()
	if b.ForgeID == "" {
		id, err := identity.NewForgeID()
		if err != nil {
			t.Fatalf("NewForgeID: %v", err)
		}
		b.ForgeID = id
	}
	if b.Disposition == "" {
		b.Disposition = store.DispositionShelved
	}
	if b.RelativePath == "" {
		b.RelativePath = b.Author + "/" + b.Series + "/" + b.ForgeID + ".m4b"
	}
	if _, err := st.CreateBook(context.Background(), b); err != nil {
		t.Fatalf("CreateBook(%s): %v", b.Title, err)
	}
	return b.ForgeID
}

func TestStage5_StoreSeriesAggregationGapsFilteringSortingAndDetail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "series.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// 1. Complete series with omnibus ("Books 1-3") + "4" + whitespace/case variants in series name.
	seedSeriesBook(t, st, store.Book{Author: "Will Wight", Title: "Cradle Foundation", Series: "Cradle", SeriesIndex: "Books 1-3"})
	seedSeriesBook(t, st, store.Book{Author: "Will Wight", Title: "Skysworn", Series: "  cradle  ", SeriesIndex: "4"})
	seedSeriesBook(t, st, store.Book{Author: "Will Wight", Title: "Ghostwater", Series: "Cradle", SeriesIndex: "5"})

	// 2. Gapped series: prequel 0, novella 1.5, duplicate Book 2 (standard + dramatized), missing Book 1 & Book 3, owned Book 4, plus unnumbered companion.
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Prequel Zero", Series: "Stormlight  Archive", SeriesIndex: "0"})
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Edgedancer", Series: "Stormlight Archive", SeriesIndex: "1.5"})
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Words of Radiance", Series: "Stormlight Archive", SeriesIndex: "2"})
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Words of Radiance (Dramatized)", Series: "Stormlight Archive", SeriesIndex: "Book 2"})
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Rhythm of War", Series: "Stormlight Archive", SeriesIndex: "4"})
	seedSeriesBook(t, st, store.Book{Author: "Brandon Sanderson", Title: "Companion Sketchbook", Series: "Stormlight Archive", SeriesIndex: ""})

	// 3. Unnumbered-only series (and incoming book that MUST be excluded from shelved aggregation).
	seedSeriesBook(t, st, store.Book{Author: "Author A", Title: "Alpha Short", Series: "Fate/Zero", SeriesIndex: "Anthology"})
	seedSeriesBook(t, st, store.Book{Author: "Author B", Title: "Beta Short", Series: "Fate/Zero", SeriesIndex: ""})
	seedSeriesBook(t, st, store.Book{Author: "Author C", Title: "Gamma Short", Series: "Fate/Zero", SeriesIndex: ""})
	seedSeriesBook(t, st, store.Book{Author: "Will Wight", Title: "Incoming Ignored", Series: "Cradle", SeriesIndex: "9", Disposition: store.DispositionIncoming})
	// Standalone book without series MUST be ignored.
	seedSeriesBook(t, st, store.Book{Author: "Andy Weir", Title: "Project Hail Mary", Series: ""})

	// Test ListSeries default (all, name A-Z).
	list, counts, matched, err := st.ListSeries(ctx, store.SeriesFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if counts.AllSeries != 3 || counts.Complete != 1 || counts.HasGaps != 1 || counts.UnnumberedOnly != 1 {
		t.Fatalf("unexpected SeriesCounts: %+v", counts)
	}
	if matched != 3 || len(list) != 3 {
		t.Fatalf("matched=%d len=%d, want 3", matched, len(list))
	}

	// Verify alphabetical order: Cradle -> Fate/Zero -> Stormlight Archive.
	if list[0].DisplayName != "Cradle" || list[1].DisplayName != "Fate/Zero" || list[2].DisplayName != "Stormlight Archive" {
		t.Fatalf("unexpected A-Z order: [%s, %s, %s]", list[0].DisplayName, list[1].DisplayName, list[2].DisplayName)
	}

	// Verify Cradle summary (omnibus 1-3 + 4 + 5 => complete 1..5, 3 owned books, 5 covered ints, 0 gaps).
	cradle := list[0]
	if cradle.Status != store.SeriesStatusComplete || cradle.OwnedCount != 3 || cradle.CoveredIntCount != 5 || cradle.MinInt != 1 || cradle.MaxInt != 5 || cradle.GapCount != 0 {
		t.Errorf("unexpected Cradle summary: %+v", cradle)
	}

	// Verify Fate/Zero multi-author summary & URL key encoding (contains '/').
	fate := list[1]
	if fate.Status != store.SeriesStatusUnnumberedOnly || len(fate.Authors) != 3 || fate.PrimaryAuthor != "Author A +2 more" {
		t.Errorf("unexpected Fate/Zero summary: %+v", fate)
	}
	if gotKey := store.DecodeSeriesURLKey(fate.SeriesURLKey); gotKey != fate.SeriesKey {
		t.Errorf("URL key round-trip mismatch: encoded=%q decoded=%q want=%q", fate.SeriesURLKey, gotKey, fate.SeriesKey)
	}

	// Verify Stormlight summary (leading gap 1 + middle gap 3, 2 novellas/prequels, 1 unnumbered, duplicate Book 2).
	storm := list[2]
	if storm.Status != store.SeriesStatusHasGaps || storm.OwnedCount != 6 || storm.IntegerOwnedCount != 3 ||
		storm.NovellaCount != 2 || storm.UnnumberedCount != 1 || storm.MinInt != 2 || storm.MaxInt != 4 ||
		!reflect.DeepEqual(storm.MissingSlots, []int{1, 3}) || storm.GapCount != 2 {
		t.Errorf("unexpected Stormlight summary: %+v", storm)
	}

	// Filter: Has Gaps only.
	gapList, _, gapMatched, err := st.ListSeries(ctx, store.SeriesFilter{Status: "has_gaps"})
	if err != nil || gapMatched != 1 || len(gapList) != 1 || gapList[0].SeriesKey != "stormlight archive" {
		t.Fatalf("status=has_gaps mismatch: matched=%d list=%+v err=%v", gapMatched, gapList, err)
	}

	// Filter: Complete only.
	compList, _, compMatched, err := st.ListSeries(ctx, store.SeriesFilter{Status: "complete"})
	if err != nil || compMatched != 1 || len(compList) != 1 || compList[0].SeriesKey != "cradle" {
		t.Fatalf("status=complete mismatch: matched=%d list=%+v err=%v", compMatched, compList, err)
	}

	// Search by secondary contributing author ("Author C" in Fate/Zero).
	searchList, _, searchMatched, err := st.ListSeries(ctx, store.SeriesFilter{Search: "author c"})
	if err != nil || searchMatched != 1 || searchList[0].SeriesKey != "fate/zero" {
		t.Fatalf("search by author mismatch: matched=%d list=%+v err=%v", searchMatched, searchList, err)
	}

	// Sort: Most Gaps puts Stormlight Archive first.
	byGaps, _, _, err := st.ListSeries(ctx, store.SeriesFilter{SortBy: "gaps"})
	if err != nil || byGaps[0].SeriesKey != "stormlight archive" {
		t.Fatalf("sort=gaps mismatch: first=%+v err=%v", byGaps, err)
	}

	// Sort: Most Owned puts Stormlight Archive (6) first.
	byOwned, _, _, err := st.ListSeries(ctx, store.SeriesFilter{SortBy: "owned"})
	if err != nil || byOwned[0].SeriesKey != "stormlight archive" {
		t.Fatalf("sort=owned mismatch: first=%+v err=%v", byOwned, err)
	}

	// GetSeriesDetail with includeNovellas=false hides 0 & 1.5 and interleaves Missing: Book 1 and Missing: Book 3 cleanly!
	detNoNov, err := st.GetSeriesDetail(ctx, storm.SeriesURLKey, false)
	if err != nil {
		t.Fatalf("GetSeriesDetail(novellas=false): %v", err)
	}
	if detNoNov.HiddenNovellaCount != 2 {
		t.Errorf("HiddenNovellaCount = %d, want 2", detNoNov.HiddenNovellaCount)
	}
	// Expected order (6 items): Missing #1, Book 2, Book 2 (Dramatized), Missing #3, Book 4, Unnumbered Companion.
	if len(detNoNov.Items) != 6 {
		t.Fatalf("len(Items) without novellas = %d, want 6 (%+v)", len(detNoNov.Items), detNoNov.Items)
	}
	if detNoNov.Items[0].Kind != store.SeriesItemMissing || detNoNov.Items[0].MissingNumber != 1 || detNoNov.Items[0].MissingLabel != "Missing: Book 1" {
		t.Errorf("item[0] = %+v, want Missing: Book 1", detNoNov.Items[0])
	}
	if detNoNov.Items[1].Kind != store.SeriesItemOwned || detNoNov.Items[2].Kind != store.SeriesItemOwned {
		t.Errorf("items[1..2] should be both duplicate Book 2 editions")
	}
	if detNoNov.Items[3].Kind != store.SeriesItemMissing || detNoNov.Items[3].MissingNumber != 3 {
		t.Errorf("item[3] = %+v, want Missing: Book 3", detNoNov.Items[3])
	}
	if detNoNov.Items[4].Kind != store.SeriesItemOwned || detNoNov.Items[4].Book.Title != "Rhythm of War" {
		t.Errorf("item[4] = %+v, want Rhythm of War", detNoNov.Items[4])
	}
	if detNoNov.Items[5].Kind != store.SeriesItemOwned || !detNoNov.Items[5].Sequence.IsUnnumbered {
		t.Errorf("item[5] = %+v, want unnumbered companion at end", detNoNov.Items[5])
	}

	// GetSeriesDetail with includeNovellas=true includes #0 before Missing #1 and #1.5 between Missing #1 and #2.
	detWithNov, err := st.GetSeriesDetail(ctx, "stormlight archive", true)
	if err != nil {
		t.Fatalf("GetSeriesDetail(novellas=true): %v", err)
	}
	if detWithNov.HiddenNovellaCount != 0 || len(detWithNov.Items) != 8 {
		t.Fatalf("with novellas: hidden=%d len=%d, want hidden=0 len=8", detWithNov.HiddenNovellaCount, len(detWithNov.Items))
	}
	if detWithNov.Items[0].Book == nil || detWithNov.Items[0].Book.Title != "Prequel Zero" {
		t.Errorf("item[0] = %+v, want Prequel Zero (#0)", detWithNov.Items[0])
	}
	if detWithNov.Items[1].Kind != store.SeriesItemMissing || detWithNov.Items[1].MissingNumber != 1 {
		t.Errorf("item[1] = %+v, want Missing: Book 1", detWithNov.Items[1])
	}
	if detWithNov.Items[2].Book == nil || detWithNov.Items[2].Book.Title != "Edgedancer" {
		t.Errorf("item[2] = %+v, want Edgedancer (#1.5)", detWithNov.Items[2])
	}
}

func TestStore_ListSeriesArticleIgnoringSortAscDescAndPagination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "series_article_sort.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	for _, name := range []string{
		"The Expanse",
		"A Pattern of Shadow and Light",
		"An Echo of Fate",
		"A-Team Chronicles",
		"Anubis Rising",
		"Stand",
		"The Stand",
		"Cradle",
	} {
		seedSeriesBook(t, st, store.Book{Author: "Author", Title: name + " 1", Series: name, SeriesIndex: "1"})
	}

	wantAsc := []string{
		"A-Team Chronicles",
		"Anubis Rising",
		"Cradle",
		"An Echo of Fate",
		"The Expanse",
		"A Pattern of Shadow and Light",
		"Stand",
		"The Stand",
	}
	wantDesc := []string{
		"The Stand",
		"Stand",
		"A Pattern of Shadow and Light",
		"The Expanse",
		"An Echo of Fate",
		"Cradle",
		"Anubis Rising",
		"A-Team Chronicles",
	}

	ascList, _, _, err := st.ListSeries(ctx, store.SeriesFilter{SortBy: "name"})
	if err != nil {
		t.Fatalf("ListSeries asc: %v", err)
	}
	gotAsc := make([]string, len(ascList))
	for i, s := range ascList {
		gotAsc[i] = s.DisplayName
		// Verify SeriesKey is NEVER mutated by article-stripping sort.
		if s.DisplayName == "The Expanse" && s.SeriesKey != "the expanse" {
			t.Errorf("The Expanse SeriesKey = %q, want %q", s.SeriesKey, "the expanse")
		}
	}
	if !reflect.DeepEqual(gotAsc, wantAsc) {
		t.Fatalf("ListSeries asc = %v, want %v", gotAsc, wantAsc)
	}

	for _, flt := range []store.SeriesFilter{
		{SortBy: "name", SortDir: "desc"},
		{SortBy: "name_desc"},
	} {
		descList, _, _, err := st.ListSeries(ctx, flt)
		if err != nil {
			t.Fatalf("ListSeries desc (%+v): %v", flt, err)
		}
		gotDesc := make([]string, len(descList))
		for i, s := range descList {
			gotDesc[i] = s.DisplayName
		}
		if !reflect.DeepEqual(gotDesc, wantDesc) {
			t.Fatalf("ListSeries desc (%+v) = %v, want %v", flt, gotDesc, wantDesc)
		}
	}

	// Verify pagination slices stay consistent with article-ignoring order.
	p1, _, _, err := st.ListSeries(ctx, store.SeriesFilter{SortBy: "name", Limit: 3, Offset: 0})
	if err != nil {
		t.Fatalf("ListSeries p1: %v", err)
	}
	p2, _, _, err := st.ListSeries(ctx, store.SeriesFilter{SortBy: "name", Limit: 3, Offset: 3})
	if err != nil {
		t.Fatalf("ListSeries p2: %v", err)
	}
	if len(p1) != 3 || len(p2) != 3 || p1[2].DisplayName != "Cradle" || p2[0].DisplayName != "An Echo of Fate" || p2[1].DisplayName != "The Expanse" {
		t.Errorf("unexpected paginated series order: p1=%v p2=%v", p1, p2)
	}
}
