package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const (
	fileFormatVersion = "forge-secret-aes256gcm-v1"
	masterKeyBytes    = 32
)

type encryptedEnvelope struct {
	Version    string `json:"v"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type fileBackend struct {
	mu      sync.Mutex
	credDir string
	keyPath string
}

func newFileBackend(credDir, keyPath string) *fileBackend {
	return &fileBackend{
		credDir: credDir,
		keyPath: keyPath,
	}
}

func (fb *fileBackend) set(name, plaintext string) error {
	fb.mu.Lock()
	defer fb.mu.Unlock()

	key, err := fb.loadOrCreateKey()
	if err != nil {
		return err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("initializing AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("initializing GCM: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("generating nonce: %w", err)
	}

	aad := []byte(fileFormatVersion + ":" + name)
	ct := gcm.Seal(nil, nonce, []byte(plaintext), aad)

	env := encryptedEnvelope{
		Version:    fileFormatVersion,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	data, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("encoding encrypted secret: %w", err)
	}

	if err := os.MkdirAll(fb.credDir, 0o700); err != nil {
		return fmt.Errorf("creating credentials directory: %w", err)
	}
	return writeAtomicSecure(fb.secretPath(name), data)
}

func (fb *fileBackend) get(name string) (string, error) {
	fb.mu.Lock()
	defer fb.mu.Unlock()

	raw, err := os.ReadFile(fb.secretPath(name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("reading secret %q: %w", name, err)
	}

	key, err := fb.loadKey()
	if err != nil {
		return "", err
	}

	var env encryptedEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", fmt.Errorf("parsing encrypted secret %q: %w", name, err)
	}
	if env.Version != fileFormatVersion {
		return "", fmt.Errorf("unsupported secret file format %q", env.Version)
	}

	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil {
		return "", fmt.Errorf("decoding nonce for %q: %w", name, err)
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("decoding ciphertext for %q: %w", name, err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("initializing AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("initializing GCM: %w", err)
	}

	aad := []byte(fileFormatVersion + ":" + name)
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", fmt.Errorf("decrypting secret %q: %w", name, err)
	}
	return string(plain), nil
}

func (fb *fileBackend) delete(name string) error {
	fb.mu.Lock()
	defer fb.mu.Unlock()

	err := os.Remove(fb.secretPath(name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing secret %q: %w", name, err)
	}
	return nil
}

func (fb *fileBackend) secretPath(name string) string {
	return filepath.Join(fb.credDir, name+".enc")
}

func (fb *fileBackend) loadKey() ([]byte, error) {
	raw, err := os.ReadFile(fb.keyPath)
	if err != nil {
		return nil, fmt.Errorf("reading credential key file: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(string(raw))
	if err != nil || len(key) != masterKeyBytes {
		return nil, errors.New("credential key file is malformed")
	}
	return key, nil
}

func (fb *fileBackend) loadOrCreateKey() ([]byte, error) {
	if key, err := fb.loadKey(); err == nil {
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		// Only create if missing; surface permission/corruption errors explicitly.
		if _, statErr := os.Stat(fb.keyPath); statErr == nil {
			return nil, err
		}
	}

	key := make([]byte, masterKeyBytes)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generating master key: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(fb.keyPath), 0o700); err != nil {
		return nil, fmt.Errorf("creating key directory: %w", err)
	}
	encoded := []byte(base64.StdEncoding.EncodeToString(key))
	if err := writeAtomicSecure(fb.keyPath, encoded); err != nil {
		return nil, fmt.Errorf("writing master key: %w", err)
	}
	return key, nil
}

func writeAtomicSecure(dst string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".forge-sec-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		cleanup()
		return err
	}
	return nil
}
