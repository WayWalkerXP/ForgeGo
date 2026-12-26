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

func TestFormatShelfSuffix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"Ray Porter", "(Ray Porter)"},
		{"(Ray Porter)", "(Ray Porter)"},
		{"[B002V0QUOA]", "[B002V0QUOA]"},
		{"GraphicAudio", "(GraphicAudio)"},
		{"(  )", ""},
		{"[ ]", ""},
		{"Edition: 2024/UK", "(Edition_ 2024_UK)"},
	}
	for _, tc := range cases {
		if got := pipeline.FormatShelfSuffix(tc.in); got != tc.want {
			t.Errorf("FormatShelfSuffix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRenderShelfPathWithSuffix(t *testing.T) {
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

	gotSeries, err := pipeline.RenderShelfPathWithSuffix(
		"/lib",
		config.DefaultShelfTemplate,
		config.DefaultFilenameTemplate,
		withSeries,
		"Ray Porter",
		".m4b",
	)
	if err != nil {
		t.Fatalf("RenderShelfPathWithSuffix series: %v", err)
	}
	wantSeries := filepath.Join("/lib", "David Eddings", "The Belgariad", "01 - Pawn of Prophecy (Ray Porter)", "Pawn of Prophecy (1982) [B002V0QUOA].m4b")
	if gotSeries != wantSeries {
		t.Errorf("series got  %q\nwant %q", gotSeries, wantSeries)
	}

	standalone := media.Metadata{
		Author: "Author: One",
		Album:  "Space: 1969",
	}
	gotStandalone, err := pipeline.RenderShelfPathWithSuffix(
		"/lib",
		config.DefaultShelfTemplate,
		config.DefaultFilenameTemplate,
		standalone,
		"[B002V0QUOA]",
		".m4b",
	)
	if err != nil {
		t.Fatalf("RenderShelfPathWithSuffix standalone: %v", err)
	}
	wantStandalone := filepath.Join("/lib", "Author_ One", "Space_ 1969 [B002V0QUOA]", "Space_ 1969.m4b")
	if gotStandalone != wantStandalone {
		t.Errorf("standalone got  %q\nwant %q", gotStandalone, wantStandalone)
	}

	// Custom template without <album>/<title> still gets a dedicated book subfolder.
	gotCustom, err := pipeline.RenderShelfPathWithSuffix(
		"/lib",
		"<author>",
		config.DefaultFilenameTemplate,
		standalone,
		"GraphicAudio",
		".m4b",
	)
	if err != nil {
		t.Fatalf("RenderShelfPathWithSuffix custom: %v", err)
	}
	wantCustom := filepath.Join("/lib", "Author_ One", "Space_ 1969 (GraphicAudio)", "Space_ 1969.m4b")
	if gotCustom != wantCustom {
		t.Errorf("custom got  %q\nwant %q", gotCustom, wantCustom)
	}
}
