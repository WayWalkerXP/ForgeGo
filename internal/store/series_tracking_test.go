package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestSeriesTracking_WatchOverrideAndCatalogDiffMatching(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "series_tracking.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Series 1: "The Expanse"
	// Owned:
	//  - Book 1 (ASIN B073H9PF2D -> exact ASIN match)
	//  - Book 2 (no ASIN -> sequence slot match)
	//  - Book 4 (no ASIN, no sequence_index -> normalized title match for "Cibola Burn")
	// Missing locally: Book 3 (local Missing: Book 3 should be replaced by Audible's "Abaddon's Gate")
	idExp1, _ := identity.NewForgeID()
	idExp2, _ := identity.NewForgeID()
	idExp4, _ := identity.NewForgeID()

	// Series 2: "Cradle"
	// Owned: Books 1-3 omnibus (should suppress individual Audible books 1, 2, 3!)
	idCradleOmn, _ := identity.NewForgeID()

	// Series 3: "Red Rising"
	// Owned: Books 1, 2, 3 individually (should suppress Audible's Books 1-3 Box Set!)
	idRR1, _ := identity.NewForgeID()
	idRR2, _ := identity.NewForgeID()
	idRR3, _ := identity.NewForgeID()

	for _, b := range []store.Book{
		{ForgeID: idExp1, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Leviathan Wakes", Series: "The Expanse", SeriesIndex: "1", AudibleASIN: "B073H9PF2D", Format: "m4b", RelativePath: "Corey/Expanse/01.m4b"},
		{ForgeID: idExp2, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Caliban's War", Series: "The Expanse", SeriesIndex: "2", Format: "m4b", RelativePath: "Corey/Expanse/02.m4b"},
		{ForgeID: idExp4, Disposition: store.DispositionShelved, Author: "James S. A. Corey", Title: "Cibola Burn (Unabridged)", Series: "The Expanse", SeriesIndex: "", Format: "m4b", RelativePath: "Corey/Expanse/04.m4b"},

		{ForgeID: idCradleOmn, Disposition: store.DispositionShelved, Author: "Will Wight", Title: "Cradle: Foundation", Series: "Cradle", SeriesIndex: "1-3", Format: "m4b", RelativePath: "Wight/Cradle/1-3.m4b"},

		{ForgeID: idRR1, Disposition: store.DispositionShelved, Author: "Pierce Brown", Title: "Red Rising", Series: "Red Rising", SeriesIndex: "1", Format: "m4b", RelativePath: "Brown/RR/01.m4b"},
		{ForgeID: idRR2, Disposition: store.DispositionShelved, Author: "Pierce Brown", Title: "Golden Son", Series: "Red Rising", SeriesIndex: "2", Format: "m4b", RelativePath: "Brown/RR/02.m4b"},
		{ForgeID: idRR3, Disposition: store.DispositionShelved, Author: "Pierce Brown", Title: "Morning Star", Series: "Red Rising", SeriesIndex: "3", Format: "m4b", RelativePath: "Brown/RR/03.m4b"},
	} {
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	refNow := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

	// Watch "The Expanse" and record Audible catalog entries including:
	//  - Book 1 (owned by ASIN)
	//  - Book 2 (owned by sequence slot)
	//  - Book 2.5 (unowned novella)
	//  - Book 3 "Abaddon's Gate" (unowned released — should merge/replace local Missing: Book 3!)
	//  - Book 4 "Cibola Burn" (owned by normalized title)
	//  - Book 5 "Nemesis Games" (unowned released)
	//  - Book 6 "Babylon's Ashes" (future release -> UPCOMING)
	//  - Books 4-6 Box Set (unowned omnibus)
	if _, err := st.SetSeriesWatched(ctx, "the expanse", "The Expanse", "James S. A. Corey", true); err != nil {
		t.Fatalf("SetSeriesWatched: %v", err)
	}
	f := func(v float64) *float64 { return &v }
	if err := st.RecordSeriesSyncSuccess(ctx, "the expanse", "The Expanse", "James S. A. Corey", "B008Y45GCQ", "us", refNow, []store.SeriesCatalogEntry{
		{ASIN: "B073H9PF2D", Title: "Leviathan Wakes", SequenceRaw: "1", SequenceNum: f(1), ReleaseDate: "2011-06-02"},
		{ASIN: "B0085SE64S", Title: "Caliban's War", SequenceRaw: "2", SequenceNum: f(2), ReleaseDate: "2012-06-25"},
		{ASIN: "B009123NOV", Title: "Gods of Risk", SequenceRaw: "2.5", SequenceNum: f(2.5), IsNovella: true, ReleaseDate: "2012-09-15"},
		{ASIN: "B00C47N42G", Title: "Abaddon's Gate", SequenceRaw: "3", SequenceNum: f(3), ReleaseDate: "2013-06-04", Narrator: "Jefferson Mays", RuntimeMinutes: 1180},
		{ASIN: "B00KU40R5W", Title: "Cibola Burn", SequenceRaw: "4", SequenceNum: f(4), ReleaseDate: "2014-06-17"},
		{ASIN: "B00TY3Z32S", Title: "Nemesis Games", SequenceRaw: "5", SequenceNum: f(5), ReleaseDate: "2015-06-02"},
		{ASIN: "B09FUTURE1", Title: "Babylon's Ashes", SequenceRaw: "6", SequenceNum: f(6), ReleaseDate: "2027-01-10"},
		{ASIN: "B09OMNI456", Title: "The Expanse Box Set", SequenceRaw: "4-6", SequenceNum: f(4), IsOmnibus: true, ReleaseDate: "2024-01-01"},
	}); err != nil {
		t.Fatalf("RecordSeriesSyncSuccess(the expanse): %v", err)
	}

	// Record Cradle catalog (Books 1, 2, 3, 4): owned omnibus 1-3 must suppress 1, 2, 3 -> only Book 4 missing!
	if err := st.RecordSeriesSyncSuccess(ctx, "cradle", "Cradle", "Will Wight", "B07GVRN95T", "us", refNow, []store.SeriesCatalogEntry{
		{ASIN: "B07CRADLE1", Title: "Unsouled", SequenceRaw: "1", SequenceNum: f(1), ReleaseDate: "2016-06-14"},
		{ASIN: "B07CRADLE2", Title: "Soulsmith", SequenceRaw: "2", SequenceNum: f(2), ReleaseDate: "2016-09-29"},
		{ASIN: "B07CRADLE3", Title: "Blackflame", SequenceRaw: "3", SequenceNum: f(3), ReleaseDate: "2017-04-06"},
		{ASIN: "B07CRADLE4", Title: "Skysworn", SequenceRaw: "4", SequenceNum: f(4), ReleaseDate: "2017-09-29"},
	}); err != nil {
		t.Fatalf("RecordSeriesSyncSuccess(cradle): %v", err)
	}

	// Record Red Rising catalog (Books 1, 2, 3 + Books 1-3 Box Set): owning 1, 2, 3 suppresses the Box Set even when IncludeOmnibuses=true!
	if err := st.RecordSeriesSyncSuccess(ctx, "red rising", "Red Rising", "Pierce Brown", "B00RR00001", "us", refNow, []store.SeriesCatalogEntry{
		{ASIN: "B00RRBOOK1", Title: "Red Rising", SequenceRaw: "1", SequenceNum: f(1), ReleaseDate: "2014-01-28"},
		{ASIN: "B00RRBOOK2", Title: "Golden Son", SequenceRaw: "2", SequenceNum: f(2), ReleaseDate: "2015-01-06"},
		{ASIN: "B00RRBOOK3", Title: "Morning Star", SequenceRaw: "3", SequenceNum: f(3), ReleaseDate: "2016-02-09"},
		{ASIN: "B00RRBOX13", Title: "Red Rising Trilogy Box Set", SequenceRaw: "1-3", SequenceNum: f(1), IsOmnibus: true, ReleaseDate: "2018-01-01"},
	}); err != nil {
		t.Fatalf("RecordSeriesSyncSuccess(red rising): %v", err)
	}

	// Verify Expanse detail with defaults (novellas=false, omnibuses=false, ignored=false).
	detExp, err := st.GetSeriesDetailWithOptions(ctx, "the expanse", store.SeriesDetailOptions{ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("GetSeriesDetailWithOptions(the expanse): %v", err)
	}
	if !detExp.Summary.Watched || detExp.Summary.AudibleSeriesID != "B008Y45GCQ" {
		t.Fatalf("unexpected Expanse watch summary: %+v", detExp.Summary)
	}
	if detExp.Summary.AudibleMissingCount != 2 || detExp.Summary.AudibleUpcomingCount != 1 {
		t.Fatalf("Expanse counts = missing:%d upcoming:%d, want missing:2 (Book 3 & 5) upcoming:1 (Book 6)",
			detExp.Summary.AudibleMissingCount, detExp.Summary.AudibleUpcomingCount)
	}
	if detExp.HiddenNovellaCount != 1 || detExp.HiddenOmnibusCount != 1 {
		t.Errorf("Expanse hidden counts = novella:%d omnibus:%d, want 1 and 1", detExp.HiddenNovellaCount, detExp.HiddenOmnibusCount)
	}

	// Ensure generic "Missing: Book 3" is suppressed because Audible "Abaddon's Gate" occupies slot 3.
	var foundAbaddon, foundUpcoming, foundGenericMissing, foundCibolaAudible bool
	for _, it := range detExp.Items {
		if it.Kind == store.SeriesItemMissing {
			foundGenericMissing = true
		}
		if it.Kind == store.SeriesItemAudible && it.CatalogEntry != nil {
			switch it.CatalogEntry.ASIN {
			case "B00C47N42G":
				foundAbaddon = true
			case "B09FUTURE1":
				foundUpcoming = it.IsUpcoming
			case "B00KU40R5W":
				foundCibolaAudible = true
			}
		}
	}
	if foundGenericMissing {
		t.Error("expected generic local Missing: Book 3 to be replaced by Audible Abaddon's Gate")
	}
	if !foundAbaddon {
		t.Error("expected Audible Abaddon's Gate in Expanse diff")
	}
	if !foundUpcoming {
		t.Error("expected Babylon's Ashes flagged as upcoming")
	}
	if foundCibolaAudible {
		t.Error("expected Cibola Burn matched by normalized title and NOT shown as missing")
	}

	// Verify Cradle: owned omnibus 1-3 suppresses individual Audible Books 1, 2, 3 -> only Skysworn (#4) missing.
	detCradle, err := st.GetSeriesDetailWithOptions(ctx, "cradle", store.SeriesDetailOptions{ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("GetSeriesDetailWithOptions(cradle): %v", err)
	}
	if detCradle.Summary.AudibleMissingCount != 1 {
		t.Fatalf("Cradle AudibleMissingCount = %d, want 1 (only Skysworn)", detCradle.Summary.AudibleMissingCount)
	}

	// Verify Red Rising: owning 1, 2, 3 suppresses the Books 1-3 Box Set even with IncludeOmnibuses=true.
	detRR, err := st.GetSeriesDetailWithOptions(ctx, "red rising", store.SeriesDetailOptions{IncludeOmnibuses: true, ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("GetSeriesDetailWithOptions(red rising): %v", err)
	}
	if detRR.Summary.AudibleMissingCount != 0 || detRR.HiddenOmnibusCount != 0 {
		t.Fatalf("Red Rising should have 0 missing and 0 hidden box sets when all constituent books are owned, got missing=%d hiddenOmn=%d",
			detRR.Summary.AudibleMissingCount, detRR.HiddenOmnibusCount)
	}

	// Verify Ignore & Un-ignore on Nemesis Games (B00TY3Z32S).
	if err := st.AddSeriesIgnoredEntry(ctx, "the expanse", "B00TY3Z32S", "Nemesis Games", "skip"); err != nil {
		t.Fatalf("AddSeriesIgnoredEntry: %v", err)
	}
	detAfterIgn, err := st.GetSeriesDetailWithOptions(ctx, "the expanse", store.SeriesDetailOptions{ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("GetSeriesDetailWithOptions after ignore: %v", err)
	}
	if detAfterIgn.Summary.AudibleMissingCount != 1 || detAfterIgn.HiddenIgnoredCount != 1 {
		t.Fatalf("after ignore: missing=%d hiddenIgnored=%d, want 1 and 1", detAfterIgn.Summary.AudibleMissingCount, detAfterIgn.HiddenIgnoredCount)
	}

	// With IncludeIgnored=true, Nemesis Games appears flagged as IsIgnored.
	detShowIgn, err := st.GetSeriesDetailWithOptions(ctx, "the expanse", store.SeriesDetailOptions{IncludeIgnored: true, ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("GetSeriesDetailWithOptions show ignored: %v", err)
	}
	foundIgn := false
	for _, it := range detShowIgn.Items {
		if it.Kind == store.SeriesItemAudible && it.CatalogEntry != nil && it.CatalogEntry.ASIN == "B00TY3Z32S" && it.IsIgnored {
			foundIgn = true
		}
	}
	if !foundIgn {
		t.Error("expected ignored entry B00TY3Z32S shown with IsIgnored=true when IncludeIgnored=true")
	}

	// Un-ignore restores missing count to 2.
	if err := st.RemoveSeriesIgnoredEntry(ctx, "the expanse", "B00TY3Z32S"); err != nil {
		t.Fatalf("RemoveSeriesIgnoredEntry: %v", err)
	}
	detUnign, _ := st.GetSeriesDetailWithOptions(ctx, "the expanse", store.SeriesDetailOptions{ReferenceTime: refNow})
	if detUnign.Summary.AudibleMissingCount != 2 {
		t.Fatalf("after un-ignore: missing=%d, want 2", detUnign.Summary.AudibleMissingCount)
	}

	// Verify ListSeries counts & filters ("watched", "missing").
	watchedList, counts, _, err := st.ListSeries(ctx, store.SeriesFilter{Status: "watched", ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("ListSeries(watched): %v", err)
	}
	if counts.Watched != 1 || counts.MissingOrUpcoming != 2 || len(watchedList) != 1 || watchedList[0].SeriesKey != "the expanse" {
		t.Fatalf("unexpected ListSeries(watched): counts=%+v len=%d", counts, len(watchedList))
	}
	missingList, _, _, err := st.ListSeries(ctx, store.SeriesFilter{Status: "missing", ReferenceTime: refNow})
	if err != nil {
		t.Fatalf("ListSeries(missing): %v", err)
	}
	if len(missingList) != 2 {
		t.Fatalf("ListSeries(missing) len = %d, want 2 (The Expanse & Cradle)", len(missingList))
	}

	// Verify SetSeriesAudibleIDOverride clears stale catalog entries when changed or reset.
	if _, err := st.SetSeriesAudibleIDOverride(ctx, "the expanse", "The Expanse", "James S. A. Corey", "B09NEWID01", "uk"); err != nil {
		t.Fatalf("SetSeriesAudibleIDOverride: %v", err)
	}
	staleEntries, _ := st.ListSeriesCatalogEntries(ctx, "the expanse")
	if len(staleEntries) != 0 {
		t.Errorf("expected stale catalog entries cleared on ID override, got %d", len(staleEntries))
	}
	wAfterOv, err := st.GetSeriesWatch(ctx, "the expanse")
	if err != nil || wAfterOv.AudibleSeriesID != "B09NEWID01" || wAfterOv.AudibleRegion != "uk" || !wAfterOv.Watched {
		t.Fatalf("override should preserve watched=true and set new ID/region, got %+v err=%v", wAfterOv, err)
	}

	// Verify RecordSeriesSyncError stores last_error without erasing watch state.
	if err := st.RecordSeriesSyncError(ctx, "the expanse", "The Expanse", "James S. A. Corey", refNow, "upstream 503"); err != nil {
		t.Fatalf("RecordSeriesSyncError: %v", err)
	}
	wErr, _ := st.GetSeriesWatch(ctx, "the expanse")
	if wErr.LastError != "upstream 503" || !wErr.Watched {
		t.Fatalf("unexpected watch after RecordSeriesSyncError: %+v", wErr)
	}
}
