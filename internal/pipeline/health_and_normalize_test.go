package pipeline_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func setupHealthPipeline(t *testing.T) (*pipeline.Pipeline, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, libDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	st, err := store.Open(ctx, filepath.Join(stateDir, "forge.sqlite3"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		LogLevel: "error",
		Paths: config.PathsConfig{
			IncomingDir: inDir,
			OutputDir:   outDir,
			ArchiveDir:  archDir,
			LibraryDir:  libDir,
			StateDir:    stateDir,
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Safety: config.SafetyConfig{
			SafeTagWrites: true,
		},
	}
	return pipeline.New(cfg, st, nil), st, libDir
}

func createRealLibraryM4B(t *testing.T, fullPath, author, title, series, narrator, year, asin string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(fullPath), err)
	}
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "1",
		"-c:a", "aac", "-b:a", "64k",
		"-metadata", "artist=" + author,
		"-metadata", "album_artist=" + author,
		"-metadata", "album=" + title,
		"-metadata", "title=" + title,
	}
	if narrator != "" {
		args = append(args, "-metadata", "composer="+narrator)
	}
	if year != "" {
		args = append(args, "-metadata", "date="+year)
	}
	args = append(args, "-f", "ipod", fullPath)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg createRealLibraryM4B(%s): %v (%s)", fullPath, err, string(out))
	}
	if series != "" || asin != "" {
		patch := media.TagPatch{}
		if series != "" {
			s := series
			patch.Series = &s
		}
		if asin != "" {
			a := asin
			patch.AudibleASIN = &a
		}
		if _, _, err := media.WriteTags(context.Background(), fullPath, patch, true); err != nil {
			t.Fatalf("WriteTags seed(%s): %v", fullPath, err)
		}
	}
}

func TestStage3A_LibraryHealthCountsAndDBOnlyPathDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	// Intentionally DO NOT create any files on disk in library_dir to prove
	// InspectLibraryHealth and Path Drift are 100% DB-driven (zero disk I/O).
	mustCreate := func(b store.Book) string {
		t.Helper()
		id, err := identity.NewForgeID()
		if err != nil {
			t.Fatalf("NewForgeID: %v", err)
		}
		b.ForgeID = id
		b.Disposition = store.DispositionShelved
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
		return id
	}

	// 1. Healthy canonical book: zero issues.
	healthyID := mustCreate(store.Book{
		Author:       "Frank Herbert",
		Title:        "Dune",
		Series:       "Dune",
		SeriesIndex:  "1",
		Narrator:     "Scott Brick",
		Year:         intPtr(1965),
		AudibleASIN:  "B002V1OF70",
		Format:       "m4b",
		HasCover:     boolPtr(true),
		ChapterCount: intPtr(24),
		TrackCount:   intPtr(1),
		RelativePath: "Frank Herbert/Dune/01 - Dune/Dune (1965) [B002V1OF70].m4b",
	})

	// 2. Missing cover + unchaptered M4B + missing narrator + drifted path.
	driftedID := mustCreate(store.Book{
		Author:       "Andy Weir",
		Title:        "Project Hail Mary",
		Series:       "Standalone",
		SeriesIndex:  "1",
		Narrator:     "",
		Year:         intPtr(2021),
		AudibleASIN:  "B08G9PRS1K",
		Format:       "m4b",
		HasCover:     boolPtr(false),
		ChapterCount: intPtr(0),
		TrackCount:   intPtr(1),
		RelativePath: "Wrong Folder/Project Hail Mary.m4b",
	})

	// 3. Non-M4B multi-file book with sparse metadata (no series, no year, no ASIN),
	// plus unprobed cover/chapters (nil) which must NOT false-positive Missing Cover or Unchaptered M4B.
	nonM4BID := mustCreate(store.Book{
		Author:       "Martha Wells",
		Title:        "All Systems Red",
		Narrator:     "Kevin R. Free",
		Format:       "mp3",
		TrackCount:   intPtr(8),
		RelativePath: "Martha Wells/All Systems Red/All Systems Red.mp3",
	})

	// 4. Standalone book with complete core tags (ASIN + Year + Cover + Chapters + Narrator + canonical path)
	// and blank Series: must count in MissingSeries ONLY, NOT SparseMetadata.
	standaloneID := mustCreate(store.Book{
		Author:       "Blake Crouch",
		Title:        "Dark Matter",
		Narrator:     "Jon Lindstrom",
		Year:         intPtr(2016),
		AudibleASIN:  "B01CUKULGA",
		Format:       "m4b",
		HasCover:     boolPtr(true),
		ChapterCount: intPtr(18),
		TrackCount:   intPtr(1),
		RelativePath: "Blake Crouch/Dark Matter/Dark Matter (2016) [B01CUKULGA].m4b",
	})

	// 5. Incoming book should be ignored completely by shelved health inspection.
	incID, _ := identity.NewForgeID()
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      incID,
		Disposition:  store.DispositionIncoming,
		Author:       "Incoming Author",
		Title:        "Incoming Title",
		Format:       "mp3",
		HasCover:     boolPtr(false),
		ChapterCount: intPtr(0),
		RelativePath: "incoming.mp3",
	}); err != nil {
		t.Fatalf("CreateBook incoming: %v", err)
	}

	summary, err := p.InspectLibraryHealth(ctx)
	if err != nil {
		t.Fatalf("InspectLibraryHealth: %v", err)
	}

	if summary.TotalShelved != 4 {
		t.Errorf("TotalShelved = %d, want 4", summary.TotalShelved)
	}
	if summary.UnprobedHealth != 1 {
		t.Errorf("UnprobedHealth = %d, want 1", summary.UnprobedHealth)
	}
	if summary.MissingCover != 1 {
		t.Errorf("MissingCover = %d, want 1", summary.MissingCover)
	}
	if summary.NonM4B != 1 {
		t.Errorf("NonM4B = %d, want 1", summary.NonM4B)
	}
	if summary.UnchapteredM4B != 1 {
		t.Errorf("UnchapteredM4B = %d, want 1", summary.UnchapteredM4B)
	}
	if summary.MissingNarrator != 1 {
		t.Errorf("MissingNarrator = %d, want 1", summary.MissingNarrator)
	}
	if summary.MissingSeries != 2 {
		t.Errorf("MissingSeries = %d, want 2 (nonM4B + standalone)", summary.MissingSeries)
	}
	if summary.SparseMetadata != 1 {
		t.Errorf("SparseMetadata = %d, want 1 (nonM4B only; standalone has ASIN+Year)", summary.SparseMetadata)
	}
	if summary.PathDrift != 1 || len(summary.DriftedIDs) != 1 || summary.DriftedIDs[0] != driftedID {
		t.Errorf("PathDrift = %d (%v), want 1 ([%s])", summary.PathDrift, summary.DriftedIDs, driftedID)
	}
	if summary.AnyIssue != 3 {
		t.Errorf("AnyIssue = %d, want 3 (drifted + nonM4B + standalone)", summary.AnyIssue)
	}

	// Verify store filter queries return exact books for each health issue.
	checkFilter := func(issue string, wantID string) {
		t.Helper()
		got, err := st.ListBooks(ctx, store.BookFilter{
			Disposition: store.DispositionShelved,
			HealthIssue: issue,
		})
		if err != nil {
			t.Fatalf("ListBooks(%s): %v", issue, err)
		}
		if len(got) != 1 || got[0].ForgeID != wantID {
			t.Errorf("ListBooks(%s) = %d books, want [%s]", issue, len(got), wantID)
		}
	}
	checkFilter(store.HealthIssueMissingCover, driftedID)
	checkFilter(store.HealthIssueUnchapteredM4B, driftedID)
	checkFilter(store.HealthIssueMissingNarrator, driftedID)
	checkFilter(store.HealthIssueNonM4B, nonM4BID)
	checkFilter(store.HealthIssueSparseMetadata, nonM4BID)

	msBooks, err := st.ListBooks(ctx, store.BookFilter{
		Disposition: store.DispositionShelved,
		HealthIssue: store.HealthIssueMissingSeries,
	})
	if err != nil || len(msBooks) != 2 {
		t.Fatalf("ListBooks(missing_series) = (%d, %v), want 2 (%s, %s)", len(msBooks), err, nonM4BID, standaloneID)
	}

	// Healthy book must not appear in AnyIssueIDs.
	for _, id := range summary.AnyIssueIDs {
		if id == healthyID {
			t.Errorf("healthy book %s unexpectedly included in AnyIssueIDs", healthyID)
		}
	}
}

func TestStage3B_EntitySimilarityKeyAndNearDuplicateGrouping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	// Verify initial-spacing, punctuation, case, apostrophe, and ampersand normalization.
	tolkienVariants := []string{
		"J.R.R. Tolkien",
		"J. R. R. Tolkien",
		"J R R Tolkien",
		"jrr tolkien",
		"J.R.R.  Tolkien",
	}
	for _, v := range tolkienVariants {
		if got := pipeline.EntitySimilarityKey(v); got != "jrr tolkien" {
			t.Errorf("EntitySimilarityKey(%q) = %q, want %q", v, got, "jrr tolkien")
		}
	}
	if got := pipeline.EntitySimilarityKey("Patrick O'Brian"); got != pipeline.EntitySimilarityKey("Patrick OBrian") {
		t.Errorf("apostrophe normalization mismatch: %q vs %q", got, pipeline.EntitySimilarityKey("Patrick OBrian"))
	}
	if got := pipeline.EntitySimilarityKey("Strunk & White"); got != pipeline.EntitySimilarityKey("Strunk and White") {
		t.Errorf("ampersand normalization mismatch: %q vs %q", got, pipeline.EntitySimilarityKey("Strunk and White"))
	}

	seedAuthor := func(author, title string) {
		id, _ := identity.NewForgeID()
		if _, err := st.CreateBook(ctx, store.Book{
			ForgeID:      id,
			Disposition:  store.DispositionShelved,
			Author:       author,
			Title:        title,
			Format:       "m4b",
			RelativePath: author + "/" + title + "/" + title + ".m4b",
		}); err != nil {
			t.Fatalf("CreateBook: %v", err)
		}
	}
	seedAuthor("J.R.R. Tolkien", "The Fellowship of the Ring")
	seedAuthor("J.R.R. Tolkien", "The Two Towers")
	seedAuthor("J. R. R. Tolkien", "The Return of the King")
	seedAuthor("Frank Herbert", "Dune")

	res, err := p.ListLibraryEntities(ctx, store.EntityAuthor, "", false)
	if err != nil {
		t.Fatalf("ListLibraryEntities: %v", err)
	}
	if res.TotalDistinct != 3 || res.VariantGroupCount != 1 || res.VariantEntityCount != 2 {
		t.Fatalf("unexpected EntityListResult counts: %+v", res)
	}
	// Variant group must sort first, with the highest-count variant as suggested target.
	if len(res.Items) != 3 || !res.Items[0].IsVariantGroup || !res.Items[1].IsVariantGroup || res.Items[2].IsVariantGroup {
		t.Fatalf("expected 2 grouped Tolkien variants followed by 1 singleton, got %+v", res.Items)
	}
	if res.Items[0].Name != "J.R.R. Tolkien" || res.Items[0].SuggestedTarget != "J.R.R. Tolkien" {
		t.Errorf("unexpected top variant: %+v", res.Items[0])
	}

	dupOnly, err := p.ListLibraryEntities(ctx, store.EntityAuthor, "tolkien", true)
	if err != nil {
		t.Fatalf("ListLibraryEntities dupOnly: %v", err)
	}
	if len(dupOnly.Items) != 2 {
		t.Errorf("dupOnly len = %d, want 2", len(dupOnly.Items))
	}
}

func TestStage3B_BatchNormalize_TagWriteMovePruneAndRevert(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	p, st, libDir := setupHealthPipeline(t)

	// Seed two Tolkien variants: one will move + retag; one is already canonical and should be skipped by preview.
	oldRel := "J. R. R. Tolkien/Middle-earth/03 - The Return of the King/The Return of the King (1955).m4b"
	oldFull := filepath.Join(libDir, filepath.FromSlash(oldRel))
	createRealLibraryM4B(t, oldFull, "J. R. R. Tolkien", "The Return of the King", "Middle-earth", "Rob Inglis", "1955", "")
	if err := identity.WriteSidecar(filepath.Dir(oldFull), "01920000-0000-7000-8000-000000000301"); err != nil {
		t.Fatalf("WriteSidecar: %v", err)
	}

	bookID := "01920000-0000-7000-8000-000000000301"
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      bookID,
		Disposition:  store.DispositionShelved,
		RelativePath: oldRel,
		Author:       "J. R. R. Tolkien",
		Title:        "The Return of the King",
		Series:       "Middle-earth",
		SeriesIndex:  "3",
		Narrator:     "Rob Inglis",
		Year:         intPtr(1955),
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook: %v", err)
	}

	// Already canonical book under "J.R.R. Tolkien"
	canonRel := "J.R.R. Tolkien/Middle-earth/01 - The Fellowship of the Ring/The Fellowship of the Ring (1954).m4b"
	canonFull := filepath.Join(libDir, filepath.FromSlash(canonRel))
	createRealLibraryM4B(t, canonFull, "J.R.R. Tolkien", "The Fellowship of the Ring", "Middle-earth", "Rob Inglis", "1954", "")
	canonID := "01920000-0000-7000-8000-000000000302"
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      canonID,
		Disposition:  store.DispositionShelved,
		RelativePath: canonRel,
		Author:       "J.R.R. Tolkien",
		Title:        "The Fellowship of the Ring",
		Series:       "Middle-earth",
		SeriesIndex:  "1",
		Narrator:     "Rob Inglis",
		Year:         intPtr(1954),
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook canon: %v", err)
	}

	req := pipeline.BatchNormalizeRequest{
		Kind:    store.EntityAuthor,
		Sources: []string{"J. R. R. Tolkien", "J.R.R. Tolkien"},
		Target:  "J.R.R. Tolkien",
	}

	preview, err := p.PreviewBatchNormalize(ctx, req)
	if err != nil {
		t.Fatalf("PreviewBatchNormalize: %v", err)
	}
	if preview.TotalMatched != 2 || preview.AffectedCount != 1 || preview.AlreadyCanonical != 1 || preview.WillMoveCount != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	summary, err := p.BatchNormalizeEntities(ctx, req, nil)
	if err != nil {
		t.Fatalf("BatchNormalizeEntities: %v", err)
	}
	if summary.Total != 1 || summary.Updated != 1 || summary.Moved != 1 || summary.Failed != 0 {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	wantRel := "J.R.R. Tolkien/Middle-earth/03 - The Return of the King/The Return of the King (1955).m4b"
	wantFull := filepath.Join(libDir, filepath.FromSlash(wantRel))

	// File moved to canonical destination, sidecar present, old empty author tree pruned, library_dir intact.
	if _, err := os.Stat(wantFull); err != nil {
		t.Fatalf("expected moved M4B at %s: %v", wantFull, err)
	}
	if _, err := os.Stat(oldFull); !os.IsNotExist(err) {
		t.Errorf("expected old file removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(libDir, "J. R. R. Tolkien")); !os.IsNotExist(err) {
		t.Errorf("expected empty old author directory pruned, stat err = %v", err)
	}
	if _, err := os.Stat(libDir); err != nil {
		t.Fatalf("library_dir itself must never be pruned: %v", err)
	}
	if sidecarID, err := identity.ReadSidecar(filepath.Dir(wantFull)); err != nil || sidecarID != bookID {
		t.Errorf("sidecar = (%q, %v), want %q", sidecarID, err, bookID)
	}

	// Verify embedded tags were rewritten cleanly via internal/media/tags.go.
	tags, err := media.ReadTags(ctx, wantFull)
	if err != nil {
		t.Fatalf("ReadTags(%s): %v", wantFull, err)
	}
	if tags.Author != "J.R.R. Tolkien" || tags.AlbumArtist != "J.R.R. Tolkien" || tags.ForgeID != bookID {
		t.Errorf("unexpected rewritten tags: author=%q album_artist=%q forge_id=%q", tags.Author, tags.AlbumArtist, tags.ForgeID)
	}

	// Verify SQLite row updated.
	updatedBook, err := st.GetBook(ctx, bookID)
	if err != nil {
		t.Fatalf("GetBook: %v", err)
	}
	if updatedBook.Author != "J.R.R. Tolkien" || updatedBook.RelativePath != wantRel {
		t.Errorf("SQLite book = (author=%q, path=%q), want (%q, %q)", updatedBook.Author, updatedBook.RelativePath, "J.R.R. Tolkien", wantRel)
	}

	// Verify operations_log recorded OperationNormalize and RevertOperation restores path + tags.
	ops, err := st.ListOperationsByBook(ctx, bookID, 10)
	if err != nil || len(ops) != 1 || ops[0].Operation != store.OperationNormalize {
		t.Fatalf("unexpected operations: %+v (err=%v)", ops, err)
	}
	if _, err := p.RevertOperation(ctx, ops[0].ID); err != nil {
		t.Fatalf("RevertOperation(normalize): %v", err)
	}
	if _, err := os.Stat(oldFull); err != nil {
		t.Fatalf("expected reverted file restored at %s: %v", oldFull, err)
	}
	if _, err := os.Stat(wantFull); !os.IsNotExist(err) {
		t.Errorf("expected canonical file removed on revert, stat err = %v", err)
	}
	revertedTags, err := media.ReadTags(ctx, oldFull)
	if err != nil {
		t.Fatalf("ReadTags after revert: %v", err)
	}
	if revertedTags.Author != "J. R. R. Tolkien" {
		t.Errorf("reverted author tag = %q, want %q", revertedTags.Author, "J. R. R. Tolkien")
	}
	revertedBook, err := st.GetBook(ctx, bookID)
	if err != nil {
		t.Fatalf("GetBook after revert: %v", err)
	}
	if revertedBook.Author != "J. R. R. Tolkien" || revertedBook.RelativePath != oldRel {
		t.Errorf("reverted SQLite book = (%q, %q), want (%q, %q)", revertedBook.Author, revertedBook.RelativePath, "J. R. R. Tolkien", oldRel)
	}
}

func TestStage3B_BatchNormalize_DestinationCollisionAndCaseOnlyRename(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	p, st, libDir := setupHealthPipeline(t)

	// 1. Destination collision: target folder already contains another .m4b on disk -> must fail cleanly without clobbering.
	srcRel := "Old Author/Shared Title/Shared Title.m4b"
	srcFull := filepath.Join(libDir, filepath.FromSlash(srcRel))
	createRealLibraryM4B(t, srcFull, "Old Author", "Shared Title", "", "Narrator A", "", "")

	occupiedFull := filepath.Join(libDir, "New Author", "Shared Title", "Existing Occupant.m4b")
	if err := os.MkdirAll(filepath.Dir(occupiedFull), 0o755); err != nil {
		t.Fatalf("mkdir occupied: %v", err)
	}
	if err := os.WriteFile(occupiedFull, []byte("existing-book-do-not-clobber"), 0o644); err != nil {
		t.Fatalf("write occupied: %v", err)
	}

	colID := "01920000-0000-7000-8000-000000000401"
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      colID,
		Disposition:  store.DispositionShelved,
		RelativePath: srcRel,
		Author:       "Old Author",
		Title:        "Shared Title",
		Narrator:     "Narrator A",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook col: %v", err)
	}

	colSum, err := p.BatchNormalizeEntities(ctx, pipeline.BatchNormalizeRequest{
		Kind:    store.EntityAuthor,
		Sources: []string{"Old Author"},
		Target:  "New Author",
	}, nil)
	if err != nil {
		t.Fatalf("BatchNormalizeEntities collision: %v", err)
	}
	if colSum.Failed != 1 || colSum.Updated != 0 {
		t.Fatalf("expected collision failure, got %+v", colSum)
	}
	// Verify occupant untouched, source still intact, SQLite unchanged, failure op logged.
	if b, err := os.ReadFile(occupiedFull); err != nil || string(b) != "existing-book-do-not-clobber" {
		t.Errorf("occupied file modified or missing: %q (%v)", string(b), err)
	}
	if _, err := os.Stat(srcFull); err != nil {
		t.Errorf("source file must remain untouched on collision: %v", err)
	}
	if row, _ := st.GetBook(ctx, colID); row.Author != "Old Author" || row.RelativePath != srcRel {
		t.Errorf("SQLite state drifted on collision: %+v", row)
	}
	ops, _ := st.ListOperationsByBook(ctx, colID, 5)
	if len(ops) != 1 || ops[0].Operation != store.OperationNormalizeFailed {
		t.Errorf("expected OperationNormalizeFailed recorded, got %+v", ops)
	}

	// 2. Case-only author rename ("frank herbert" -> "Frank Herbert") succeeds cleanly.
	caseRel := "frank herbert/Dune Messiah/Dune Messiah.m4b"
	caseFull := filepath.Join(libDir, filepath.FromSlash(caseRel))
	createRealLibraryM4B(t, caseFull, "frank herbert", "Dune Messiah", "", "Scott Brick", "", "")
	caseID := "01920000-0000-7000-8000-000000000402"
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      caseID,
		Disposition:  store.DispositionShelved,
		RelativePath: caseRel,
		Author:       "frank herbert",
		Title:        "Dune Messiah",
		Narrator:     "Scott Brick",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook case: %v", err)
	}

	caseSum, err := p.BatchNormalizeEntities(ctx, pipeline.BatchNormalizeRequest{
		Kind:    store.EntityAuthor,
		Sources: []string{"frank herbert"},
		Target:  "Frank Herbert",
	}, nil)
	if err != nil {
		t.Fatalf("BatchNormalizeEntities case-only: %v", err)
	}
	if caseSum.Updated != 1 || caseSum.Failed != 0 {
		t.Fatalf("expected case-only rename to succeed, got %+v", caseSum)
	}
	wantCaseRel := "Frank Herbert/Dune Messiah/Dune Messiah.m4b"
	if _, err := os.Stat(filepath.Join(libDir, filepath.FromSlash(wantCaseRel))); err != nil {
		t.Fatalf("expected renamed file at %s: %v", wantCaseRel, err)
	}
}

func TestStage3B_BatchNormalize_PreflightPermissionFailureAndFaultIsolation(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses filesystem DAC permissions")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	p, st, libDir := setupHealthPipeline(t)

	// Book 1 (sorted first by title): sits in a read-only 0555 directory -> pre-flight must fail cleanly.
	lockedRel := "Bad Speling/A Locked Book/A Locked Book.m4b"
	lockedFull := filepath.Join(libDir, filepath.FromSlash(lockedRel))
	createRealLibraryM4B(t, lockedFull, "Bad Speling", "A Locked Book", "", "Narrator X", "", "")
	lockedDir := filepath.Dir(lockedFull)
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

	// Book 2 (sorted second by title): writable -> MUST still succeed despite Book 1 failing.
	goodRel := "Bad Speling/B Writable Book/B Writable Book.m4b"
	goodFull := filepath.Join(libDir, filepath.FromSlash(goodRel))
	createRealLibraryM4B(t, goodFull, "Bad Speling", "B Writable Book", "", "Narrator X", "", "")

	lockedID := "01920000-0000-7000-8000-000000000501"
	goodID := "01920000-0000-7000-8000-000000000502"
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      lockedID,
		Disposition:  store.DispositionShelved,
		RelativePath: lockedRel,
		Author:       "Bad Speling",
		Title:        "A Locked Book",
		Narrator:     "Narrator X",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook locked: %v", err)
	}
	if _, err := st.CreateBook(ctx, store.Book{
		ForgeID:      goodID,
		Disposition:  store.DispositionShelved,
		RelativePath: goodRel,
		Author:       "Bad Speling",
		Title:        "B Writable Book",
		Narrator:     "Narrator X",
		Format:       "m4b",
	}); err != nil {
		t.Fatalf("CreateBook good: %v", err)
	}

	if err := os.Chmod(lockedDir, 0o555); err != nil {
		t.Fatalf("chmod 0555: %v", err)
	}

	summary, err := p.BatchNormalizeEntities(ctx, pipeline.BatchNormalizeRequest{
		Kind:    store.EntityAuthor,
		Sources: []string{"Bad Speling"},
		Target:  "Good Spelling",
	}, nil)
	if err != nil {
		t.Fatalf("BatchNormalizeEntities: %v", err)
	}

	if summary.Total != 2 || summary.Updated != 1 || summary.Moved != 1 || summary.Failed != 1 {
		t.Fatalf("expected 1 updated + 1 failed (fault isolation), got %+v", summary)
	}
	if len(summary.Failures) != 1 || !strings.Contains(summary.Failures[0], "A Locked Book") {
		t.Errorf("expected failure summary mentioning A Locked Book, got %v", summary.Failures)
	}

	// Restore dir mode so we can inspect/read locked file cleanly.
	_ = os.Chmod(lockedDir, 0o755)

	// Locked book: disk file, tags, and SQLite must remain untouched + OperationNormalizeFailed recorded.
	if _, err := os.Stat(lockedFull); err != nil {
		t.Errorf("locked book should still exist at original path: %v", err)
	}
	lockedRow, _ := st.GetBook(ctx, lockedID)
	if lockedRow.Author != "Bad Speling" || lockedRow.RelativePath != lockedRel {
		t.Errorf("locked SQLite row mutated on preflight failure: %+v", lockedRow)
	}
	lockedTags, err := media.ReadTags(ctx, lockedFull)
	if err != nil || lockedTags.Author != "Bad Speling" {
		t.Errorf("locked file tags mutated or unreadable: author=%q err=%v", lockedTags.Author, err)
	}
	lockedOps, _ := st.ListOperationsByBook(ctx, lockedID, 5)
	if len(lockedOps) != 1 || lockedOps[0].Operation != store.OperationNormalizeFailed {
		t.Errorf("expected OperationNormalizeFailed for locked book, got %+v", lockedOps)
	}

	// Good book: moved, retagged, SQLite updated, OperationNormalize recorded.
	wantGoodRel := "Good Spelling/B Writable Book/B Writable Book.m4b"
	wantGoodFull := filepath.Join(libDir, filepath.FromSlash(wantGoodRel))
	if _, err := os.Stat(wantGoodFull); err != nil {
		t.Fatalf("expected good book moved to %s: %v", wantGoodFull, err)
	}
	goodRow, _ := st.GetBook(ctx, goodID)
	if goodRow.Author != "Good Spelling" || goodRow.RelativePath != wantGoodRel {
		t.Errorf("good book SQLite row not updated: %+v", goodRow)
	}
	goodOps, _ := st.ListOperationsByBook(ctx, goodID, 5)
	if len(goodOps) != 1 || goodOps[0].Operation != store.OperationNormalize {
		t.Errorf("expected OperationNormalize for good book, got %+v", goodOps)
	}
}

func TestListLibraryEntities_SeriesIgnoresArticles_AuthorAndNarratorDoNot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _ := setupHealthPipeline(t)

	seed := []store.Book{
		{Author: "The Author Collective", Title: "Book 1", Series: "The Expanse", Narrator: "The Full Cast"},
		{Author: "Brandon Sanderson", Title: "Book 2", Series: "Cradle", Narrator: "Michael Kramer"},
		{Author: "A. G. Riddle", Title: "Book 3", Series: "A Memory", Narrator: "An Narrator"},
		{Author: "Zack Z.", Title: "Book 4", Series: "Mirage", Narrator: "Zack Voice"},
	}
	for _, b := range seed {
		id, _ := identity.NewForgeID()
		b.ForgeID = id
		b.Disposition = store.DispositionShelved
		b.Format = "m4b"
		b.RelativePath = b.Author + "/" + b.Title + "_" + id + ".m4b"
		if _, err := st.CreateBook(ctx, b); err != nil {
			t.Fatalf("CreateBook(%s): %v", b.Title, err)
		}
	}

	// Series entities MUST ignore leading articles: Cradle -> The Expanse -> A Memory -> Mirage.
	serRes, err := p.ListLibraryEntities(ctx, store.EntitySeries, "", false)
	if err != nil {
		t.Fatalf("ListLibraryEntities(series): %v", err)
	}
	gotSeries := make([]string, len(serRes.Items))
	for i, it := range serRes.Items {
		gotSeries[i] = it.Name
	}
	wantSeries := []string{"Cradle", "The Expanse", "A Memory", "Mirage"}
	if strings.Join(gotSeries, "|") != strings.Join(wantSeries, "|") {
		t.Errorf("series entity order = %v, want %v", gotSeries, wantSeries)
	}

	// Author entities MUST NOT strip leading articles ("The Author Collective" stays under T, after Brandon Sanderson).
	authRes, err := p.ListLibraryEntities(ctx, store.EntityAuthor, "", false)
	if err != nil {
		t.Fatalf("ListLibraryEntities(author): %v", err)
	}
	gotAuthors := make([]string, len(authRes.Items))
	for i, it := range authRes.Items {
		gotAuthors[i] = it.Name
	}
	wantAuthors := []string{"A. G. Riddle", "Brandon Sanderson", "The Author Collective", "Zack Z."}
	if strings.Join(gotAuthors, "|") != strings.Join(wantAuthors, "|") {
		t.Errorf("author entity order = %v, want %v", gotAuthors, wantAuthors)
	}

	// Narrator entities MUST NOT strip leading articles ("An Narrator" stays under A, "The Full Cast" stays under T).
	narRes, err := p.ListLibraryEntities(ctx, store.EntityNarrator, "", false)
	if err != nil {
		t.Fatalf("ListLibraryEntities(narrator): %v", err)
	}
	gotNarrators := make([]string, len(narRes.Items))
	for i, it := range narRes.Items {
		gotNarrators[i] = it.Name
	}
	wantNarrators := []string{"An Narrator", "Michael Kramer", "The Full Cast", "Zack Voice"}
	if strings.Join(gotNarrators, "|") != strings.Join(wantNarrators, "|") {
		t.Errorf("narrator entity order = %v, want %v", gotNarrators, wantNarrators)
	}
}
