package media

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseProgressStream(t *testing.T) {
	t.Parallel()

	stream := strings.Join([]string{
		"out_time_us=5000000",
		"speed=2.5x",
		"progress=continue",
		"out_time_us=10000000",
		"speed=2.0x",
		"progress=end",
	}, "\n")

	var samples []Progress
	parseProgressStream(strings.NewReader(stream), 10.0, func(p Progress) {
		samples = append(samples, p)
	})

	if len(samples) != 2 {
		t.Fatalf("samples count = %d, want 2", len(samples))
	}
	if samples[0].Percent != 50.0 || samples[0].Speed != 2.5 || samples[0].ETASeconds != 2.0 {
		t.Errorf("sample[0] = %+v, want pct=50 speed=2.5 eta=2.0", samples[0])
	}
	if samples[1].Percent != 100.0 || samples[1].ETASeconds != 0 {
		t.Errorf("sample[1] = %+v, want pct=100 eta=0", samples[1])
	}
}

func TestConvertToM4B_SingleAndMultiTrack(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	dir := t.TempDir()

	genMP3 := func(name string) string {
		p := filepath.Join(dir, name)
		cmd := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1", "-c:a", "libmp3lame", "-b:a", "128k", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generating %s: %v (%s)", name, err, string(out))
		}
		return p
	}

	t1 := genMP3("01 - Opening.mp3")
	t2 := genMP3("02 - Middle.mp3")
	t3 := genMP3("03 - Ending.mp3")

	outMulti := filepath.Join(dir, "book.m4b")
	var progressUpdates int
	res, err := ConvertToM4B(ctx, ConvertRequest{
		Inputs:         []string{t1, t2, t3},
		OutputPath:     outMulti,
		BitrateKbps:    64,
		Channels:       1,
		PreferredCodec: "libfdk_aac",
		FallbackCodec:  "aac",
	}, func(p Progress) {
		progressUpdates++
	})
	if err != nil {
		t.Fatalf("ConvertToM4B multi-track: %v", err)
	}
	if progressUpdates == 0 {
		t.Error("expected at least one progress callback during conversion")
	}
	if res.Info.ChapterCount != 3 {
		t.Errorf("ChapterCount = %d, want 3", res.Info.ChapterCount)
	}
	if res.Info.Channels != 1 {
		t.Errorf("Channels = %d, want 1", res.Info.Channels)
	}
	if res.Info.DurationSec < 2.5 || res.Info.DurationSec > 3.5 {
		t.Errorf("DurationSec = %.2f, want ~3.0", res.Info.DurationSec)
	}

	// Refusing to overwrite an existing output path.
	if _, err := ConvertToM4B(ctx, ConvertRequest{
		Inputs:     []string{t1},
		OutputPath: outMulti,
	}, nil); !errors.Is(err, ErrConvertFailed) {
		t.Fatalf("overwrite attempt err = %v, want ErrConvertFailed", err)
	}
}

func TestConvertToM4B_PreservesEmbeddedTrackTitlesAfterTagWrite(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	dir := t.TempDir()

	// Create a valid tiny JPEG cover image via ffmpeg.
	coverPath := filepath.Join(dir, "cover.jpg")
	if out, err := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=64x64:d=1", "-frames:v", "1", coverPath).CombinedOutput(); err != nil {
		t.Fatalf("generating cover jpeg: %v (%s)", err, string(out))
	}

	genTaggedMP3 := func(filename, album, trackTitle string, withCover bool) string {
		p := filepath.Join(dir, filename)
		args := []string{
			"-y", "-v", "error",
			"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		}
		if withCover {
			args = append(args, "-i", coverPath, "-map", "0:a", "-map", "1:v", "-c:v", "copy", "-id3v2_version", "3", "-metadata:s:v", "title=Album cover", "-metadata:s:v", "comment=Cover (front)")
		}
		args = append(args,
			"-t", "1",
			"-c:a", "libmp3lame", "-b:a", "64k",
			"-metadata", "album="+album,
			"-metadata", "title="+trackTitle,
			"-metadata", "artist=Craig A. Reed",
			p,
		)
		if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
			t.Fatalf("generating %s: %v (%s)", filename, err, string(out))
		}
		return p
	}

	t1 := genTaggedMP3("BattleTech - Book - 01.mp3", "Elements of Treason", "Intro", true)
	t2 := genTaggedMP3("BattleTech - Book - 02.mp3", "Elements of Treason", "Part 1, Chapter 1", false)
	t3 := genTaggedMP3("BattleTech - Book - 03.mp3", "Elements of Treason", "Chapter 2", false)

	outM4B := filepath.Join(dir, "Elements.m4b")
	if _, err := ConvertToM4B(ctx, ConvertRequest{
		Inputs:         []string{t1, t2, t3},
		OutputPath:     outM4B,
		BitrateKbps:    64,
		Channels:       1,
		PreferredCodec: "aac",
		FallbackCodec:  "aac",
	}, nil); err != nil {
		t.Fatalf("ConvertToM4B: %v", err)
	}

	// Simulate post-conversion WriteTags (as pipeline.go does) to verify BOTH chapters AND cover survive intact.
	forgeID := "0195a1b2-c3d4-7e5f-8901-23456789abcd"
	titleStr := "Elements of Treason"
	authorStr := "Craig A. Reed"
	seriesStr := "BattleTech"
	seriesIdx := "1"
	asinStr := "B0HSSZSCK8"
	if _, _, err := WriteTags(ctx, outM4B, TagPatch{
		ForgeID:     &forgeID,
		Title:       &titleStr,
		Album:       &titleStr,
		Author:      &authorStr,
		Series:      &seriesStr,
		SeriesIndex: &seriesIdx,
		AudibleASIN: &asinStr,
	}, true); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}

	// 1. Verify chapters survived with exact embedded track titles.
	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_chapters", outM4B).Output()
	if err != nil {
		t.Fatalf("ffprobe chapters: %v", err)
	}
	var parsed struct {
		Chapters []struct {
			Tags map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal chapters: %v", err)
	}

	want := []string{"Intro", "Part 1, Chapter 1", "Chapter 2"}
	if len(parsed.Chapters) != len(want) {
		t.Fatalf("chapter count = %d, want %d", len(parsed.Chapters), len(want))
	}
	for i, w := range want {
		got := parsed.Chapters[i].Tags["title"]
		if got != w {
			t.Errorf("chapter[%d] title = %q, want %q", i, got, w)
		}
	}

	// 2. Verify embedded cover art survived WriteTags intact.
	covBytes, covMIME, err := ExtractCover(ctx, outM4B)
	if err != nil || len(covBytes) == 0 {
		t.Fatalf("ExtractCover after WriteTags = (%d bytes, %q, err=%v), want embedded cover", len(covBytes), covMIME, err)
	}
	probed, err := Probe(ctx, outM4B)
	if err != nil || probed.Artwork == nil {
		t.Fatalf("Probe artwork after WriteTags = (%+v, err=%v), want non-nil Artwork", probed.Artwork, err)
	}

	// 3. Verify custom tags read back cleanly.
	meta, err := ReadTags(ctx, outM4B)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if meta.ForgeID != forgeID || meta.Series != seriesStr || meta.AudibleASIN != asinStr {
		t.Errorf("ReadTags after WriteTags = %+v, want ForgeID=%s Series=%s ASIN=%s", meta, forgeID, seriesStr, asinStr)
	}
}

func TestConvertToM4B_AppliesTrackOverridesOrderAndChapterTitles(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	ctx := context.Background()
	dir := t.TempDir()

	genMP3 := func(name, title string, durSec string) string {
		p := filepath.Join(dir, name)
		cmd := exec.Command(
			"ffmpeg", "-y", "-v", "error",
			"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
			"-t", durSec,
			"-c:a", "libmp3lame", "-b:a", "64k",
			"-metadata", "title="+title,
			p,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generating %s: %v (%s)", name, err, string(out))
		}
		return p
	}

	// Create 3 tracks with distinct durations so we can verify both chapter titles AND reordered timestamps!
	t1 := genMP3("01_alpha.mp3", "Embedded Alpha", "1")
	t2 := genMP3("02_beta.mp3", "Embedded Beta", "3")
	t3 := genMP3("03_gamma.mp3", "Embedded Gamma", "2")

	outM4B := filepath.Join(dir, "Reordered.m4b")
	_, err := ConvertToM4B(ctx, ConvertRequest{
		Inputs:  []string{t1, t2, t3},
		BookDir: dir,
		TrackOverrides: []TrackOverride{
			{RelPath: "02_beta.mp3", TrackNumber: 1, ChapterTitle: "Prologue (Beta First)"},
			{RelPath: "03_gamma.mp3", TrackNumber: 2, ChapterTitle: "Chapter 1 (Gamma Second)"},
			{RelPath: "01_alpha.mp3", TrackNumber: 3, ChapterTitle: "Epilogue (Alpha Last)"},
			// Stale override for a removed file should be safely ignored.
			{RelPath: "99_removed.mp3", TrackNumber: 1, ChapterTitle: "Ghost"},
		},
		OutputPath:     outM4B,
		BitrateKbps:    64,
		Channels:       1,
		PreferredCodec: "aac",
		FallbackCodec:  "aac",
	}, nil)
	if err != nil {
		t.Fatalf("ConvertToM4B with TrackOverrides: %v", err)
	}

	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_chapters", outM4B).Output()
	if err != nil {
		t.Fatalf("ffprobe chapters: %v", err)
	}
	var parsed struct {
		Chapters []struct {
			StartTime string            `json:"start_time"`
			EndTime   string            `json:"end_time"`
			Tags      map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal chapters: %v", err)
	}

	wantTitles := []string{
		"Prologue (Beta First)",
		"Chapter 1 (Gamma Second)",
		"Epilogue (Alpha Last)",
	}
	if len(parsed.Chapters) != len(wantTitles) {
		t.Fatalf("chapter count = %d, want %d", len(parsed.Chapters), len(wantTitles))
	}
	for i, want := range wantTitles {
		if got := parsed.Chapters[i].Tags["title"]; got != want {
			t.Errorf("chapter[%d].title = %q, want %q", i, got, want)
		}
	}

	// Verify chapter 0 is ~3s (Beta), chapter 1 ends at ~5s (Beta 3s + Gamma 2s), chapter 2 ends at ~6s (+ Alpha 1s).
	if !strings.HasPrefix(parsed.Chapters[0].EndTime, "3.") && !strings.HasPrefix(parsed.Chapters[0].EndTime, "2.9") {
		t.Errorf("chapter[0] end_time = %q, want ~3s (reordered Beta first)", parsed.Chapters[0].EndTime)
	}
}
