package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Sorrow446/go-mp4tag"
	"github.com/bogem/id3v2/v2"
	"github.com/go-flac/flacvorbis/v2"
	"github.com/go-flac/go-flac/v2"
)

// ReadForgeID reads the immutable FORGE_ID tag from an audio container.
// Returns ("", nil) when the tag is not present.
func ReadForgeID(ctx context.Context, path string) (string, error) {
	switch containerKind(path) {
	case "mp4":
		return readMP4ForgeID(ctx, path)
	case "mp3":
		return readMP3ForgeID(path)
	case "flac":
		return readFLACForgeID(path)
	case "ogg":
		return readOGGForgeID(ctx, path)
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedFormat, filepath.Ext(path))
	}
}

// WriteForgeID writes a validated FORGE_ID directly into the media container's
// native custom tag:
//   - M4B/MP4: ----:com.apple.iTunes:FORGE_ID
//   - MP3:     TXXX:FORGE_ID
//   - FLAC/OGG: FORGE_ID Vorbis comment
func WriteForgeID(ctx context.Context, path string, forgeID string, safe bool) error {
	parsed, err := ParseForgeID(forgeID)
	if err != nil {
		return err
	}
	canonical := parsed.String()

	switch containerKind(path) {
	case "mp4":
		return SafeModifyFile(
			path,
			safe,
			func(target string) error { return writeMP4ForgeID(target, canonical) },
			func(target string) error {
				got, err := readMP4ForgeID(ctx, target)
				if err != nil {
					return err
				}
				if got != canonical {
					return fmt.Errorf("FORGE_ID verification mismatch: got %q, want %q", got, canonical)
				}
				return nil
			},
		)
	case "mp3":
		return SafeModifyFile(
			path,
			safe,
			func(target string) error { return writeMP3ForgeID(target, canonical) },
			func(target string) error {
				got, err := readMP3ForgeID(target)
				if err != nil {
					return err
				}
				if got != canonical {
					return fmt.Errorf("FORGE_ID verification mismatch: got %q, want %q", got, canonical)
				}
				return nil
			},
		)
	case "flac":
		return SafeModifyFile(
			path,
			safe,
			func(target string) error { return writeFLACForgeID(target, canonical) },
			func(target string) error {
				got, err := readFLACForgeID(target)
				if err != nil {
					return err
				}
				if got != canonical {
					return fmt.Errorf("FORGE_ID verification mismatch: got %q, want %q", got, canonical)
				}
				return nil
			},
		)
	case "ogg":
		return writeOGGForgeID(ctx, path, canonical)
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedFormat, filepath.Ext(path))
	}
}

// EnsureForgeID returns the existing FORGE_ID stamped on path, or generates and
// writes a fresh UUIDv7 if none is present.
func EnsureForgeID(ctx context.Context, path string, safe bool) (forgeID string, created bool, err error) {
	existing, err := ReadForgeID(ctx, path)
	if err != nil {
		return "", false, err
	}
	if existing != "" {
		if _, parseErr := ParseForgeID(existing); parseErr == nil {
			return existing, false, nil
		}
	}

	id, err := NewForgeID()
	if err != nil {
		return "", false, err
	}
	if err := WriteForgeID(ctx, path, id, safe); err != nil {
		return "", false, err
	}
	return id, true, nil
}

func containerKind(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m4b", ".m4a", ".mp4":
		return "mp4"
	case ".mp3":
		return "mp3"
	case ".flac":
		return "flac"
	case ".ogg", ".oga", ".opus":
		return "ogg"
	default:
		return ""
	}
}

func readMP4ForgeID(ctx context.Context, path string) (string, error) {
	if id, ffErr := readOGGForgeID(ctx, path); ffErr == nil && id != "" {
		return id, nil
	}
	f, err := mp4tag.Open(path)
	if err == nil {
		defer f.Close()
		f.UpperCustom(true)

		tags, readErr := f.Read()
		if readErr == nil {
			if tags == nil {
				return "", nil
			}
			if val, ok := tags.Custom[ForgeIDTagName]; ok {
				return strings.TrimSpace(val), nil
			}
			for k, v := range tags.Custom {
				if strings.EqualFold(k, ForgeIDTagName) {
					return strings.TrimSpace(v), nil
				}
			}
			return "", nil
		}
		err = fmt.Errorf("reading MP4 tags %q: %w", path, readErr)
	} else {
		err = fmt.Errorf("opening MP4 %q: %w", path, err)
	}
	if id, ffErr := readOGGForgeID(ctx, path); ffErr == nil {
		return id, nil
	}
	return "", err
}

func writeMP4ForgeID(path, forgeID string) error {
	f, err := mp4tag.Open(path)
	if err != nil {
		return fmt.Errorf("opening MP4 %q: %w", path, err)
	}
	defer f.Close()
	f.UpperCustom(true)

	err = f.Write(&mp4tag.MP4Tags{
		Custom: map[string]string{
			ForgeIDTagName: forgeID,
		},
	}, nil)
	if err != nil {
		return fmt.Errorf("writing MP4 FORGE_ID to %q: %w", path, err)
	}
	return nil
}

func readMP3ForgeID(path string) (string, error) {
	tag, err := id3v2.Open(path, id3v2.Options{Parse: true})
	if err != nil {
		return "", fmt.Errorf("opening MP3 %q: %w", path, err)
	}
	defer tag.Close()

	for _, frame := range tag.GetFrames(tag.CommonID("User defined text information frame")) {
		udtf, ok := frame.(id3v2.UserDefinedTextFrame)
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(udtf.Description), ForgeIDTagName) {
			return strings.TrimSpace(udtf.Value), nil
		}
	}
	return "", nil
}

func writeMP3ForgeID(path, forgeID string) error {
	tag, err := id3v2.Open(path, id3v2.Options{Parse: true})
	if err != nil {
		return fmt.Errorf("opening MP3 %q: %w", path, err)
	}
	defer tag.Close()

	// Preserve existing TXXX frames other than FORGE_ID.
	txxxID := tag.CommonID("User defined text information frame")
	existing := tag.GetFrames(txxxID)
	tag.DeleteFrames(txxxID)

	for _, frame := range existing {
		udtf, ok := frame.(id3v2.UserDefinedTextFrame)
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(udtf.Description), ForgeIDTagName) {
			continue
		}
		tag.AddUserDefinedTextFrame(udtf)
	}

	tag.AddUserDefinedTextFrame(id3v2.UserDefinedTextFrame{
		Encoding:    id3v2.EncodingUTF8,
		Description: ForgeIDTagName,
		Value:       forgeID,
	})

	if err := tag.Save(); err != nil {
		return fmt.Errorf("saving MP3 FORGE_ID to %q: %w", path, err)
	}
	return nil
}

func readFLACForgeID(path string) (string, error) {
	f, err := flac.ParseFile(path)
	if err != nil {
		return "", fmt.Errorf("parsing FLAC %q: %w", path, err)
	}
	for _, meta := range f.Meta {
		if meta.Type != flac.VorbisComment {
			continue
		}
		cmt, err := flacvorbis.ParseFromMetaDataBlock(*meta)
		if err != nil {
			return "", fmt.Errorf("parsing FLAC vorbis comments %q: %w", path, err)
		}
		vals, err := cmt.Get(ForgeIDTagName)
		if err != nil {
			return "", fmt.Errorf("reading FLAC FORGE_ID %q: %w", path, err)
		}
		for _, v := range vals {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed, nil
			}
		}
	}
	return "", nil
}

func writeFLACForgeID(path, forgeID string) error {
	f, err := flac.ParseFile(path)
	if err != nil {
		return fmt.Errorf("parsing FLAC %q: %w", path, err)
	}

	var (
		cmt *flacvorbis.MetaDataBlockVorbisComment
		idx = -1
	)
	for i, meta := range f.Meta {
		if meta.Type == flac.VorbisComment {
			parsed, err := flacvorbis.ParseFromMetaDataBlock(*meta)
			if err != nil {
				return fmt.Errorf("parsing FLAC vorbis comments %q: %w", path, err)
			}
			cmt = parsed
			idx = i
			break
		}
	}
	if cmt == nil {
		cmt = flacvorbis.New()
	}

	// Remove any existing FORGE_ID comments (case-insensitive) before adding the canonical value.
	filtered := make([]string, 0, len(cmt.Comments)+1)
	for _, entry := range cmt.Comments {
		k, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), ForgeIDTagName) {
			continue
		}
		filtered = append(filtered, entry)
	}
	cmt.Comments = filtered
	if err := cmt.Add(ForgeIDTagName, forgeID); err != nil {
		return fmt.Errorf("adding FLAC FORGE_ID: %w", err)
	}

	block := cmt.Marshal()
	if idx >= 0 {
		f.Meta[idx] = &block
	} else {
		f.Meta = append(f.Meta, &block)
	}

	if err := f.Save(path); err != nil {
		return fmt.Errorf("saving FLAC %q: %w", path, err)
	}
	return nil
}

type ffprobeTagOutput struct {
	Format struct {
		Tags map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		Tags map[string]string `json:"tags"`
	} `json:"streams"`
}

func readOGGForgeID(ctx context.Context, path string) (string, error) {
	cmd := exec.CommandContext(
		ctx,
		"ffprobe",
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ffprobe reading OGG tags %q: %w", path, err)
	}

	var parsed ffprobeTagOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return "", fmt.Errorf("parsing ffprobe OGG tags %q: %w", path, err)
	}

	for _, st := range parsed.Streams {
		for k, v := range st.Tags {
			if strings.EqualFold(k, ForgeIDTagName) {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed, nil
				}
			}
		}
	}
	for k, v := range parsed.Format.Tags {
		if strings.EqualFold(k, ForgeIDTagName) {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed, nil
			}
		}
	}
	return "", nil
}

func writeOGGForgeID(ctx context.Context, path, forgeID string) error {
	origInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat OGG %q: %w", path, err)
	}

	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".forge-tmp-*"+ext)
	if err != nil {
		return fmt.Errorf("creating temp OGG for %q: %w", path, err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := func() { _ = os.Remove(tmpPath) }

	cmd := exec.CommandContext(
		ctx,
		"ffmpeg",
		"-y",
		"-v", "error",
		"-i", path,
		"-map", "0",
		"-c", "copy",
		"-metadata:s:a:0", ForgeIDTagName+"="+forgeID,
		"-metadata", ForgeIDTagName+"="+forgeID,
		tmpPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return fmt.Errorf("ffmpeg writing OGG FORGE_ID to %q: %w (%s)", path, err, strings.TrimSpace(string(out)))
	}

	got, err := readOGGForgeID(ctx, tmpPath)
	if err != nil || got != forgeID {
		cleanup()
		if err != nil {
			return fmt.Errorf("verifying OGG FORGE_ID on %q: %w", path, err)
		}
		return fmt.Errorf("OGG FORGE_ID verification mismatch: got %q, want %q", got, forgeID)
	}

	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		cleanup()
		return fmt.Errorf("preserving permissions on %q: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replacing OGG %q atomically: %w", path, err)
	}
	return nil
}
