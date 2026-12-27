package media

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Progress captures live progress reported by ffmpeg's -progress pipe:1 stream.
type Progress struct {
	SecondsDone  float64
	TotalSeconds float64
	Percent      float64
	Speed        float64
	ETASeconds   float64
}

// ProgressFunc receives live conversion updates.
type ProgressFunc func(Progress)

// TrackOverride specifies a staged 1-based track position and/or chapter title
// for one input file (identified by its path relative to BookDir, or basename).
type TrackOverride struct {
	RelPath      string
	TrackNumber  int
	ChapterTitle string
}

// ConvertRequest describes a single-file or multi-track conversion into an M4B audiobook.
type ConvertRequest struct {
	Inputs           []string
	BookDir          string
	TrackOverrides   []TrackOverride
	OutputPath       string
	BitrateKbps      int
	Channels         int
	PreferredCodec   string
	FallbackCodec    string
	Remux            bool
	ChapterTitles    []string
	TotalDurationSec float64
}

// ConvertResult summarizes a validated M4B conversion output.
type ConvertResult struct {
	OutputPath string
	CodecUsed  string
	Info       AudioInfo
}

// SelectCodec returns preferred if ffmpeg supports it, otherwise fallback.
func SelectCodec(ctx context.Context, preferred, fallback string) (string, error) {
	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return "", err
	}
	if preferred == "" {
		preferred = "libfdk_aac"
	}
	if fallback == "" {
		fallback = "aac"
	}

	cmd := exec.CommandContext(ctx, bin, "-hide_banner", "-encoders")
	out, err := cmd.Output()
	if err != nil {
		return fallback, nil
	}
	if encoderAvailable(string(out), preferred) {
		return preferred, nil
	}
	if encoderAvailable(string(out), fallback) {
		return fallback, nil
	}
	return "", fmt.Errorf("%w: neither %q nor fallback %q encoder is available in ffmpeg", ErrConvertFailed, preferred, fallback)
}

func encoderAvailable(encodersOutput, name string) bool {
	scanner := bufio.NewScanner(strings.NewReader(encodersOutput))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[1] == name {
			return true
		}
	}
	return false
}

// ConvertToM4B converts one audio file or a multi-track sequence of audio files
// into an M4B audiobook, streaming live ffmpeg progress and verifying the output
// with ffprobe before atomically moving it to req.OutputPath.
func ConvertToM4B(ctx context.Context, req ConvertRequest, onProgress ProgressFunc) (ConvertResult, error) {
	if len(req.Inputs) == 0 {
		return ConvertResult{}, fmt.Errorf("%w: at least one input file is required", ErrConvertFailed)
	}
	if strings.TrimSpace(req.OutputPath) == "" {
		return ConvertResult{}, fmt.Errorf("%w: output path is required", ErrConvertFailed)
	}

	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return ConvertResult{}, err
	}

	if _, err := os.Stat(req.OutputPath); err == nil {
		return ConvertResult{}, fmt.Errorf("%w: refusing to overwrite existing output %q", ErrConvertFailed, req.OutputPath)
	}

	if err := os.MkdirAll(filepath.Dir(req.OutputPath), 0o755); err != nil {
		return ConvertResult{}, fmt.Errorf("creating output directory: %w", err)
	}

	// Reorder inputs and map explicit chapter titles using staged TrackOverrides before
	// probing durations, writing concat list, and emitting FFmpeg chapter metadata.
	inputs, explicitTitles := applyTrackOverrides(req.Inputs, req.BookDir, req.ChapterTitles, req.TrackOverrides)

	// Probe inputs for total duration, artwork presence, primary codec, and chapter titles/boundaries.
	totalDur := req.TotalDurationSec
	trackDurations := make([]float64, 0, len(inputs))
	probedInfos := make([]AudioInfo, 0, len(inputs))
	var (
		primaryInfo  AudioInfo
		artworkInput string
	)
	for i, in := range inputs {
		info, err := Probe(ctx, in)
		if err != nil {
			return ConvertResult{}, fmt.Errorf("probing conversion input %q: %w", in, err)
		}
		if i == 0 {
			primaryInfo = info
		}
		if artworkInput == "" && info.Artwork != nil {
			artworkInput = in
		}
		probedInfos = append(probedInfos, info)
		trackDurations = append(trackDurations, info.DurationSec)
	}
	if totalDur <= 0 {
		for _, d := range trackDurations {
			totalDur += d
		}
	}

	streamCopy := req.Remux && strings.EqualFold(primaryInfo.Codec, "aac")
	codecUsed := "copy"
	if !streamCopy {
		codecUsed, err = SelectCodec(ctx, req.PreferredCodec, req.FallbackCodec)
		if err != nil {
			return ConvertResult{}, err
		}
	}

	// Stage output beside destination with a .tmp stem so scans ignore it.
	tmpPath := tempM4BPath(req.OutputPath)
	_ = os.Remove(tmpPath)
	cleanupTmp := func() { _ = os.Remove(tmpPath) }

	// Optional temp helper files for multi-track concatenation + chapters.
	var helperFiles []string
	defer func() {
		for _, f := range helperFiles {
			_ = os.Remove(f)
		}
	}()

	args := []string{
		"-hide_banner",
		"-y",
		"-nostats",
		"-progress", "pipe:1",
	}

	if len(inputs) == 1 {
		args = append(args, "-i", inputs[0], "-map", "0:a:0", "-map_chapters", "0")
		if artworkInput != "" {
			args = append(args, "-map", "0:v:0", "-c:v", "copy", "-disposition:v", "attached_pic")
		} else {
			args = append(args, "-vn")
		}
	} else {
		listPath, err := writeConcatList(inputs)
		if err != nil {
			return ConvertResult{}, err
		}
		helperFiles = append(helperFiles, listPath)

		chapterTitles := ResolveChapterTitles(inputs, explicitTitles, probedInfos)
		metaPath, err := writeChaptersMetadata(inputs, trackDurations, chapterTitles)
		if err != nil {
			return ConvertResult{}, err
		}
		helperFiles = append(helperFiles, metaPath)

		args = append(args,
			"-f", "concat", "-safe", "0", "-i", listPath,
			"-i", metaPath,
		)
		if artworkInput != "" {
			args = append(args,
				"-i", artworkInput,
				"-map", "0:a:0",
				"-map", "2:v:0",
				"-c:v", "copy",
				"-disposition:v", "attached_pic",
			)
		} else {
			args = append(args, "-map", "0:a:0", "-vn")
		}
		args = append(args, "-map_metadata", "1", "-map_chapters", "1")
	}

	if streamCopy {
		args = append(args, "-c:a", "copy")
	} else {
		bitrate := req.BitrateKbps
		if bitrate <= 0 {
			if req.Remux && primaryInfo.BitrateKbps() > 0 {
				bitrate = primaryInfo.BitrateKbps()
			} else {
				bitrate = 64
			}
		}
		channels := req.Channels
		if channels <= 0 {
			if req.Remux && primaryInfo.Channels > 0 {
				channels = primaryInfo.Channels
			} else {
				channels = 1
			}
		}
		args = append(args,
			"-c:a", codecUsed,
			"-b:a", fmt.Sprintf("%dk", bitrate),
			"-ac", strconv.Itoa(channels),
		)
	}

	args = append(args,
		"-movflags", "+faststart",
		"-f", "ipod",
		tmpPath,
	)

	if err := runFFmpegWithProgress(ctx, bin, args, totalDur, onProgress); err != nil {
		cleanupTmp()
		return ConvertResult{}, err
	}

	// Validate converted file via ffprobe before promoting.
	outInfo, err := Probe(ctx, tmpPath)
	if err != nil {
		cleanupTmp()
		return ConvertResult{}, fmt.Errorf("%w: output validation failed: %w", ErrConvertFailed, err)
	}
	if outInfo.SizeBytes <= 0 {
		cleanupTmp()
		return ConvertResult{}, fmt.Errorf("%w: output file is empty", ErrConvertFailed)
	}
	if totalDur > 0 && math.Abs(outInfo.DurationSec-totalDur) > max(2.0, totalDur*0.05) {
		cleanupTmp()
		return ConvertResult{}, fmt.Errorf(
			"%w: output duration %.2fs diverged from expected %.2fs",
			ErrConvertFailed,
			outInfo.DurationSec,
			totalDur,
		)
	}

	if err := promoteExclusive(tmpPath, req.OutputPath); err != nil {
		cleanupTmp()
		return ConvertResult{}, fmt.Errorf("promoting output %q: %w", req.OutputPath, err)
	}

	outInfo.Path = req.OutputPath
	return ConvertResult{
		OutputPath: req.OutputPath,
		CodecUsed:  codecUsed,
		Info:       outInfo,
	}, nil
}

func runFFmpegWithProgress(ctx context.Context, bin string, args []string, totalSec float64, onProgress ProgressFunc) error {
	cmd := exec.CommandContext(ctx, bin, args...)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("%w: opening stdout pipe: %w", ErrConvertFailed, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("%w: opening stderr pipe: %w", ErrConvertFailed, err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: starting ffmpeg: %w", ErrConvertFailed, err)
	}

	// Drain stderr concurrently so ffmpeg never blocks on a full pipe buffer.
	var (
		stderrBuf bytes.Buffer
		stderrWG  sync.WaitGroup
	)
	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		_, _ = io.Copy(&stderrBuf, stderrPipe)
	}()

	parseProgressStream(stdoutPipe, totalSec, onProgress)
	stderrWG.Wait()

	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return fmt.Errorf("%w: %w (%s)", ErrConvertFailed, err, msg)
	}
	return nil
}

// parseProgressStream reads ffmpeg -progress key=value blocks and invokes onProgress.
func parseProgressStream(r io.Reader, totalSec float64, onProgress ProgressFunc) {
	scanner := bufio.NewScanner(r)
	fields := make(map[string]string)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		fields[key] = val

		if key != "progress" {
			continue
		}
		if onProgress != nil {
			onProgress(buildProgressSample(fields, totalSec, val == "end"))
		}
		clear(fields)
	}
}

func buildProgressSample(fields map[string]string, totalSec float64, finished bool) Progress {
	var secDone float64
	if raw := fields["out_time_us"]; raw != "" && raw != "N/A" {
		if us, err := strconv.ParseFloat(raw, 64); err == nil && us >= 0 {
			secDone = us / 1_000_000.0
		}
	} else if raw := fields["out_time_ms"]; raw != "" && raw != "N/A" {
		// Note: ffmpeg historically emits microseconds in out_time_ms too.
		if us, err := strconv.ParseFloat(raw, 64); err == nil && us >= 0 {
			secDone = us / 1_000_000.0
		}
	}

	var speed float64
	if raw := strings.TrimSuffix(fields["speed"], "x"); raw != "" && raw != "N/A" {
		if s, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && s > 0 {
			speed = s
		}
	}

	if finished && totalSec > 0 {
		secDone = totalSec
	}

	var pct float64
	if totalSec > 0 {
		pct = min(100.0, max(0.0, (secDone/totalSec)*100.0))
	} else if finished {
		pct = 100.0
	}

	var eta float64
	if !finished && speed > 0 && totalSec > secDone {
		eta = (totalSec - secDone) / speed
	}

	return Progress{
		SecondsDone:  secDone,
		TotalSeconds: totalSec,
		Percent:      pct,
		Speed:        speed,
		ETASeconds:   eta,
	}
}

func tempM4BPath(finalPath string) string {
	ext := filepath.Ext(finalPath)
	stem := strings.TrimSuffix(filepath.Base(finalPath), ext)
	return filepath.Join(filepath.Dir(finalPath), stem+".tmp"+ext)
}

func promoteExclusive(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		_ = os.Remove(src)
		return nil
	} else if os.IsExist(err) {
		return fmt.Errorf("destination %q already exists", dst)
	}

	// Cross-device fallback with O_EXCL so we never overwrite an existing file.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	_ = os.Remove(src)
	return nil
}

func writeConcatList(inputs []string) (string, error) {
	f, err := os.CreateTemp("", "forge-concat-*.txt")
	if err != nil {
		return "", fmt.Errorf("creating concat list: %w", err)
	}
	defer f.Close()

	for _, in := range inputs {
		abs, err := filepath.Abs(in)
		if err != nil {
			abs = in
		}
		escaped := strings.ReplaceAll(abs, "'", `'\''`)
		if _, err := fmt.Fprintf(f, "file '%s'\n", escaped); err != nil {
			_ = os.Remove(f.Name())
			return "", fmt.Errorf("writing concat list: %w", err)
		}
	}
	return f.Name(), nil
}

// applyTrackOverrides reconciles staged TrackOverrides against inputs (which are
// already ordered in natural filename order), reordering inputs by TrackNumber and
// applying any non-empty overridden chapter titles. Stale overrides not matching
// any current input are ignored, and new inputs without overrides retain their
// natural position.
func applyTrackOverrides(inputs []string, bookDir string, explicitTitles []string, overrides []TrackOverride) ([]string, []string) {
	if len(inputs) <= 1 || len(overrides) == 0 {
		return inputs, explicitTitles
	}

	ovByRel := make(map[string]TrackOverride, len(overrides))
	for _, ov := range overrides {
		key := filepath.ToSlash(strings.TrimSpace(ov.RelPath))
		if key != "" {
			ovByRel[key] = ov
		}
	}
	if len(ovByRel) == 0 {
		return inputs, explicitTitles
	}

	type entry struct {
		path      string
		origIndex int
		sortKey   int
		title     string
	}
	entries := make([]entry, len(inputs))
	for i, in := range inputs {
		rel := filepath.Base(in)
		if strings.TrimSpace(bookDir) != "" {
			if r, err := filepath.Rel(bookDir, in); err == nil && r != "." && !strings.HasPrefix(r, "..") {
				rel = filepath.ToSlash(r)
			}
		}
		title := ""
		if i < len(explicitTitles) {
			title = strings.TrimSpace(explicitTitles[i])
		}
		sortKey := i + 1
		if ov, ok := ovByRel[rel]; ok {
			if ov.TrackNumber >= 1 {
				sortKey = ov.TrackNumber
			}
			if t := strings.TrimSpace(ov.ChapterTitle); t != "" {
				title = t
			}
		} else if ov, ok := ovByRel[filepath.Base(in)]; ok {
			if ov.TrackNumber >= 1 {
				sortKey = ov.TrackNumber
			}
			if t := strings.TrimSpace(ov.ChapterTitle); t != "" {
				title = t
			}
		}
		entries[i] = entry{
			path:      in,
			origIndex: i,
			sortKey:   sortKey,
			title:     title,
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].sortKey != entries[j].sortKey {
			return entries[i].sortKey < entries[j].sortKey
		}
		return entries[i].origIndex < entries[j].origIndex
	})

	orderedInputs := make([]string, len(entries))
	orderedTitles := make([]string, len(entries))
	for i, e := range entries {
		orderedInputs[i] = e.path
		orderedTitles[i] = e.title
	}
	return orderedInputs, orderedTitles
}

// ResolveChapterTitles selects the best chapter title for each input track:
//  1. Explicit caller-supplied title if non-empty
//  2. Embedded per-track "title" tag (e.g. "Intro", "Part 1, Chapter 1", "Chapter 2"),
//     unless every track carries the exact same generic title matching the album name
//  3. Filename stem fallback (and finally "Chapter N")
func ResolveChapterTitles(inputs []string, explicit []string, probed []AudioInfo) []string {
	distinctTags := make(map[string]struct{})
	anyDiffersFromAlbum := false
	for _, info := range probed {
		t := strings.TrimSpace(info.Tags["title"])
		if t == "" {
			continue
		}
		distinctTags[strings.ToLower(t)] = struct{}{}
		alb := strings.TrimSpace(info.Tags["album"])
		if alb == "" || !strings.EqualFold(t, alb) {
			anyDiffersFromAlbum = true
		}
	}
	useEmbeddedTitles := len(distinctTags) > 1 || anyDiffersFromAlbum

	titles := make([]string, len(inputs))
	for i, in := range inputs {
		if i < len(explicit) && strings.TrimSpace(explicit[i]) != "" {
			titles[i] = strings.TrimSpace(explicit[i])
			continue
		}
		if useEmbeddedTitles && i < len(probed) {
			if t := strings.TrimSpace(probed[i].Tags["title"]); t != "" {
				titles[i] = t
				continue
			}
		}
		ext := filepath.Ext(in)
		stem := strings.TrimSpace(strings.TrimSuffix(filepath.Base(in), ext))
		if stem != "" {
			titles[i] = stem
		} else {
			titles[i] = fmt.Sprintf("Chapter %d", i+1)
		}
	}
	return titles
}

func writeChaptersMetadata(inputs []string, durations []float64, titles []string) (string, error) {
	f, err := os.CreateTemp("", "forge-chapters-*.ffmeta")
	if err != nil {
		return "", fmt.Errorf("creating chapter metadata file: %w", err)
	}
	defer f.Close()

	var b strings.Builder
	b.WriteString(";FFMETADATA1\n")

	var startMs int64
	for i, dur := range durations {
		durMs := int64(math.Round(dur * 1000.0))
		if durMs <= 0 {
			durMs = 1
		}
		endMs := startMs + durMs

		title := fmt.Sprintf("Chapter %d", i+1)
		if i < len(titles) && strings.TrimSpace(titles[i]) != "" {
			title = strings.TrimSpace(titles[i])
		} else if i < len(inputs) {
			ext := filepath.Ext(inputs[i])
			stem := strings.TrimSpace(strings.TrimSuffix(filepath.Base(inputs[i]), ext))
			if stem != "" {
				title = stem
			}
		}

		fmt.Fprintf(&b, "\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n",
			startMs, endMs, escapeFFMetadata(title))
		startMs = endMs
	}

	if _, err := f.WriteString(b.String()); err != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("writing chapter metadata: %w", err)
	}
	return f.Name(), nil
}

func escapeFFMetadata(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`,
		`=`, `\=`,
		`;`, `\;`,
		`#`, `\#`,
		"\n", `\n`,
	)
	return r.Replace(s)
}
