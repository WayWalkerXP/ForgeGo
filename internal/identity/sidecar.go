package identity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SidecarFilename is the hidden file stored inside a book's directory to persist
// its immutable FORGE_ID without rewriting large audio files on library import.
const SidecarFilename = ".forge_id"

// SidecarPath returns the full path to the .forge_id file inside bookDir.
func SidecarPath(bookDir string) string {
	return filepath.Join(bookDir, SidecarFilename)
}

// ReadSidecar reads and validates the FORGE_ID stored in bookDir/.forge_id.
// Returns ("", nil) if the sidecar file does not exist.
func ReadSidecar(bookDir string) (string, error) {
	path := SidecarPath(bookDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("reading %q: %w", path, err)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return "", nil
	}
	parsed, err := ParseForgeID(id)
	if err != nil {
		return "", fmt.Errorf("invalid FORGE_ID in %q: %w", path, err)
	}
	return parsed.String(), nil
}

// WriteSidecar atomically writes a validated FORGE_ID into bookDir/.forge_id.
func WriteSidecar(bookDir, forgeID string) error {
	parsed, err := ParseForgeID(forgeID)
	if err != nil {
		return err
	}
	canonical := parsed.String()

	if err := os.MkdirAll(bookDir, 0o755); err != nil {
		return fmt.Errorf("ensuring directory %q for sidecar: %w", bookDir, err)
	}

	target := SidecarPath(bookDir)
	tmp, err := os.CreateTemp(bookDir, ".forge_id.*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp sidecar in %q: %w", bookDir, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.WriteString(canonical + "\n"); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("writing temp sidecar: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("syncing temp sidecar: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("closing temp sidecar: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp sidecar: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return fmt.Errorf("promoting sidecar %q: %w", target, err)
	}
	return nil
}
