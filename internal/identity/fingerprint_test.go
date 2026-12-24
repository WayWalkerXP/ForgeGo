package identity_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waywalkerxp/forgego/internal/identity"
)

func TestFingerprintAndPartialFileHash(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	// Small file (< 1 MiB)
	smallPath := filepath.Join(dir, "small.bin")
	if err := os.WriteFile(smallPath, []byte("hello audiobook world"), 0o644); err != nil {
		t.Fatalf("write small: %v", err)
	}

	h1, size1, err := identity.PartialFileHash(smallPath)
	if err != nil {
		t.Fatalf("PartialFileHash small: %v", err)
	}
	if size1 != int64(len("hello audiobook world")) || len(h1) != 64 {
		t.Fatalf("unexpected small hash=%q size=%d", h1, size1)
	}

	fp1, err := identity.Fingerprint(smallPath, 120.5)
	if err != nil {
		t.Fatalf("Fingerprint small: %v", err)
	}
	if !strings.HasPrefix(fp1, "sha256:") {
		t.Fatalf("Fingerprint = %q, want sha256: prefix", fp1)
	}
	fpDiffDur, err := identity.Fingerprint(smallPath, 121.0)
	if err != nil {
		t.Fatalf("Fingerprint diff duration: %v", err)
	}
	if fp1 == fpDiffDur {
		t.Error("expected different duration to produce different fingerprint")
	}

	// Large file (> 2 MiB): modifying the middle leaves partial hash unchanged,
	// while modifying head or tail changes it.
	const totalSize = 2*1024*1024 + 4096
	data := bytes.Repeat([]byte{'A'}, totalSize)
	largePath := filepath.Join(dir, "large.bin")
	if err := os.WriteFile(largePath, data, 0o644); err != nil {
		t.Fatalf("write large: %v", err)
	}

	origFP, err := identity.Fingerprint(largePath, 3600.0)
	if err != nil {
		t.Fatalf("Fingerprint large: %v", err)
	}

	// Mutate strictly inside the middle gap (between 1 MiB and size-1 MiB).
	midMutated := bytes.Clone(data)
	midMutated[1024*1024+100] = 'Z'
	midPath := filepath.Join(dir, "large-mid.bin")
	if err := os.WriteFile(midPath, midMutated, 0o644); err != nil {
		t.Fatalf("write mid: %v", err)
	}
	midFP, err := identity.Fingerprint(midPath, 3600.0)
	if err != nil {
		t.Fatalf("Fingerprint mid: %v", err)
	}
	if origFP != midFP {
		t.Errorf("middle-only mutation changed partial fingerprint: %q vs %q", origFP, midFP)
	}

	// Mutate tail byte -> fingerprint must change.
	tailMutated := bytes.Clone(data)
	tailMutated[len(tailMutated)-1] = 'X'
	tailPath := filepath.Join(dir, "large-tail.bin")
	if err := os.WriteFile(tailPath, tailMutated, 0o644); err != nil {
		t.Fatalf("write tail: %v", err)
	}
	tailFP, err := identity.Fingerprint(tailPath, 3600.0)
	if err != nil {
		t.Fatalf("Fingerprint tail: %v", err)
	}
	if origFP == tailFP {
		t.Error("tail mutation did not change fingerprint")
	}
}
