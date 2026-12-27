package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var (
	// ErrUnsupportedUploadExt is returned when a single-file upload has an unsupported extension.
	ErrUnsupportedUploadExt = errors.New("unsupported audio file type")
	// ErrInvalidUploadFilename is returned when an upload filename is empty or refers to a directory.
	ErrInvalidUploadFilename = errors.New("invalid upload filename")
	// ErrEmptyUpload is returned when an uploaded file contains zero bytes.
	ErrEmptyUpload = errors.New("uploaded file is empty")

	allowedUploadExts = map[string]struct{}{
		".m4b":  {},
		".m4a":  {},
		".mp3":  {},
		".flac": {},
		".ogg":  {},
		".opus": {},
		".aac":  {},
	}
)

// AllowedUploadExtensionsList is a human-readable list of supported single-file upload extensions.
const AllowedUploadExtensionsList = ".m4b, .m4a, .mp3, .flac, .ogg, .opus, .aac"

// IsAllowedUploadExt reports whether ext (e.g. ".m4b") is allowed for single-file incoming upload.
func IsAllowedUploadExt(ext string) bool {
	_, ok := allowedUploadExts[strings.ToLower(strings.TrimSpace(ext))]
	return ok
}

// UploadedFileResult describes a single audio file atomically placed into incoming_dir.
type UploadedFileResult struct {
	OriginalName     string `json:"original_name"`
	FinalName        string `json:"final_name"`
	FinalPath        string `json:"-"`
	RelativePath     string `json:"relative_path"`
	SizeBytes        int64  `json:"size_bytes"`
	CollisionRenamed bool   `json:"collision_renamed"`
}

// SanitizeUploadFilename validates and sanitizes a client-supplied upload filename
// against path traversal, directory entries, hidden files, and unsupported extensions.
// It returns a path-safe stem and normalized lowercase extension.
func SanitizeUploadFilename(raw string) (stem string, ext string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: filename is empty", ErrInvalidUploadFilename)
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", "", fmt.Errorf("%w: filename contains null byte", ErrInvalidUploadFilename)
	}

	// Normalize Windows separators before checking directory suffixes and taking Base.
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	if strings.HasSuffix(norm, "/") {
		return "", "", fmt.Errorf("%w: folder uploads are not supported", ErrInvalidUploadFilename)
	}

	base := filepath.Base(norm)
	if base == "" || base == "." || base == ".." || base == "/" {
		return "", "", fmt.Errorf("%w: %q", ErrInvalidUploadFilename, raw)
	}

	rawExt := filepath.Ext(base)
	ext = strings.ToLower(rawExt)
	if !IsAllowedUploadExt(ext) {
		return "", "", fmt.Errorf("%w %q (allowed: %s)", ErrUnsupportedUploadExt, ext, AllowedUploadExtensionsList)
	}

	rawStem := strings.TrimSuffix(base, rawExt)
	rawStem = strings.TrimLeft(rawStem, ". ")
	stem = SanitizeComponent(rawStem)
	if stem == "" {
		stem = "Audiobook"
	}

	// Reserve space for collision suffix " (9999)" + extension within 255-byte component limit.
	maxStem := maxComponentBytes - len(ext) - 8
	for len(stem) > maxStem && len(stem) > 1 {
		runes := []rune(stem)
		stem = strings.TrimRight(string(runes[:len(runes)-1]), ". ")
	}
	if stem == "" {
		stem = "Audiobook"
	}
	return stem, ext, nil
}

// SaveIncomingUpload streams r directly into a hidden .upload-<uuid>.part file inside
// incoming_dir, syncs and closes it, and atomically places it into incoming_dir with
// collision auto-suffixing ("Book (1).m4b", "Book (2).m4b", ...) instead of overwriting.
func (p *Pipeline) SaveIncomingUpload(ctx context.Context, rawFilename string, r io.Reader, onChunk func()) (UploadedFileResult, error) {
	inDir := strings.TrimSpace(p.cfg.Paths.IncomingDir)
	if inDir == "" {
		return UploadedFileResult{}, errors.New("paths.incoming_dir is not configured")
	}
	absInDir, err := filepath.Abs(inDir)
	if err != nil {
		return UploadedFileResult{}, fmt.Errorf("resolving incoming_dir: %w", err)
	}
	if err := os.MkdirAll(absInDir, 0o755); err != nil {
		return UploadedFileResult{}, fmt.Errorf("ensuring incoming_dir %q: %w", absInDir, err)
	}

	stem, ext, err := SanitizeUploadFilename(rawFilename)
	if err != nil {
		return UploadedFileResult{}, err
	}

	tmpID, err := randomUploadID()
	if err != nil {
		return UploadedFileResult{}, fmt.Errorf("generating upload id: %w", err)
	}
	tmpPath := filepath.Join(absInDir, fmt.Sprintf(".upload-%s.part", tmpID))

	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return UploadedFileResult{}, fmt.Errorf("creating staging file in incoming_dir: %w", err)
	}

	placed := false
	defer func() {
		if !placed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	const bufSize = 256 * 1024
	buf := make([]byte, bufSize)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return UploadedFileResult{}, err
		}
		if onChunk != nil {
			onChunk()
		}
		nr, readErr := r.Read(buf)
		if nr > 0 {
			nw, writeErr := tmpFile.Write(buf[:nr])
			written += int64(nw)
			if writeErr != nil {
				return UploadedFileResult{}, fmt.Errorf("writing upload temp file: %w", writeErr)
			}
			if nw != nr {
				return UploadedFileResult{}, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return UploadedFileResult{}, fmt.Errorf("reading upload stream: %w", readErr)
		}
	}

	if written == 0 {
		return UploadedFileResult{}, ErrEmptyUpload
	}
	if err := tmpFile.Sync(); err != nil {
		return UploadedFileResult{}, fmt.Errorf("syncing upload temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return UploadedFileResult{}, fmt.Errorf("closing upload temp file: %w", err)
	}

	destPath, collisionRenamed, err := p.placeUploadAtomically(absInDir, tmpPath, stem, ext)
	if err != nil {
		return UploadedFileResult{}, err
	}
	placed = true

	finalName := filepath.Base(destPath)
	return UploadedFileResult{
		OriginalName:     filepath.Base(strings.ReplaceAll(strings.TrimSpace(rawFilename), `\`, "/")),
		FinalName:        finalName,
		FinalPath:        destPath,
		RelativePath:     p.relativePath(destPath),
		SizeBytes:        written,
		CollisionRenamed: collisionRenamed,
	}, nil
}

func (p *Pipeline) placeUploadAtomically(absInDir, tmpPath, stem, ext string) (destPath string, collisionRenamed bool, err error) {
	p.uploadMu.Lock()
	defer p.uploadMu.Unlock()

	cleanRoot := filepath.Clean(absInDir)

	existingLower := func() map[string]struct{} {
		seen := make(map[string]struct{})
		if entries, rdErr := os.ReadDir(cleanRoot); rdErr == nil {
			for _, e := range entries {
				seen[strings.ToLower(e.Name())] = struct{}{}
			}
		}
		return seen
	}

	siblings := existingLower()
	for i := 0; i < 10000; i++ {
		var name string
		if i == 0 {
			name = stem + ext
		} else {
			name = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}

		if _, taken := siblings[strings.ToLower(name)]; taken {
			continue
		}

		cand := filepath.Join(cleanRoot, name)
		if filepath.Dir(cand) != cleanRoot || !isStrictlyWithinDir(cand, cleanRoot) {
			return "", false, fmt.Errorf("%w: resolved target escapes incoming_dir", ErrInvalidUploadFilename)
		}

		// Prefer kernel-atomic os.Link + os.Remove so concurrent writers can never overwrite cand.
		linkErr := os.Link(tmpPath, cand)
		if linkErr == nil {
			if rmErr := os.Remove(tmpPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				_ = os.Remove(cand)
				return "", false, fmt.Errorf("removing upload staging file: %w", rmErr)
			}
			return cand, i > 0, nil
		}
		if os.IsExist(linkErr) {
			siblings[strings.ToLower(name)] = struct{}{}
			continue
		}
		if isCrossDeviceOrUnsupportedLink(linkErr) {
			// Filesystems without hardlinks (e.g. SMB/vfat): guard with Lstat under uploadMu + same-FS os.Rename.
			if _, stErr := os.Lstat(cand); stErr == nil {
				siblings[strings.ToLower(name)] = struct{}{}
				continue
			} else if !errors.Is(stErr, os.ErrNotExist) {
				return "", false, fmt.Errorf("checking upload destination %q: %w", name, stErr)
			}
			if renErr := os.Rename(tmpPath, cand); renErr != nil {
				return "", false, fmt.Errorf("renaming upload into place %q: %w", name, renErr)
			}
			return cand, i > 0, nil
		}
		return "", false, fmt.Errorf("placing uploaded file %q: %w", name, linkErr)
	}

	return "", false, fmt.Errorf("could not allocate collision-free filename for %q", stem+ext)
}

func randomUploadID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
