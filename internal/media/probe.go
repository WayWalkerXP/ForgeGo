// Package media wraps ffprobe metadata extraction, ffmpeg M4B conversion with
// live progress parsing, deterministic encoding rules, and safe cross-format
// audio tag reading and writing.
package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	// ErrToolNotFound is returned when ffmpeg or ffprobe is not available on PATH.
	ErrToolNotFound = errors.New("required external tool not found")
	// ErrProbeFailed is returned when ffprobe cannot inspect an audio file.
	ErrProbeFailed = errors.New("ffprobe failed")
	// ErrConvertFailed is returned when ffmpeg conversion fails or produces invalid output.
	ErrConvertFailed = errors.New("ffmpeg conversion failed")
)

// ArtworkStream describes an embedded cover image stream reported by ffprobe.
type ArtworkStream struct {
	Index        int
	Codec        string
	IsFrontCover bool
}

// AudioInfo holds factual container and audio stream metadata from ffprobe.
type AudioInfo struct {
	Path         string
	BitrateBps   int64
	Channels     int
	Codec        string
	DurationSec  float64
	ChapterCount int
	SizeBytes    int64
	FormatName   string
	SampleRate   int
	Tags         map[string]string
	Artwork      *ArtworkStream
}

// BitrateKbps returns the rounded bitrate in kbps.
func (a AudioInfo) BitrateKbps() int {
	return int(math.Round(float64(a.BitrateBps) / 1000.0))
}

// NormalizedBitrateKbps buckets bitrate to the nearest 8 kbps for reproducible encoding rules.
func (a AudioInfo) NormalizedBitrateKbps() int {
	return int(math.Round(float64(a.BitrateKbps())/8.0)) * 8
}

// IsMono reports whether the primary audio stream is single-channel.
func (a AudioInfo) IsMono() bool {
	return a.Channels == 1
}

// EstimatedOutputBytes estimates output file size in bytes for a target bitrate.
func (a AudioInfo) EstimatedOutputBytes(targetBitrateKbps int) int64 {
	if targetBitrateKbps <= 0 || a.DurationSec <= 0 {
		return 0
	}
	return int64(a.DurationSec * float64(targetBitrateKbps) * 1000.0 / 8.0)
}

// RequireBinary checks that name exists on PATH.
func RequireBinary(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%w: %s (install ffmpeg and ensure it is on PATH)", ErrToolNotFound, name)
	}
	return p, nil
}

type ffprobeResponse struct {
	Format struct {
		FormatName string            `json:"format_name"`
		Duration   string            `json:"duration"`
		Size       string            `json:"size"`
		BitRate    string            `json:"bit_rate"`
		Tags       map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		Index       int               `json:"index"`
		CodecType   string            `json:"codec_type"`
		CodecName   string            `json:"codec_name"`
		Channels    int               `json:"channels"`
		SampleRate  string            `json:"sample_rate"`
		BitRate     string            `json:"bit_rate"`
		Duration    string            `json:"duration"`
		Tags        map[string]string `json:"tags"`
		Disposition map[string]int    `json:"disposition"`
	} `json:"streams"`
	Chapters []json.RawMessage `json:"chapters"`
}

// Probe inspects path using ffprobe and returns factual AudioInfo.
func Probe(ctx context.Context, path string) (AudioInfo, error) {
	bin, err := RequireBinary("ffprobe")
	if err != nil {
		return AudioInfo{}, err
	}

	cmd := exec.CommandContext(
		ctx,
		bin,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
		path,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return AudioInfo{}, fmt.Errorf("%w: %s: %s", ErrProbeFailed, filepath.Base(path), msg)
	}

	var parsed ffprobeResponse
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return AudioInfo{}, fmt.Errorf("%w: invalid JSON for %s: %w", ErrProbeFailed, filepath.Base(path), err)
	}

	audioIdx := -1
	var artwork *ArtworkStream
	for i, st := range parsed.Streams {
		if st.CodecType == "audio" && audioIdx == -1 {
			audioIdx = i
		}
		if st.CodecType == "video" && isImageCodec(st.CodecName) {
			isFront := st.Disposition["attached_pic"] == 1
			if artwork == nil || (isFront && !artwork.IsFrontCover) {
				artwork = &ArtworkStream{
					Index:        st.Index,
					Codec:        st.CodecName,
					IsFrontCover: isFront,
				}
			}
		}
	}
	if audioIdx == -1 {
		return AudioInfo{}, fmt.Errorf("%w: %s contains no audio stream", ErrProbeFailed, filepath.Base(path))
	}

	st := parsed.Streams[audioIdx]
	duration := firstPositiveFloat(st.Duration, parsed.Format.Duration)
	if duration <= 0 {
		return AudioInfo{}, fmt.Errorf("%w: could not determine duration of %s", ErrProbeFailed, filepath.Base(path))
	}
	if st.Channels <= 0 {
		return AudioInfo{}, fmt.Errorf("%w: could not determine channel count of %s", ErrProbeFailed, filepath.Base(path))
	}

	sizeBytes := firstPositiveInt64(parsed.Format.Size)
	if sizeBytes <= 0 {
		if fi, statErr := os.Stat(path); statErr == nil {
			sizeBytes = fi.Size()
		}
	}

	bitrate := firstPositiveInt64(st.BitRate, parsed.Format.BitRate)
	if bitrate <= 0 && sizeBytes > 0 && duration > 0 {
		bitrate = int64(float64(sizeBytes) * 8.0 / duration)
	}
	if bitrate <= 0 {
		return AudioInfo{}, fmt.Errorf("%w: could not determine bitrate of %s", ErrProbeFailed, filepath.Base(path))
	}

	sampleRate := int(firstPositiveInt64(st.SampleRate))

	tags := make(map[string]string)
	for k, v := range st.Tags {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			tags[strings.ToLower(k)] = trimmed
		}
	}
	for k, v := range parsed.Format.Tags {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			tags[strings.ToLower(k)] = trimmed
		}
	}

	return AudioInfo{
		Path:         path,
		BitrateBps:   bitrate,
		Channels:     st.Channels,
		Codec:        st.CodecName,
		DurationSec:  duration,
		ChapterCount: len(parsed.Chapters),
		SizeBytes:    sizeBytes,
		FormatName:   parsed.Format.FormatName,
		SampleRate:   sampleRate,
		Tags:         tags,
		Artwork:      artwork,
	}, nil
}

func isImageCodec(codec string) bool {
	switch strings.ToLower(codec) {
	case "mjpeg", "png", "bmp", "webp":
		return true
	default:
		return false
	}
}

func firstPositiveInt64(values ...string) int64 {
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func firstPositiveFloat(values ...string) float64 {
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 0 {
			return f
		}
	}
	return 0
}
