package pipeline_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/store"
)

func setupStage4BPipeline(t *testing.T) (*pipeline.Pipeline, *store.Store, string, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	inDir := filepath.Join(base, "incoming")
	outDir := filepath.Join(base, "output")
	archDir := filepath.Join(base, "archive")
	dupDir := filepath.Join(base, "duplicates")
	libDir := filepath.Join(base, "library")
	stateDir := filepath.Join(base, "state")
	for _, d := range []string{inDir, outDir, archDir, dupDir, libDir, stateDir} {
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
			IncomingDir:   inDir,
			OutputDir:     outDir,
			ArchiveDir:    archDir,
			DuplicatesDir: dupDir,
			LibraryDir:    libDir,
			StateDir:      stateDir,
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Safety: config.SafetyConfig{
			SafeTagWrites: true,
		},
	}
	return pipeline.New(cfg, st, nil), st, libDir, dupDir, archDir
}

func makeStage4BTestJPEG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestStage4B_MoveLoserToHoldingDuplicates_CollisionPruneAndRevert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, libDir, dupDir, archDir := setupStage4BPipeline(t)

	// Create winner and loser files inside library_dir.
	winnerRel := "Frank Herbert/Dune/Dune.m4b"
	winnerAbs := filepath.Join(libDir, winnerRel)
	loserRel := "Frank Herbert/Dune Old/Dune.m4b"
	loserAbs := filepath.Join(libDir, loserRel)

	if err := os.MkdirAll(filepath.Dir(winnerAbs), 0o755); err != nil {
		t.Fatalf("mkdir winner: %v", err)
	}
	if err := os.WriteFile(winnerAbs, []byte("winner-m4b-data"), 0o644); err != nil {
		t.Fatalf("write winner: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(loserAbs), 0o755); err != nil {
		t.Fatalf("mkdir loser: %v", err)
	}
	if err := os.WriteFile(loserAbs, []byte("loser-m4b-data"), 0o644); err != nil {
		t.Fatalf("write loser: %v", err)
	}

	// Pre-populate a colliding filename in duplicates_dir to verify collision-safe suffixing.
	colliding := filepath.Join(dupDir, "Dune.m4b")
	if err := os.WriteFile(colliding, []byte("already-in-holding"), 0o644); err != nil {
		t.Fatalf("write colliding: %v", err)
	}

	winnerID := seedShelvedBook(t, st, store.Book{
		Author:       "Frank Herbert",
		Title:        "Dune",
		AudibleASIN:  "B002V1OF70",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  75600,
		ChapterCount: intPtr(20),
		HasCover:     boolPtr(true),
		RelativePath: winnerRel,
	})
	loserID := seedShelvedBook(t, st, store.Book{
		Author:       "Frank Herbert",
		Title:        "Dune",
		AudibleASIN:  "B002V1OF70",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  75610,
		ChapterCount: intPtr(0),
		HasCover:     boolPtr(false),
		RelativePath: loserRel,
	})
	if err := identity.WriteSidecar(filepath.Dir(loserAbs), loserID); err != nil {
		t.Fatalf("WriteSidecar: %v", err)
	}

	summary, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil || summary.TotalGroups != 1 {
		t.Fatalf("ScanLibraryDuplicates: summary=%+v err=%v", summary, err)
	}
	groups, _, err := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if err != nil || len(groups) != 1 {
		t.Fatalf("ListDuplicateGroups: len=%d err=%v", len(groups), err)
	}
	groupID := groups[0].ID

	// Execute MoveDuplicateLoserToHolding.
	res, err := p.MoveDuplicateLoserToHolding(ctx, groupID, winnerID, loserID)
	if err != nil {
		t.Fatalf("MoveDuplicateLoserToHolding: %v", err)
	}

	// Must land in duplicates_dir (NOT archive_dir) with collision suffix, preserving pre-existing file.
	if filepath.Dir(res.HoldingPath) != dupDir {
		t.Fatalf("HoldingPath = %q, want inside duplicates_dir %q", res.HoldingPath, dupDir)
	}
	if res.HoldingPath == colliding {
		t.Fatalf("HoldingPath clobbered existing colliding file %q", colliding)
	}
	if !strings.Contains(filepath.Base(res.HoldingPath), "(2)") {
		t.Errorf("expected collision-suffixed filename, got %q", filepath.Base(res.HoldingPath))
	}
	if archEntries, _ := os.ReadDir(archDir); len(archEntries) != 0 {
		t.Fatalf("archive_dir must remain untouched, found %d entries", len(archEntries))
	}
	if data, err := os.ReadFile(colliding); err != nil || string(data) != "already-in-holding" {
		t.Fatalf("existing colliding file altered: data=%q err=%v", string(data), err)
	}
	if data, err := os.ReadFile(res.HoldingPath); err != nil || string(data) != "loser-m4b-data" {
		t.Fatalf("moved loser contents mismatch: data=%q err=%v", string(data), err)
	}

	// Empty loser directory must be pruned, while library_dir and winner's folder stay intact.
	if _, err := os.Stat(filepath.Dir(loserAbs)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected empty loser parent dir %q to be pruned, stat err=%v", filepath.Dir(loserAbs), err)
	}
	if _, err := os.Stat(winnerAbs); err != nil {
		t.Errorf("winner file should still exist: %v", err)
	}
	if _, err := os.Stat(libDir); err != nil {
		t.Errorf("library_dir must never be pruned: %v", err)
	}

	// Loser removed from SQLite books, group resolved, duplicate_conflicts links moved file to winner.
	if _, err := st.GetBook(ctx, loserID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expected loser removed from books, err=%v", err)
	}
	counts, _ := st.CountDuplicateGroups(ctx)
	if counts.TotalOpen != 0 {
		t.Errorf("expected 0 open duplicate groups after resolution, got %d", counts.TotalOpen)
	}
	if res.OperationID <= 0 {
		t.Fatalf("expected recorded OperationDuplicateResolve ID > 0")
	}

	// Holding -> Duplicates scanner should correlate the moved file directly to winner.
	holdingEntries, err := p.ListHoldingEntries(ctx, pipeline.HoldingBucketDuplicates)
	if err != nil {
		t.Fatalf("ListHoldingEntries(duplicates): %v", err)
	}
	matchedMoved := false
	for _, e := range holdingEntries {
		if e.AbsPath == res.HoldingPath && e.MatchedBook != nil && e.MatchedBook.ForgeID == winnerID {
			matchedMoved = true
		}
	}
	if !matchedMoved {
		t.Errorf("expected moved file %q to correlate with winner %s in Holding -> Duplicates", res.HoldingPath, winnerID)
	}

	// RevertOperation should restore loser cleanly from Holding -> Duplicates back to library_dir & SQLite.
	if _, err := p.RevertOperation(ctx, res.OperationID); err != nil {
		t.Fatalf("RevertOperation(move_to_holding): %v", err)
	}
	if _, err := os.Stat(loserAbs); err != nil {
		t.Fatalf("expected loser restored to %q after revert: %v", loserAbs, err)
	}
	if _, err := os.Stat(res.HoldingPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected holding copy removed after revert, stat err=%v", err)
	}
	if restored, err := st.GetBook(ctx, loserID); err != nil || restored.RelativePath != loserRel {
		t.Fatalf("expected loser book restored in SQLite, got %+v err=%v", restored, err)
	}
}

func TestStage4B_MoveLoserPreflightPermissionFailureLeavesNoPartialState(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("chmod 0555 preflight test skipped when running as root")
	}
	ctx := context.Background()
	p, st, libDir, dupDir, _ := setupStage4BPipeline(t)

	winnerAbs := filepath.Join(libDir, "Author P/Book P/Book P.m4b")
	loserDir := filepath.Join(libDir, "Author P/Book P Locked")
	loserAbs := filepath.Join(loserDir, "Book P.m4b")
	if err := os.MkdirAll(filepath.Dir(winnerAbs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(winnerAbs, []byte("winner"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(loserDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loserAbs, []byte("loser"), 0o644); err != nil {
		t.Fatal(err)
	}

	winnerID := seedShelvedBook(t, st, store.Book{
		Author:       "Author P",
		Title:        "Book P",
		AudibleASIN:  "B0PREFLIGHT",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  10000,
		RelativePath: "Author P/Book P/Book P.m4b",
	})
	loserID := seedShelvedBook(t, st, store.Book{
		Author:       "Author P",
		Title:        "Book P",
		AudibleASIN:  "B0PREFLIGHT",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  10000,
		RelativePath: "Author P/Book P Locked/Book P.m4b",
	})

	if _, err := p.ScanLibraryDuplicates(ctx, nil); err != nil {
		t.Fatal(err)
	}
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if len(groups) != 1 {
		t.Fatalf("expected 1 duplicate group, got %d", len(groups))
	}

	// Lock loser's parent folder read-only.
	if err := os.Chmod(loserDir, 0o555); err != nil {
		t.Fatalf("chmod 0555: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(loserDir, 0o755) })

	_, err := p.MoveDuplicateLoserToHolding(ctx, groups[0].ID, winnerID, loserID)
	if !errors.Is(err, pipeline.ErrPermissionPreflight) {
		t.Fatalf("expected ErrPermissionPreflight, got %v", err)
	}

	// Verify zero partial mutations: nothing in duplicates_dir, loser still in SQLite, group still open.
	if entries, _ := os.ReadDir(dupDir); len(entries) != 0 {
		t.Errorf("duplicates_dir should be empty on pre-flight failure, got %d files", len(entries))
	}
	if _, err := st.GetBook(ctx, loserID); err != nil {
		t.Errorf("loser must remain in SQLite after pre-flight failure: %v", err)
	}
	counts, _ := st.CountDuplicateGroups(ctx)
	if counts.TotalOpen != 1 {
		t.Errorf("duplicate group must remain open after pre-flight failure, got %d", counts.TotalOpen)
	}
}

func TestStage4B_DeleteLoserFlowAndNonRevertibleOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, libDir, _, _ := setupStage4BPipeline(t)

	winnerAbs := filepath.Join(libDir, "Author D/Book D/Book D.m4b")
	loserAbs := filepath.Join(libDir, "Author D/Book D Copy/Book D.m4b")
	for _, f := range []string{winnerAbs, loserAbs} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	winnerID := seedShelvedBook(t, st, store.Book{
		Author:       "Author D",
		Title:        "Book D",
		AudibleASIN:  "B0DELETE001",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  12000,
		RelativePath: "Author D/Book D/Book D.m4b",
	})
	loserID := seedShelvedBook(t, st, store.Book{
		Author:       "Author D",
		Title:        "Book D",
		AudibleASIN:  "B0DELETE001",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  12000,
		RelativePath: "Author D/Book D Copy/Book D.m4b",
	})
	_ = identity.WriteSidecar(filepath.Dir(loserAbs), loserID)

	if _, err := p.ScanLibraryDuplicates(ctx, nil); err != nil {
		t.Fatal(err)
	}
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if len(groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(groups))
	}

	delRes, err := p.DeleteDuplicateLoser(ctx, groups[0].ID, winnerID, loserID)
	if err != nil {
		t.Fatalf("DeleteDuplicateLoser: %v", err)
	}
	if delRes.DeletedPath != loserAbs {
		t.Errorf("DeletedPath = %q, want %q", delRes.DeletedPath, loserAbs)
	}
	if _, err := os.Stat(loserAbs); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("loser file should be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(loserAbs)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty loser parent dir should be pruned, stat err=%v", err)
	}
	if _, err := st.GetBook(ctx, loserID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("loser should be removed from SQLite, err=%v", err)
	}
	counts, _ := st.CountDuplicateGroups(ctx)
	if counts.TotalOpen != 0 {
		t.Errorf("expected 0 open groups after delete, got %d", counts.TotalOpen)
	}

	// Verify duplicate_resolve operation is recorded on winner and cannot be reverted.
	ops, err := st.ListOperationsByBook(ctx, winnerID, 10)
	if err != nil || len(ops) == 0 {
		t.Fatalf("expected duplicate_resolve operation on winner, ops=%d err=%v", len(ops), err)
	}
	if ops[0].Operation != store.OperationDuplicateResolve {
		t.Fatalf("operation = %q, want %q", ops[0].Operation, store.OperationDuplicateResolve)
	}
	if _, err := p.RevertOperation(ctx, ops[0].ID); !errors.Is(err, pipeline.ErrNotRevertible) {
		t.Fatalf("expected ErrNotRevertible for deleted loser operation, got %v", err)
	}
}

func TestStage4B_TransplantMetadataAndCoverIntoLoserCanonicalFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, libDir, dupDir, _ := setupStage4BPipeline(t)

	// Simulate the Shadebound case:
	// - Winner has better audio (128k, chaptered), but un-normalized author spelling ("J.R.R. Author") and no cover.
	// - Loser has lower bitrate (64k), curated metadata ("J. R. R. Author", Series "Chronicles #2", Narrator "Pro Voice"),
	//   embedded cover art, AND currently occupies the exact canonical destination folder!
	winnerRel := "J.R.R. Author/Shadebound/Shadebound.m4b"
	winnerAbs := filepath.Join(libDir, winnerRel)
	loserRel := "J. R. R. Author/Chronicles/02 - Shadebound/Shadebound (2022) [B0BDT1ZTGS].m4b"
	loserAbs := filepath.Join(libDir, loserRel)

	createRealLibraryM4B(t, winnerAbs, "J.R.R. Author", "Shadebound", "", "", "2022", "B0BDT1ZTGS")
	createRealLibraryM4B(t, loserAbs, "J. R. R. Author", "Shadebound", "Chronicles", "Pro Voice", "2022", "B0BDT1ZTGS")

	// Embed real JPEG cover art into loser only.
	jpegBytes := makeStage4BTestJPEG(t, 200, 80, 40)
	if err := media.EmbedCover(ctx, loserAbs, jpegBytes, true); err != nil {
		t.Fatalf("EmbedCover(loser): %v", err)
	}

	yr := 2022
	winnerID := seedShelvedBook(t, st, store.Book{
		Author:       "J.R.R. Author",
		Title:        "Shadebound",
		Year:         &yr,
		AudibleASIN:  "B0BDT1ZTGS",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  54000,
		ChapterCount: intPtr(40),
		HasCover:     boolPtr(false),
		RelativePath: winnerRel,
	})
	loserID := seedShelvedBook(t, st, store.Book{
		Author:       "J. R. R. Author",
		Title:        "Shadebound",
		Series:       "Chronicles",
		SeriesIndex:  "2",
		Narrator:     "Pro Voice",
		Year:         &yr,
		AudibleASIN:  "B0BDT1ZTGS",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  54005,
		ChapterCount: intPtr(10),
		HasCover:     boolPtr(true),
		RelativePath: loserRel,
	})

	if _, err := p.ScanLibraryDuplicates(ctx, nil); err != nil {
		t.Fatal(err)
	}
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	if len(groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(groups))
	}

	res, err := p.TransplantDuplicateAndDispose(ctx, pipeline.TransplantDuplicateRequest{
		GroupID:           groups[0].ID,
		WinnerID:          winnerID,
		LoserID:           loserID,
		PullMetadata:      true,
		OverwriteExisting: true,
		PullCover:         true,
		DisposeAction:     "holding",
	})
	if err != nil {
		t.Fatalf("TransplantDuplicateAndDispose: %v", err)
	}
	if !res.PulledMetadata || !res.PulledCover || !res.WinnerMoved {
		t.Fatalf("unexpected transplant flags: %+v", res)
	}
	if filepath.Dir(res.HoldingPath) != dupDir {
		t.Fatalf("loser holding path = %q, want inside %q", res.HoldingPath, dupDir)
	}

	// Winner must have moved into the canonical folder formerly occupied by loser!
	expectedCanonicalRel := "J. R. R. Author/Chronicles/02 - Shadebound/Shadebound (2022) [B0BDT1ZTGS].m4b"
	if res.WinnerAfterRel != expectedCanonicalRel {
		t.Errorf("WinnerAfterRel = %q, want %q", res.WinnerAfterRel, expectedCanonicalRel)
	}
	finalAbs := filepath.Join(libDir, expectedCanonicalRel)
	if _, err := os.Stat(finalAbs); err != nil {
		t.Fatalf("winner missing at canonical path %q: %v", finalAbs, err)
	}
	// Old winner folder ("J.R.R. Author") must be pruned because it is now empty.
	if _, err := os.Stat(filepath.Join(libDir, "J.R.R. Author")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected empty old winner author dir to be pruned, stat err=%v", err)
	}

	// Embedded tags & cover on winner file must reflect transplanted values.
	tags, err := media.ReadTags(ctx, finalAbs)
	if err != nil {
		t.Fatalf("ReadTags(winner): %v", err)
	}
	if tags.Author != "J. R. R. Author" || tags.Series != "Chronicles" || tags.Narrator != "Pro Voice" {
		t.Errorf("transplanted tags mismatch: author=%q series=%q narrator=%q", tags.Author, tags.Series, tags.Narrator)
	}
	extractedCover, _, err := media.ExtractCoverOrFolder(ctx, finalAbs)
	if err != nil || len(extractedCover) == 0 {
		t.Errorf("expected embedded cover on winner after transplant, len=%d err=%v", len(extractedCover), err)
	}

	// SQLite row updated and loser removed.
	gotWinner, err := st.GetBook(ctx, winnerID)
	if err != nil {
		t.Fatalf("GetBook(winner): %v", err)
	}
	if gotWinner.Author != "J. R. R. Author" || gotWinner.Series != "Chronicles" || gotWinner.SeriesIndex != "2" || gotWinner.HasCover == nil || !*gotWinner.HasCover {
		t.Errorf("winner DB row not updated properly: %+v", gotWinner)
	}
	if _, err := st.GetBook(ctx, loserID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("loser should be removed from SQLite, err=%v", err)
	}

	// Verify RevertOperation restores both winner (original path & tags) and loser (from Holding -> Duplicates).
	if _, err := p.RevertOperation(ctx, res.OperationID); err != nil {
		t.Fatalf("RevertOperation(transplant): %v", err)
	}
	if _, err := os.Stat(winnerAbs); err != nil {
		t.Errorf("winner not restored to original path %q: %v", winnerAbs, err)
	}
	if _, err := os.Stat(loserAbs); err != nil {
		t.Errorf("loser not restored to original path %q: %v", loserAbs, err)
	}
	revertedTags, err := media.ReadTags(ctx, winnerAbs)
	if err != nil || revertedTags.Author != "J.R.R. Author" {
		t.Errorf("winner tags not restored on revert: author=%q err=%v", revertedTags.Author, err)
	}
	if _, err := st.GetBook(ctx, loserID); err != nil {
		t.Errorf("loser book not restored in SQLite on revert: %v", err)
	}
}

func TestStage4B_IgnoreAndUnignoreRoundTripWithRescan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, _, _, _ := setupStage4BPipeline(t)

	idA := seedShelvedBook(t, st, store.Book{
		Author:      "N. K. Jemisin",
		Title:       "The Fifth Season",
		AudibleASIN: "B012ADC7X8",
		Format:      "m4b",
		BitrateKbps: 128,
		DurationSec: 55000,
	})
	idB := seedShelvedBook(t, st, store.Book{
		Author:      "N. K. Jemisin",
		Title:       "The Fifth Season (Alt)",
		AudibleASIN: "B012ADC7X8",
		Format:      "m4b",
		BitrateKbps: 64,
		DurationSec: 55005,
	})

	// Initial scan detects the pair.
	s1, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil || s1.TotalGroups != 1 {
		t.Fatalf("initial scan: summary=%+v err=%v", s1, err)
	}
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	groupID := groups[0].ID

	// Mark as Not Duplicates -> immediately dismissed, ignored count = 1.
	added, err := p.IgnoreDuplicateGroup(ctx, groupID)
	if err != nil || added != 1 {
		t.Fatalf("IgnoreDuplicateGroup: added=%d err=%v", added, err)
	}
	counts, _ := st.CountDuplicateGroups(ctx)
	if counts.TotalOpen != 0 {
		t.Fatalf("expected 0 open groups immediately after ignore, got %d", counts.TotalOpen)
	}
	ignCount, _ := st.CountIgnoredDuplicatePairs(ctx)
	if ignCount != 1 {
		t.Fatalf("expected 1 ignored pair, got %d", ignCount)
	}

	// Subsequent scan must skip the ignored pair!
	s2, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil || s2.TotalGroups != 0 {
		t.Fatalf("rescan while ignored must find 0 groups, got %+v err=%v", s2, err)
	}

	// Un-ignore (test reversed order idB, idA to verify canonical ordering).
	if err := p.UnignoreDuplicatePair(ctx, idB, idA); err != nil {
		t.Fatalf("UnignoreDuplicatePair: %v", err)
	}
	ignCount, _ = st.CountIgnoredDuplicatePairs(ctx)
	if ignCount != 0 {
		t.Fatalf("expected 0 ignored pairs after un-ignore, got %d", ignCount)
	}

	// Subsequent scan must detect the pair again!
	s3, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil || s3.TotalGroups != 1 {
		t.Fatalf("rescan after un-ignore must find 1 group, got %+v err=%v", s3, err)
	}
}

func TestStage4B_ThreeCopyGroupPartialResolutionAndDissolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, st, libDir, _, _ := setupStage4BPipeline(t)

	writeStub := func(rel string) {
		t.Helper()
		full := filepath.Join(libDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("stub-"+rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rel1 := "Brandon Sanderson/Mistborn/01 - Copy 1/Mistborn.m4b"
	rel2 := "Brandon Sanderson/Mistborn/01 - Copy 2/Mistborn.m4b"
	rel3 := "Brandon Sanderson/Mistborn/01 - Copy 3/Mistborn.mp3"
	writeStub(rel1)
	writeStub(rel2)
	writeStub(rel3)

	id1 := seedShelvedBook(t, st, store.Book{
		Author:       "Brandon Sanderson",
		Title:        "The Final Empire",
		AudibleASIN:  "B002V0Q4M4",
		Format:       "m4b",
		BitrateKbps:  128,
		DurationSec:  88000,
		ChapterCount: intPtr(40),
		HasCover:     boolPtr(true),
		RelativePath: rel1,
	})
	id2 := seedShelvedBook(t, st, store.Book{
		Author:       "Brandon Sanderson",
		Title:        "The Final Empire (64k)",
		AudibleASIN:  "B002V0Q4M4",
		Format:       "m4b",
		BitrateKbps:  64,
		DurationSec:  88500,
		ChapterCount: intPtr(40),
		HasCover:     boolPtr(true),
		RelativePath: rel2,
	})
	id3 := seedShelvedBook(t, st, store.Book{
		Author:       "Brandon Sanderson",
		Title:        "The Final Empire (MP3)",
		AudibleASIN:  "B002V0Q4M4",
		Format:       "mp3",
		BitrateKbps:  64,
		DurationSec:  88000,
		ChapterCount: intPtr(0),
		RelativePath: rel3,
	})

	summary, err := p.ScanLibraryDuplicates(ctx, nil)
	if err != nil || summary.TotalGroups != 1 {
		t.Fatalf("scan 3-copy group: %+v err=%v", summary, err)
	}
	groups, _, _ := st.ListDuplicateGroups(ctx, store.DuplicateGroupFilter{Tier: "all"})
	groupID := groups[0].ID
	if len(groups[0].Members) != 3 {
		t.Fatalf("expected 3 members, got %d", len(groups[0].Members))
	}

	// Swap recommended winner from id1 to id2 and verify.
	if err := p.SwapDuplicateGroupRecommended(ctx, groupID, id2); err != nil {
		t.Fatalf("SwapDuplicateGroupRecommended: %v", err)
	}
	swapped, err := st.GetDuplicateGroup(ctx, groupID)
	if err != nil || swapped.RecommendedBookID != id2 {
		t.Fatalf("expected RecommendedBookID=%s after swap, got %q err=%v", id2, swapped.RecommendedBookID, err)
	}

	// Step 1: Move id3 to Holding -> Duplicates. Group must remain OPEN with 2 members (id1 & id2).
	if _, err := p.MoveDuplicateLoserToHolding(ctx, groupID, id2, id3); err != nil {
		t.Fatalf("MoveDuplicateLoserToHolding(id3): %v", err)
	}
	afterFirst, err := st.GetDuplicateGroup(ctx, groupID)
	if err != nil {
		t.Fatalf("expected 2-member group to remain open after removing 1 of 3, err=%v", err)
	}
	if afterFirst.Status != store.DupGroupOpen || len(afterFirst.Members) != 2 {
		t.Fatalf("after 1st disposition: status=%s members=%d, want open with 2", afterFirst.Status, len(afterFirst.Members))
	}
	if afterFirst.RecommendedBookID != id1 {
		t.Errorf("expected highest-scoring id1 (%s) re-evaluated as RecommendedBookID, got %q", id1, afterFirst.RecommendedBookID)
	}

	// Step 2: Ignore id2 against remaining member id1 -> < 2 non-ignored members remain -> group dissolves cleanly.
	added, err := p.IgnoreDuplicateMember(ctx, groupID, id2)
	if err != nil || added != 1 {
		t.Fatalf("IgnoreDuplicateMember(id2): added=%d err=%v", added, err)
	}
	counts, _ := st.CountDuplicateGroups(ctx)
	if counts.TotalOpen != 0 {
		t.Fatalf("expected group dissolved once < 2 non-ignored members remain, open=%d", counts.TotalOpen)
	}
}
