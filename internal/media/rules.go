package media

import (
	"fmt"
	"math"
	"strings"
)

// EncodeMode selects the deterministic encoding rule applied to a source book.
type EncodeMode string

const (
	ModeDowncode EncodeMode = "downcode"
	ModeDrama    EncodeMode = "drama"
	ModeRemux    EncodeMode = "remux"
	ModeAsIs     EncodeMode = "as-is"
)

const (
	minMonoKbps   = 32
	minStereoKbps = 64
	dramaHighKbps = 128
	dramaLowKbps  = 64
)

var validBitrates = []int{32, 48, 64, 96, 128, 256, 384}

var dramaticPhrases = []string{
	"graphicaudio",
	"graphic audio",
	"dramatic audio",
	"audio drama",
	"dramatised",
	"dramatized",
	"full cast",
	"full-cast",
}

// EncodingTarget is the deterministic conversion decision for an audio file.
type EncodingTarget struct {
	BitrateKbps int
	Channels    int
	Remux       bool
	AsIs        bool
	Declined    bool
	Rationale   string
}

// DetectDramatic reports whether book metadata indicates a full-cast or
// dramatised production that should preserve stereo.
func DetectDramatic(meta Metadata) bool {
	fields := []string{meta.Title, meta.Album, meta.Subtitle, meta.Series, meta.Narrator, meta.Publisher, meta.Comment}
	for _, val := range fields {
		lower := strings.ToLower(val)
		for _, phrase := range dramaticPhrases {
			if strings.Contains(lower, phrase) {
				return true
			}
		}
	}
	return false
}

// DecideEncoding applies forge's deterministic bitrate/channel rules.
func DecideEncoding(info AudioInfo, mode EncodeMode, maxBitrateKbps int) EncodingTarget {
	if maxBitrateKbps <= 0 {
		maxBitrateKbps = 64
	}

	switch mode {
	case ModeRemux:
		return EncodingTarget{
			BitrateKbps: info.BitrateKbps(),
			Channels:    info.Channels,
			Remux:       true,
			Rationale:   "remux copies the audio stream unchanged",
		}
	case ModeAsIs:
		return EncodingTarget{
			BitrateKbps: info.BitrateKbps(),
			Channels:    info.Channels,
			AsIs:        true,
			Rationale:   "as-is relocates the file without re-encoding",
		}
	case ModeDrama:
		return decideDrama(info, maxBitrateKbps)
	case ModeDowncode:
		return decideDowncode(info, maxBitrateKbps)
	default:
		return EncodingTarget{
			Declined:  true,
			Rationale: fmt.Sprintf("unsupported encode mode %q", mode),
		}
	}
}

func decideDrama(info AudioInfo, maxBitrateKbps int) EncodingTarget {
	source := info.NormalizedBitrateKbps()
	if info.Channels > 1 {
		chosen := dramaLowKbps
		if source >= dramaHighKbps {
			chosen = dramaHighKbps
		}
		return EncodingTarget{
			BitrateKbps: chosen,
			Channels:    2,
			Rationale:   fmt.Sprintf("dramatised stereo source at %dk -> %dk stereo preserved", source, chosen),
		}
	}

	target := decideDowncode(info, maxBitrateKbps)
	if target.Declined {
		return target
	}
	target.Rationale = fmt.Sprintf("dramatised mono source; %s", target.Rationale)
	return target
}

func decideDowncode(info AudioInfo, maxBitrateKbps int) EncodingTarget {
	source := info.NormalizedBitrateKbps()

	if info.Channels > 1 {
		if source < minStereoKbps {
			return EncodingTarget{
				Declined:  true,
				Rationale: fmt.Sprintf("stereo source is %dk, below %dk floor", source, minStereoKbps),
			}
		}
		if source >= 128 {
			chosen := min(64, maxBitrateKbps)
			return EncodingTarget{
				BitrateKbps: chosen,
				Channels:    1,
				Rationale:   fmt.Sprintf("stereo source at %dk -> %dk mono", source, chosen),
			}
		}
		halved := floorToValidBitrate(max(int(math.Round(float64(source)/2.0)), minMonoKbps))
		chosen := min(halved, maxBitrateKbps)
		return EncodingTarget{
			BitrateKbps: chosen,
			Channels:    1,
			Rationale:   fmt.Sprintf("stereo source at %dk -> %dk mono", source, chosen),
		}
	}

	if source < minMonoKbps {
		return EncodingTarget{
			Declined:  true,
			Rationale: fmt.Sprintf("mono source is %dk, below %dk floor", source, minMonoKbps),
		}
	}
	chosen := min(floorToValidBitrate(source), maxBitrateKbps)
	if chosen < minMonoKbps {
		chosen = minMonoKbps
	}
	return EncodingTarget{
		BitrateKbps: chosen,
		Channels:    1,
		Rationale:   fmt.Sprintf("mono source at %dk -> %dk mono", source, chosen),
	}
}

func floorToValidBitrate(kbps int) int {
	best := validBitrates[0]
	for _, b := range validBitrates {
		if b <= kbps {
			best = b
		}
	}
	return best
}
