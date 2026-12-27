package media

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorrow446/go-mp4tag"
	"github.com/bogem/id3v2/v2"
	"github.com/go-flac/go-flac/v2"

	"github.com/waywalkerxp/forgego/internal/identity"
)

// ErrNoCover indicates an audio file has no embedded cover artwork.
var ErrNoCover = errors.New("no embedded cover art")

const maxCoverDownloadBytes = 8 << 20 // 8 MiB

// ExtractCover returns the embedded front cover image bytes and MIME type from audioPath.
// Returns ErrNoCover when no embedded artwork is present.
func ExtractCover(ctx context.Context, audioPath string) ([]byte, string, error) {
	switch extKind(audioPath) {
	case "mp4":
		f, err := mp4tag.Open(audioPath)
		if err == nil {
			defer f.Close()
			t, readErr := f.Read()
			if readErr == nil {
				if t == nil || len(t.Pictures) == 0 || len(t.Pictures[0].Data) == 0 {
					return nil, "", ErrNoCover
				}
				data := t.Pictures[0].Data
				return data, detectImageMIME(data, t.Pictures[0].Format), nil
			}
		}
		// Fallback to ffmpeg stream copy for co64 / non-standard MP4 containers.
		return extractCoverFFmpeg(ctx, audioPath)

	case "mp3":
		tag, err := id3v2.Open(audioPath, id3v2.Options{Parse: true})
		if err != nil {
			return nil, "", fmt.Errorf("opening MP3 %q for cover: %w", audioPath, err)
		}
		defer tag.Close()
		frames := tag.GetFrames(tag.CommonID("Attached picture"))
		for _, fr := range frames {
			if pic, ok := fr.(id3v2.PictureFrame); ok && len(pic.Picture) > 0 {
				mime := strings.TrimSpace(pic.MimeType)
				if mime == "" {
					mime = http.DetectContentType(pic.Picture)
				}
				return pic.Picture, mime, nil
			}
		}
		return nil, "", ErrNoCover

	case "flac":
		f, err := flac.ParseFile(audioPath)
		if err != nil {
			return nil, "", fmt.Errorf("opening FLAC %q for cover: %w", audioPath, err)
		}
		for _, block := range f.Meta {
			if block.Type == flac.Picture {
				if data, mime, ok := parseFLACPictureBlock(block.Data); ok {
					return data, mime, nil
				}
			}
		}
		return nil, "", ErrNoCover

	default:
		// Also check for a sidecar cover.jpg / cover.png next to the file.
		if data, mime, ok := readFolderCover(filepath.Dir(audioPath)); ok {
			return data, mime, nil
		}
		return nil, "", ErrNoCover
	}
}

// ExtractCoverOrFolder checks embedded artwork first, then falls back to common
// cover image filenames (cover.jpg, cover.png, folder.jpg) in the same folder.
func ExtractCoverOrFolder(ctx context.Context, audioPath string) ([]byte, string, error) {
	data, mime, err := ExtractCover(ctx, audioPath)
	if err == nil {
		return data, mime, nil
	}
	if data, mime, ok := readFolderCover(filepath.Dir(audioPath)); ok {
		return data, mime, nil
	}
	return nil, "", err
}

// HasFolderCover reports whether dir contains a common non-empty sidecar cover
// image (cover.jpg, cover.jpeg, cover.png, folder.jpg, folder.png) using stat only.
func HasFolderCover(dir string) bool {
	for _, name := range []string{"cover.jpg", "cover.jpeg", "cover.png", "folder.jpg", "folder.png"} {
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxCoverDownloadBytes {
			continue
		}
		return true
	}
	return false
}

func readFolderCover(dir string) ([]byte, string, bool) {
	for _, name := range []string{"cover.jpg", "cover.jpeg", "cover.png", "folder.jpg", "folder.png"} {
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxCoverDownloadBytes {
			continue
		}
		data, err := os.ReadFile(p)
		if err == nil && len(data) > 0 {
			return data, http.DetectContentType(data), true
		}
	}
	return nil, "", false
}

// EmbedCover writes cover image bytes into an M4B/MP4 or MP3 audio file safely.
func EmbedCover(ctx context.Context, audioPath string, imgData []byte, safe bool) error {
	if len(imgData) == 0 {
		return fmt.Errorf("empty cover image data")
	}
	mime := http.DetectContentType(imgData)

	switch extKind(audioPath) {
	case "mp4":
		// Write covr atom directly into moov.udta.meta.ilst, preserving audio,
		// chapters (stco/co64 across all tracks), and all metadata atoms intact.
		var coverType uint32 = 13 // JPEG
		if mime == "image/png" {
			coverType = 14 // PNG
		}
		return writeMP4Atoms(audioPath, nil, imgData, coverType)

	case "mp3":
		return identity.SafeModifyFile(
			audioPath,
			safe,
			func(p string) error {
				tag, err := id3v2.Open(p, id3v2.Options{Parse: true})
				if err != nil {
					return err
				}
				defer tag.Close()
				tag.DeleteFrames(tag.CommonID("Attached picture"))
				tag.AddAttachedPicture(id3v2.PictureFrame{
					Encoding:    id3v2.EncodingUTF8,
					MimeType:    mime,
					PictureType: id3v2.PTFrontCover,
					Description: "Front Cover",
					Picture:     imgData,
				})
				return tag.Save()
			},
			func(p string) error {
				_, err := readMP3Tags(p)
				return err
			},
		)

	default:
		return fmt.Errorf("%w: cover embedding unsupported for %q", identity.ErrUnsupportedFormat, filepath.Ext(audioPath))
	}
}

// DownloadCover fetches an image from an http/https URL with size and content-type validation.
func DownloadCover(ctx context.Context, rawURL string, client *http.Client) ([]byte, string, error) {
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return nil, "", fmt.Errorf("invalid cover URL scheme: %q", rawURL)
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", fmt.Errorf("building cover request: %w", err)
	}
	req.Header.Set("User-Agent", "forge-audiobook-manager/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("downloading cover: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("cover download returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverDownloadBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading cover response: %w", err)
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("downloaded cover image is empty")
	}
	if len(data) > maxCoverDownloadBytes {
		return nil, "", fmt.Errorf("cover image exceeds %d bytes", maxCoverDownloadBytes)
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", fmt.Errorf("cover URL did not return an image (got %q)", mime)
	}
	return data, mime, nil
}

func extractCoverFFmpeg(ctx context.Context, audioPath string) ([]byte, string, error) {
	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return nil, "", ErrNoCover
	}
	cmd := exec.CommandContext(ctx, bin,
		"-v", "error",
		"-i", audioPath,
		"-an",
		"-map", "0:v:0",
		"-frames:v", "1",
		"-c:v", "copy",
		"-f", "image2pipe",
		"-",
	)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil, "", ErrNoCover
	}
	return out, http.DetectContentType(out), nil
}

func embedCoverFFmpeg(ctx context.Context, audioPath string, imgData []byte, mime string) error {
	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return err
	}
	origInfo, err := os.Stat(audioPath)
	if err != nil {
		return err
	}
	imgExt := ".jpg"
	if mime == "image/png" {
		imgExt = ".png"
	}
	imgFile, err := os.CreateTemp("", "forge-cover-*"+imgExt)
	if err != nil {
		return err
	}
	imgPath := imgFile.Name()
	defer func() { _ = os.Remove(imgPath) }()
	if _, err := imgFile.Write(imgData); err != nil {
		_ = imgFile.Close()
		return err
	}
	if err := imgFile.Close(); err != nil {
		return err
	}

	dir := filepath.Dir(audioPath)
	ext := filepath.Ext(audioPath)
	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(audioPath)+".forge-tmp-*"+ext)
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := func() { _ = os.Remove(tmpPath) }

	cmd := exec.CommandContext(ctx, bin,
		"-y", "-v", "error",
		"-i", audioPath,
		"-i", imgPath,
		"-map", "0:a",
		"-map", "1:v:0",
		"-map_metadata", "0",
		"-map_chapters", "0",
		"-c", "copy",
		"-disposition:v:0", "attached_pic",
		"-movflags", "+faststart+use_metadata_tags",
		"-f", "ipod",
		tmpPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return fmt.Errorf("ffmpeg embedding cover: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, audioPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func detectImageMIME(data []byte, format mp4tag.ImageType) string {
	switch format {
	case mp4tag.ImageTypeJPEG:
		return "image/jpeg"
	case mp4tag.ImageTypePNG:
		return "image/png"
	default:
		return http.DetectContentType(data)
	}
}

func parseFLACPictureBlock(raw []byte) ([]byte, string, bool) {
	// RFC 9639 METADATA_BLOCK_PICTURE layout:
	// uint32 pictureType, uint32 mimeLen, mime, uint32 descLen, desc,
	// uint32 width, uint32 height, uint32 depth, uint32 colors, uint32 dataLen, data
	if len(raw) < 8 {
		return nil, "", false
	}
	off := 4 // skip pictureType
	mimeLen := int(binary.BigEndian.Uint32(raw[off : off+4]))
	off += 4
	if mimeLen < 0 || off+mimeLen+4 > len(raw) {
		return nil, "", false
	}
	mime := strings.TrimSpace(string(raw[off : off+mimeLen]))
	off += mimeLen
	descLen := int(binary.BigEndian.Uint32(raw[off : off+4]))
	off += 4
	if descLen < 0 || off+descLen+20 > len(raw) {
		return nil, "", false
	}
	off += descLen + 16 // skip description + width/height/depth/colors
	dataLen := int(binary.BigEndian.Uint32(raw[off : off+4]))
	off += 4
	if dataLen <= 0 || off+dataLen > len(raw) {
		return nil, "", false
	}
	img := append([]byte(nil), raw[off:off+dataLen]...)
	if mime == "" {
		mime = http.DetectContentType(img)
	}
	return img, mime, true
}
