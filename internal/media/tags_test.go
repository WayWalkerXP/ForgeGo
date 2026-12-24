package media_test

import (
	"context"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
	"github.com/waywalkerxp/forgego/internal/media"
)

func TestTags_ReadWriteAndClearAcrossFormats(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	formats := []struct {
		name  string
		file  string
		codec string
		extra []string
	}{
		{name: "m4b", file: "tags.m4b", codec: "aac", extra: []string{"-f", "ipod"}},
		{name: "mp3", file: "tags.mp3", codec: "libmp3lame"},
		{name: "flac", file: "tags.flac", codec: "flac"},
		{name: "ogg", file: "tags.ogg", codec: "libvorbis"},
	}

	strPtr := func(s string) *string { return &s }

	for _, tt := range formats {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := makeTestAudio(t, dir, tt.file, tt.codec, "1", "mono", tt.extra...)
			forgeID, err := identity.NewForgeID()
			if err != nil {
				t.Fatalf("NewForgeID: %v", err)
			}

			year := 1965
			before, after, err := media.WriteTags(ctx, path, media.TagPatch{
				ForgeID:     strPtr(forgeID),
				Author:      strPtr("Frank Herbert"),
				Title:       strPtr("Dune"),
				Album:       strPtr("Dune"),
				Series:      strPtr("Dune Chronicles"),
				SeriesIndex: strPtr("01"),
				Narrator:    strPtr("Scott Brick"),
				Year:        &year,
				AudibleASIN: strPtr("B002V1OF70"),
			}, true)
			if err != nil {
				t.Fatalf("WriteTags: %v", err)
			}
			if before.ForgeID != "" {
				t.Errorf("expected empty before.ForgeID, got %q", before.ForgeID)
			}
			if after.ForgeID != forgeID || after.Author != "Frank Herbert" || after.Series != "Dune Chronicles" || after.SeriesIndex != "01" || after.AudibleASIN != "B002V1OF70" {
				t.Fatalf("unexpected after tags: %+v", after)
			}
			if after.Year == nil || *after.Year != 1965 {
				t.Fatalf("after.Year = %v, want 1965", after.Year)
			}

			// Clear series and revert title to confirm clearing works cleanly.
			empty := ""
			_, cleared, err := media.WriteTags(ctx, path, media.TagPatch{
				Series:      &empty,
				SeriesIndex: &empty,
			}, true)
			if err != nil {
				t.Fatalf("WriteTags clear: %v", err)
			}
			if cleared.Series != "" || cleared.SeriesIndex != "" {
				t.Errorf("expected cleared series fields, got series=%q idx=%q", cleared.Series, cleared.SeriesIndex)
			}
			if cleared.ForgeID != forgeID {
				t.Errorf("expected FORGE_ID preserved after clearing other fields, got %q", cleared.ForgeID)
			}
		})
	}
}
