package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
)

// PartialHashWindowBytes is the head/tail window size (1 MiB) used for partial
// content hashing and audio fingerprinting.
const PartialHashWindowBytes int64 = 1024 * 1024

// PartialFileHash computes a lightweight SHA-256 digest over the first 1 MiB
// and last 1 MiB of path along with its byte size.
func PartialFileHash(path string) (digest string, sizeBytes int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("opening %q for partial hash: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("stat %q for partial hash: %w", path, err)
	}
	sizeBytes = info.Size()

	h := sha256.New()
	if err := hashFileWindows(f, sizeBytes, h); err != nil {
		return "", 0, fmt.Errorf("hashing %q: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), sizeBytes, nil
}

// Fingerprint computes a stable content fingerprint combining the first 1 MiB,
// last 1 MiB, audio duration (millisecond precision), and byte size.
func Fingerprint(path string, durationSec float64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("opening %q for fingerprint: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %q for fingerprint: %w", path, err)
	}
	sizeBytes := info.Size()
	durationMs := int64(math.Round(max(0.0, durationSec) * 1000))

	h := sha256.New()
	fmt.Fprintf(h, "forge-fp-v1\nsize=%d\nduration_ms=%d\n", sizeBytes, durationMs)
	if err := hashFileWindows(f, sizeBytes, h); err != nil {
		return "", fmt.Errorf("fingerprinting %q: %w", path, err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func hashFileWindows(f *os.File, size int64, h io.Writer) error {
	if size <= 0 {
		_, err := io.WriteString(h, "head=0\ntail=0\n")
		return err
	}

	headLen := min(size, PartialHashWindowBytes)
	fmt.Fprintf(h, "head=%d\n", headLen)
	if _, err := io.CopyN(h, f, headLen); err != nil {
		return fmt.Errorf("reading head window: %w", err)
	}

	if size <= PartialHashWindowBytes {
		_, err := io.WriteString(h, "\ntail=0\n")
		return err
	}

	tailStart := size - PartialHashWindowBytes
	if _, err := f.Seek(tailStart, io.SeekStart); err != nil {
		return fmt.Errorf("seeking tail window: %w", err)
	}
	fmt.Fprintf(h, "\ntail=%d\n", PartialHashWindowBytes)
	if _, err := io.CopyN(h, f, PartialHashWindowBytes); err != nil {
		return fmt.Errorf("reading tail window: %w", err)
	}
	return nil
}
