package identity_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
)

func TestSidecar_ReadWriteRoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Missing sidecar returns empty string without error.
	got, err := identity.ReadSidecar(dir)
	if err != nil {
		t.Fatalf("ReadSidecar missing: %v", err)
	}
	if got != "" {
		t.Fatalf("ReadSidecar missing = %q, want empty", got)
	}

	id, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID: %v", err)
	}
	if err := identity.WriteSidecar(dir, id); err != nil {
		t.Fatalf("WriteSidecar: %v", err)
	}

	got, err = identity.ReadSidecar(dir)
	if err != nil {
		t.Fatalf("ReadSidecar after write: %v", err)
	}
	if got != id {
		t.Fatalf("ReadSidecar = %q, want %q", got, id)
	}

	// Reject invalid UUID in WriteSidecar and ReadSidecar.
	if err := identity.WriteSidecar(dir, "not-a-uuid"); !errors.Is(err, identity.ErrInvalidForgeID) {
		t.Fatalf("WriteSidecar invalid err = %v, want ErrInvalidForgeID", err)
	}
	if err := os.WriteFile(filepath.Join(dir, identity.SidecarFilename), []byte("corrupt\n"), 0o644); err != nil {
		t.Fatalf("write corrupt sidecar: %v", err)
	}
	if _, err := identity.ReadSidecar(dir); !errors.Is(err, identity.ErrInvalidForgeID) {
		t.Fatalf("ReadSidecar corrupt err = %v, want ErrInvalidForgeID", err)
	}
}
