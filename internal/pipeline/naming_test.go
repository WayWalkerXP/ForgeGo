package pipeline_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/media"
	"github.com/waywalkerxp/forgego/internal/pipeline"
)

func TestRenderShelfPath_SeriesAndStandalone(t *testing.T) {
	t.Parallel()

	year := 1982
	withSeries := media.Metadata{
		Author:      "David Eddings",
		Album:       "Pawn of Prophecy",
		Series:      "The Belgariad",
		SeriesIndex: "1",
		Year:        &year,
		AudibleASIN: "B002V0QUOA",
	}

	got, err := pipeline.RenderShelfPath(
		"/lib",
		config.DefaultShelfTemplate,
		config.DefaultFilenameTemplate,
		withSeries,
		".m4b",
	)
	if err != nil {
		t.Fatalf("RenderShelfPath with series: %v", err)
	}
	want := filepath.Join("/lib", "David Eddings", "The Belgariad", "01 - Pawn of Prophecy", "Pawn of Prophecy (1982) [B002V0QUOA].m4b")
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	standalone := media.Metadata{
		Author: "Author: One",
		Album:  "Space: 1969",
	}
	gotStandalone, err := pipeline.RenderShelfPath(
		"/lib",
		config.DefaultShelfTemplate,
		config.DefaultFilenameTemplate,
		standalone,
		".m4b",
	)
	if err != nil {
		t.Fatalf("RenderShelfPath standalone: %v", err)
	}
	wantStandalone := filepath.Join("/lib", "Author_ One", "Space_ 1969", "Space_ 1969.m4b")
	if gotStandalone != wantStandalone {
		t.Errorf("got  %q\nwant %q", gotStandalone, wantStandalone)
	}
}

func TestCollisionSafePath_CaseInsensitive(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	existing := filepath.Join(dir, "Dune.m4b")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatalf("write existing: %v", err)
	}

	// Case-insensitive collision must pick (2).
	cand, err := pipeline.CollisionSafePath(filepath.Join(dir, "dune.m4b"), nil)
	if err != nil {
		t.Fatalf("CollisionSafePath: %v", err)
	}
	if filepath.Base(cand) != "dune (2).m4b" {
		t.Errorf("got %q, want dune (2).m4b", filepath.Base(cand))
	}

	// Reserving (2) must pick (3).
	reserved := map[string]struct{}{cand: {}}
	cand3, err := pipeline.CollisionSafePath(filepath.Join(dir, "dune.m4b"), reserved)
	if err != nil {
		t.Fatalf("CollisionSafePath reserved: %v", err)
	}
	if filepath.Base(cand3) != "dune (3).m4b" {
		t.Errorf("got %q, want dune (3).m4b", filepath.Base(cand3))
	}
}
