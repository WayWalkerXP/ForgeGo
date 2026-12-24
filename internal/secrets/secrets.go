// Package secrets provides cross-platform API key storage using the operating
// system's native credential store (Windows Credential Manager, macOS Keychain,
// Linux Secret Service via go-keyring) with an automatic AES-256-GCM encrypted
// split-directory file fallback for headless servers and containers.
package secrets

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zalando/go-keyring"
)

const (
	// ServiceName is the OS credential store namespace shared by forge.
	ServiceName = "forge"

	// BackendKeyring indicates secrets are stored in the OS credential store.
	BackendKeyring = "keyring"
	// BackendEncryptedFile indicates secrets are stored in AES-256-GCM files.
	BackendEncryptedFile = "encrypted_file"

	// KeyLocalAI is the credential name for the local/OpenAI-compatible API key.
	KeyLocalAI = "ai_local_api_key"
	// KeyGeminiAI is the credential name for the Gemini API key.
	KeyGeminiAI = "ai_gemini_api_key"
	// KeyAudiobookshelf is the credential name for the Audiobookshelf API key.
	KeyAudiobookshelf = "audiobookshelf_api_key"
)

var (
	// ErrNotFound is returned when a requested secret is not stored.
	ErrNotFound = errors.New("secret not found")
	// ErrInvalidName is returned when a secret name contains unsafe characters.
	ErrInvalidName = errors.New("invalid secret name")

	validNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// Store reads and writes secrets on the selected cross-platform backend.
type Store struct {
	backend string
	file    *fileBackend
}

// Option customizes how a secrets Store is opened.
type Option func(*openOpts)

type openOpts struct {
	forceFileBackend bool
	keyPath          string
}

// WithForceFileBackend bypasses the OS keyring probe and uses AES-256-GCM files.
func WithForceFileBackend() Option {
	return func(o *openOpts) {
		o.forceFileBackend = true
	}
}

// WithKeyPath overrides the decryption key file path for the encrypted-file backend.
func WithKeyPath(path string) Option {
	return func(o *openOpts) {
		o.keyPath = path
	}
}

// Open initializes a cross-platform secret store. It probes the OS keyring via a
// round-trip write/read/delete check and transparently falls back to AES-256-GCM
// encrypted files when no usable keyring daemon is present.
func Open(stateDir string, opts ...Option) *Store {
	var cfg openOpts
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	absState, err := filepath.Abs(stateDir)
	if err != nil {
		absState = stateDir
	}
	credDir := filepath.Join(absState, "credentials")
	keyPath := cfg.keyPath
	if keyPath == "" {
		// Store the master key outside stateDir so backups of stateDir carry
		// only ciphertext and never the decryption key.
		keyPath = filepath.Join(filepath.Dir(absState), "forge-keys", "credentials.key")
	}

	fb := newFileBackend(credDir, keyPath)
	if !cfg.forceFileBackend && probeKeyring() {
		return &Store{
			backend: BackendKeyring,
			file:    fb,
		}
	}
	return &Store{
		backend: BackendEncryptedFile,
		file:    fb,
	}
}

// Backend reports which storage backend is active ("keyring" or "encrypted_file").
func (s *Store) Backend() string {
	return s.backend
}

// Get retrieves a secret value by name, or ErrNotFound if absent.
func (s *Store) Get(name string) (string, error) {
	if err := validateName(name); err != nil {
		return "", err
	}
	if s.backend == BackendKeyring {
		val, err := keyring.Get(ServiceName, name)
		if err != nil {
			if errors.Is(err, keyring.ErrNotFound) {
				return "", ErrNotFound
			}
			return "", fmt.Errorf("reading secret %q from keyring: %w", name, err)
		}
		return val, nil
	}
	return s.file.get(name)
}

// Set stores or overwrites a secret value by name.
func (s *Store) Set(name, value string) error {
	if err := validateName(name); err != nil {
		return err
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return s.Delete(name)
	}
	if s.backend == BackendKeyring {
		if err := keyring.Set(ServiceName, name, value); err != nil {
			return fmt.Errorf("saving secret %q to keyring: %w", name, err)
		}
		return nil
	}
	return s.file.set(name, value)
}

// Delete removes a secret by name. Missing entries are ignored without error.
func (s *Store) Delete(name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	if s.backend == BackendKeyring {
		err := keyring.Delete(ServiceName, name)
		if err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return fmt.Errorf("deleting secret %q from keyring: %w", name, err)
		}
		return nil
	}
	return s.file.delete(name)
}

// Has reports whether a non-empty secret exists for name.
func (s *Store) Has(name string) bool {
	val, err := s.Get(name)
	return err == nil && strings.TrimSpace(val) != ""
}

func validateName(name string) error {
	if !validNameRe.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return nil
}

func probeKeyring() bool {
	const probeUser = "__forge_keyring_probe__"
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false
	}
	token := hex.EncodeToString(raw[:])

	if err := keyring.Set(ServiceName, probeUser, token); err != nil {
		return false
	}
	defer func() { _ = keyring.Delete(ServiceName, probeUser) }()

	got, err := keyring.Get(ServiceName, probeUser)
	return err == nil && got == token
}
