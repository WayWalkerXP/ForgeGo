package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func makeTestM4B(t *testing.T, dest string, withChapters bool, withCover bool) {
	t.Helper()
	tmpDir := t.TempDir()

	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
	}
	if withChapters {
		metaFile := filepath.Join(tmpDir, "ffmeta.txt")
		ffmeta := `;FFMETADATA1
title=Chapter Test Book
artist=Test Author

[CHAPTER]
TIMEBASE=1/1000
START=0
END=1000
title=Chapter 1

[CHAPTER]
TIMEBASE=1/1000
START=1000
END=2000
title=Chapter 2
`
		if err := os.WriteFile(metaFile, []byte(ffmeta), 0o644); err != nil {
			t.Fatalf("write ffmeta: %v", err)
		}
		args = append(args, "-i", metaFile, "-map_metadata", "1", "-map_chapters", "1")
	}

	args = append(args,
		"-t", "2",
		"-c:a", "aac", "-b:a", "64k",
		"-metadata", "artist=Test Author",
		"-metadata", "album=Chapter Test Book",
		"-f", "ipod",
		dest,
	)

	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg makeTestM4B(%s): %v (%s)", filepath.Base(dest), err, string(out))
	}

	if withCover {
		jpgPath := filepath.Join(tmpDir, "cover.jpg")
		if out, err := exec.Command("ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "color=c=orange:s=64x64:d=1", "-frames:v", "1", jpgPath).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg cover.jpg: %v (%s)", err, string(out))
		}
		jpgBytes, err := os.ReadFile(jpgPath)
		if err != nil {
			t.Fatalf("read cover.jpg: %v", err)
		}
		if err := EmbedCover(context.Background(), dest, jpgBytes, true); err != nil {
			t.Fatalf("EmbedCover: %v", err)
		}
	}
}

func TestInspectMP4ContainerHealth_MatchesFFProbe(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}

	ctx := context.Background()
	cases := []struct {
		name         string
		withChapters bool
		withCover    bool
		folderCover  bool
		wantCover    bool
		wantChapters int
	}{
		{
			name:         "chaptered_with_embedded_cover",
			withChapters: true,
			withCover:    true,
			wantCover:    true,
			wantChapters: 2,
		},
		{
			name:         "unchaptered_with_embedded_cover",
			withChapters: false,
			withCover:    true,
			wantCover:    true,
			wantChapters: 0,
		},
		{
			name:         "chaptered_no_cover",
			withChapters: true,
			withCover:    false,
			wantCover:    false,
			wantChapters: 2,
		},
		{
			name:         "unchaptered_no_cover",
			withChapters: false,
			withCover:    false,
			wantCover:    false,
			wantChapters: 0,
		},
		{
			name:         "unchaptered_folder_cover_jpg",
			withChapters: false,
			withCover:    false,
			folderCover:  true,
			wantCover:    true,
			wantChapters: 0,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bookDir := filepath.Join(t.TempDir(), tc.name)
			if err := os.MkdirAll(bookDir, 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			m4bPath := filepath.Join(bookDir, "book.m4b")
			makeTestM4B(t, m4bPath, tc.withChapters, tc.withCover)
			if tc.folderCover {
				if err := os.WriteFile(filepath.Join(bookDir, "cover.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xD9}, 0o644); err != nil {
					t.Fatalf("write folder cover: %v", err)
				}
			}

			gotCover, gotChapters, ok := InspectMP4ContainerHealth(m4bPath)
			if !ok {
				t.Fatalf("InspectMP4ContainerHealth(%s) returned ok=false", m4bPath)
			}
			if gotCover != tc.wantCover {
				t.Errorf("hasCover = %v, want %v", gotCover, tc.wantCover)
			}
			if gotChapters != tc.wantChapters {
				t.Errorf("chapterCount = %d, want %d", gotChapters, tc.wantChapters)
			}

			// Cross-check against ffprobe for embedded metadata parity.
			probed, err := Probe(ctx, m4bPath)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			wantProbeCover := probed.Artwork != nil || HasFolderCover(bookDir)
			if gotCover != wantProbeCover {
				t.Errorf("InspectMP4ContainerHealth cover=%v differs from ffprobe+folder=%v", gotCover, wantProbeCover)
			}
			if gotChapters != probed.ChapterCount {
				t.Errorf("InspectMP4ContainerHealth chapters=%d differs from ffprobe=%d", gotChapters, probed.ChapterCount)
			}
		})
	}
}
