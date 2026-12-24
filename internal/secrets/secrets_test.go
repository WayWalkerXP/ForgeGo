package secrets_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/waywalkerxp/forgego/internal/secrets"
)

func TestSecrets_EncryptedFileBackendRoundTripAndTamperDetection(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	st := secrets.Open(stateDir, secrets.WithForceFileBackend())

	if st.Backend() != secrets.BackendEncryptedFile {
		t.Fatalf("Backend() = %q, want %q", st.Backend(), secrets.BackendEncryptedFile)
	}

	// Absent key returns ErrNotFound.
	if _, err := st.Get(secrets.KeyLocalAI); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("Get missing err = %v, want ErrNotFound", err)
	}
	if st.Has(secrets.KeyLocalAI) {
		t.Fatal("Has missing = true, want false")
	}

	const rawKey = "sk-super-secret-value-12345"
	if err := st.Set(secrets.KeyLocalAI, rawKey); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !st.Has(secrets.KeyLocalAI) {
		t.Fatal("Has after Set = false, want true")
	}

	got, err := st.Get(secrets.KeyLocalAI)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != rawKey {
		t.Fatalf("Get = %q, want %q", got, rawKey)
	}

	// Verify ciphertext on disk does NOT contain plaintext and key lives outside stateDir.
	encPath := filepath.Join(stateDir, "credentials", secrets.KeyLocalAI+".enc")
	encBytes, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatalf("ReadFile encrypted secret: %v", err)
	}
	if bytes.Contains(encBytes, []byte(rawKey)) {
		t.Fatal("encrypted file leaked plaintext secret")
	}

	keyPath := filepath.Join(base, "forge-keys", "credentials.key")
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("expected master key separated outside stateDir at %q: %v", keyPath, err)
	}

	// Tampering with ciphertext must fail GCM authentication.
	tampered := bytes.Replace(encBytes, []byte(`"ciphertext":"`), []byte(`"ciphertext":"AAAA`), 1)
	if err := os.WriteFile(encPath, tampered, 0o600); err != nil {
		t.Fatalf("write tampered: %v", err)
	}
	if _, err := st.Get(secrets.KeyLocalAI); err == nil {
		t.Fatal("expected GCM authentication error on tampered ciphertext")
	}

	// Delete cleans up cleanly.
	if err := st.Delete(secrets.KeyLocalAI); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(secrets.KeyLocalAI); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("Get after Delete err = %v, want ErrNotFound", err)
	}

	// Unsafe names are rejected.
	if err := st.Set("../escape", "val"); !errors.Is(err, secrets.ErrInvalidName) {
		t.Fatalf("Set unsafe name err = %v, want ErrInvalidName", err)
	}
}
