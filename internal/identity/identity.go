// Package identity manages immutable FORGE_ID (UUIDv7) identifiers, partial
// content fingerprints, and cross-format FORGE_ID tag I/O across M4B/MP4,
// MP3/ID3v2, and FLAC/OGG containers.
package identity

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

const (
	// ForgeIDTagName is the canonical custom tag key written across all supported containers:
	//   - M4B/MP4: ----:com.apple.iTunes:FORGE_ID
	//   - MP3:     TXXX:FORGE_ID
	//   - FLAC/OGG: FORGE_ID Vorbis comment
	ForgeIDTagName = "FORGE_ID"
)

var (
	// ErrInvalidForgeID indicates a string is not a valid UUID FORGE_ID.
	ErrInvalidForgeID = errors.New("invalid forge_id")
	// ErrUnsupportedFormat indicates the file extension does not support tag I/O.
	ErrUnsupportedFormat = errors.New("unsupported audio format")
)

// NewForgeID generates a new time-ordered UUIDv7 identifier.
func NewForgeID() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("generating UUIDv7: %w", err)
	}
	return id.String(), nil
}

// ParseForgeID parses and validates a FORGE_ID string.
func ParseForgeID(raw string) (uuid.UUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return uuid.Nil, fmt.Errorf("%w: empty value", ErrInvalidForgeID)
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %w", ErrInvalidForgeID, err)
	}
	if parsed == uuid.Nil {
		return uuid.Nil, fmt.Errorf("%w: nil UUID", ErrInvalidForgeID)
	}
	return parsed, nil
}

// IsValidForgeID reports whether raw is a non-nil valid UUID string.
func IsValidForgeID(raw string) bool {
	_, err := ParseForgeID(raw)
	return err == nil
}

// ShortID returns a compact display form of a FORGE_ID using a leading "~"
// followed by the last 8 characters (the random tail of UUIDv7, which stays
// distinct even for books minted in the same batch). Strings of 8 characters
// or fewer are returned unchanged.
func ShortID(id string) string {
	trimmed := strings.TrimSpace(id)
	if len(trimmed) <= 8 {
		return trimmed
	}
	return "~" + trimmed[len(trimmed)-8:]
}
