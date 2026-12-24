package identity_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
)

func generateSampleAudio(t *testing.T, dir, filename, codec string, extra ...string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	out := filepath.Join(dir, filename)
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "1",
		"-c:a", codec,
		"-metadata", "title=Sample Book",
		"-metadata", "artist=Sample Author",
	}
	args = append(args, extra...)
	args = append(args, out)
	if output, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generating %s failed: %v (%s)", filename, err, string(output))
	}
	return out
}

func TestForgeID_CrossFormatTagRoundTrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()

	cases := []struct {
		name     string
		filename string
		codec    string
		extra    []string
		rawCheck func(t *testing.T, raw []byte, id string)
	}{
		{
			name:     "m4b iTunes freeform atom",
			filename: "book.m4b",
			codec:    "aac",
			extra:    []string{"-f", "ipod"},
			rawCheck: func(t *testing.T, raw []byte, id string) {
				t.Helper()
				if !bytes.Contains(raw, []byte("com.apple.iTunes")) {
					t.Error("expected M4B to contain com.apple.iTunes mean atom")
				}
				if !bytes.Contains(raw, []byte("FORGE_ID")) || !bytes.Contains(raw, []byte(id)) {
					t.Error("expected M4B to contain FORGE_ID atom and UUID value")
				}
			},
		},
		{
			name:     "mp3 ID3v2 TXXX frame",
			filename: "book.mp3",
			codec:    "libmp3lame",
		},
		{
			name:     "flac Vorbis comment",
			filename: "book.flac",
			codec:    "flac",
		},
		{
			name:     "ogg Vorbis comment",
			filename: "book.ogg",
			codec:    "libvorbis",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := generateSampleAudio(t, dir, tt.filename, tt.codec, tt.extra...)

			// Initially absent.
			existing, err := identity.ReadForgeID(ctx, path)
			if err != nil {
				t.Fatalf("ReadForgeID before stamp: %v", err)
			}
			if existing != "" {
				t.Fatalf("expected empty FORGE_ID initially, got %q", existing)
			}

			// EnsureForgeID creates and stamps a fresh UUIDv7.
			id, created, err := identity.EnsureForgeID(ctx, path, true)
			if err != nil {
				t.Fatalf("EnsureForgeID first call: %v", err)
			}
			if !created || !identity.IsValidForgeID(id) {
				t.Fatalf("EnsureForgeID returned id=%q created=%v", id, created)
			}

			// Reading back returns the exact same ID.
			got, err := identity.ReadForgeID(ctx, path)
			if err != nil {
				t.Fatalf("ReadForgeID after stamp: %v", err)
			}
			if got != id {
				t.Fatalf("ReadForgeID = %q, want %q", got, id)
			}

			// Second EnsureForgeID is idempotent.
			id2, created2, err := identity.EnsureForgeID(ctx, path, true)
			if err != nil {
				t.Fatalf("EnsureForgeID second call: %v", err)
			}
			if created2 || id2 != id {
				t.Fatalf("second EnsureForgeID returned id=%q created=%v, want id=%q created=false", id2, created2, id)
			}

			if tt.rawCheck != nil {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("ReadFile: %v", err)
				}
				tt.rawCheck(t, raw, id)
			}
		})
	}
}
