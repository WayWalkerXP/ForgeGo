package media

import (
	"context"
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
