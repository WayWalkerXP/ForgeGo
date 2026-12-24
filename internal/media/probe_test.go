package media_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/media"
)

func makeTestAudio(t *testing.T, dir, name, codec string, seconds string, channels string, extra ...string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	out := filepath.Join(dir, name)
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=" + channels,
		"-t", seconds,
		"-c:a", codec,
	}
	args = append(args, extra...)
	args = append(args, out)
	if output, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg making %s: %v (%s)", name, err, string(output))
	}
	return out
}

func TestProbe_ValidAndInvalid(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	mp3Path := makeTestAudio(t, dir, "sample.mp3", "libmp3lame", "2", "stereo", "-b:a", "128k", "-metadata", "title=Dune")
	info, err := media.Probe(ctx, mp3Path)
	if err != nil {
		t.Fatalf("Probe valid mp3: %v", err)
	}
	if info.Channels != 2 {
		t.Errorf("Channels = %d, want 2", info.Channels)
	}
	if info.DurationSec < 1.5 || info.DurationSec > 2.5 {
		t.Errorf("DurationSec = %.2f, want ~2.0", info.DurationSec)
	}
	if info.BitrateKbps() <= 0 || info.SizeBytes <= 0 {
		t.Errorf("expected positive bitrate and size, got bitrate=%d size=%d", info.BitrateKbps(), info.SizeBytes)
	}
	if info.Tags["title"] != "Dune" {
		t.Errorf("Tags[title] = %q, want Dune", info.Tags["title"])
	}

	badPath := filepath.Join(dir, "not-audio.mp3")
	if err := os.WriteFile(badPath, []byte("not audio bytes"), 0o644); err != nil {
		t.Fatalf("write bad file: %v", err)
	}
	if _, err := media.Probe(ctx, badPath); !errors.Is(err, media.ErrProbeFailed) {
		t.Fatalf("Probe invalid err = %v, want ErrProbeFailed", err)
	}
}
