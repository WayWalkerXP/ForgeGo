package media_test

import (
	"testing"

	"github.com/waywalkerxp/forgego/internal/media"
)

func TestDecideEncoding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		info         media.AudioInfo
		mode         media.EncodeMode
		maxBitrate   int
		wantBitrate  int
		wantChannels int
		wantDeclined bool
		wantRemux    bool
	}{
		{
			name:         "stereo 128k downcode caps at 64k mono",
			info:         media.AudioInfo{BitrateBps: 128000, Channels: 2},
			mode:         media.ModeDowncode,
			maxBitrate:   64,
			wantBitrate:  64,
			wantChannels: 1,
		},
		{
			name:         "stereo 96k downcode halves to 48k mono",
			info:         media.AudioInfo{BitrateBps: 96000, Channels: 2},
			mode:         media.ModeDowncode,
			maxBitrate:   64,
			wantBitrate:  48,
			wantChannels: 1,
		},
		{
			name:         "stereo 48k below floor declined",
			info:         media.AudioInfo{BitrateBps: 48000, Channels: 2},
			mode:         media.ModeDowncode,
			maxBitrate:   64,
			wantDeclined: true,
		},
		{
			name:         "mono 24k below floor declined",
			info:         media.AudioInfo{BitrateBps: 24000, Channels: 1},
			mode:         media.ModeDowncode,
			maxBitrate:   64,
			wantDeclined: true,
		},
		{
			name:         "drama stereo 192k preserves 128k stereo ignoring cap",
			info:         media.AudioInfo{BitrateBps: 192000, Channels: 2},
			mode:         media.ModeDrama,
			maxBitrate:   64,
			wantBitrate:  128,
			wantChannels: 2,
		},
		{
			name:         "remux copies stream",
			info:         media.AudioInfo{BitrateBps: 64000, Channels: 1},
			mode:         media.ModeRemux,
			maxBitrate:   64,
			wantBitrate:  64,
			wantChannels: 1,
			wantRemux:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := media.DecideEncoding(tt.info, tt.mode, tt.maxBitrate)
			if got.Declined != tt.wantDeclined {
				t.Fatalf("Declined = %v, want %v (%s)", got.Declined, tt.wantDeclined, got.Rationale)
			}
			if tt.wantDeclined {
				return
			}
			if got.BitrateKbps != tt.wantBitrate || got.Channels != tt.wantChannels || got.Remux != tt.wantRemux {
				t.Errorf("got (%dk, %dch, remux=%v), want (%dk, %dch, remux=%v)",
					got.BitrateKbps, got.Channels, got.Remux, tt.wantBitrate, tt.wantChannels, tt.wantRemux)
			}
		})
	}
}

func TestDetectDramatic(t *testing.T) {
	t.Parallel()

	if !media.DetectDramatic(media.Metadata{Publisher: "GraphicAudio"}) {
		t.Error("expected GraphicAudio to be detected as dramatic")
	}
	if !media.DetectDramatic(media.Metadata{Title: "Elantris [Full Cast Adaptation]"}) {
		t.Error("expected Full Cast title to be detected as dramatic")
	}
	if media.DetectDramatic(media.Metadata{Author: "Frank Herbert", Title: "Dune"}) {
		t.Error("expected ordinary narration not to match dramatic phrases")
	}
}
