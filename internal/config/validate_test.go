package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/config"
)

func validBaseConfig(t *testing.T) config.Config {
	t.Helper()
	base := t.TempDir()
	return config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir: filepath.Join(base, "incoming"),
			OutputDir:   filepath.Join(base, "output"),
			ArchiveDir:  filepath.Join(base, "archive"),
			LibraryDir:  filepath.Join(base, "library"),
			StateDir:    filepath.Join(base, "state"),
			DBPath:      filepath.Join(base, "state", "forge.sqlite3"),
		},
		Naming: config.NamingConfig{
			ShelfTemplate:    config.DefaultShelfTemplate,
			FilenameTemplate: config.DefaultFilenameTemplate,
		},
		Encoding: config.EncodingConfig{
			MaxBitrateKbps: 64,
			PreferredCodec: "libfdk_aac",
			FallbackCodec:  "aac",
		},
		Safety: config.SafetyConfig{
			SafeTagWrites: true,
			SettleSeconds: 5,
			MinAgeSeconds: 120,
		},
		Concurrency: config.ConcurrencyConfig{
			FFmpegWorkers: 2,
			IOWorkers:     4,
			AIWorkers:     2,
		},
		Server: config.ServerConfig{
			Host: "127.0.0.1",
			Port: 8484,
		},
		Database: config.DatabaseConfig{
			BusyTimeout: 5 * time.Second,
		},
		AI: config.AIConfig{
			Enabled:            false,
			ActiveProvider:     config.ProviderLocal,
			AutoApplyThreshold: 0.90,
			RequestTimeout:     60 * time.Second,
			MaxRetries:         1,
			Local: config.LocalAIConfig{
				BaseURL: "http://127.0.0.1:11434/v1",
				Model:   "qwen2.5:14b",
			},
			Gemini: config.GeminiAIConfig{
				BaseURL: "https://generativelanguage.googleapis.com",
				Model:   "gemini-2.5-flash",
				APIKey:  config.Secret("test-key"),
			},
		},
	}
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*config.Config)
		wantErr bool
	}{
		{
			name:    "valid baseline config",
			mutate:  func(*config.Config) {},
			wantErr: false,
		},
		{
			name: "sibling directories sharing name prefix are allowed",
			mutate: func(c *config.Config) {
				root := filepath.Dir(c.Paths.IncomingDir)
				c.Paths.IncomingDir = filepath.Join(root, "in")
				c.Paths.OutputDir = filepath.Join(root, "incoming_out")
			},
			wantErr: false,
		},
		{
			name: "output_dir equals incoming_dir",
			mutate: func(c *config.Config) {
				c.Paths.OutputDir = c.Paths.IncomingDir
			},
			wantErr: true,
		},
		{
			name: "output_dir inside incoming_dir",
			mutate: func(c *config.Config) {
				c.Paths.OutputDir = filepath.Join(c.Paths.IncomingDir, "out")
			},
			wantErr: true,
		},
		{
			name: "archive_dir inside incoming_dir",
			mutate: func(c *config.Config) {
				c.Paths.ArchiveDir = filepath.Join(c.Paths.IncomingDir, "archive")
			},
			wantErr: true,
		},
		{
			name: "output_dir equals archive_dir",
			mutate: func(c *config.Config) {
				c.Paths.ArchiveDir = c.Paths.OutputDir
			},
			wantErr: true,
		},
		{
			name: "library_dir inside output_dir",
			mutate: func(c *config.Config) {
				c.Paths.LibraryDir = filepath.Join(c.Paths.OutputDir, "lib")
			},
			wantErr: true,
		},
		{
			name: "incoming_dir inside library_dir",
			mutate: func(c *config.Config) {
				c.Paths.IncomingDir = filepath.Join(c.Paths.LibraryDir, "incoming")
			},
			wantErr: true,
		},
		{
			name: "duplicates_dir inside library_dir",
			mutate: func(c *config.Config) {
				c.Paths.DuplicatesDir = filepath.Join(c.Paths.LibraryDir, "dups")
			},
			wantErr: true,
		},
		{
			name: "duplicates_dir without library_dir",
			mutate: func(c *config.Config) {
				c.Paths.LibraryDir = ""
				c.Paths.DuplicatesDir = filepath.Join(filepath.Dir(c.Paths.OutputDir), "dups")
			},
			wantErr: true,
		},
		{
			name: "unknown naming template tag",
			mutate: func(c *config.Config) {
				c.Naming.FilenameTemplate = "<album> (<bogus>)"
			},
			wantErr: true,
		},
		{
			name: "unclosed template bracket",
			mutate: func(c *config.Config) {
				c.Naming.ShelfTemplate = "<author>/<series"
			},
			wantErr: true,
		},
		{
			name: "slash in filename_template rejected",
			mutate: func(c *config.Config) {
				c.Naming.FilenameTemplate = "<author>/<album>"
			},
			wantErr: true,
		},
		{
			name: "illegal character in template literal",
			mutate: func(c *config.Config) {
				c.Naming.FilenameTemplate = "<album>: <year>"
			},
			wantErr: true,
		},
		{
			name: "auto_apply_threshold above 1.0",
			mutate: func(c *config.Config) {
				c.AI.AutoApplyThreshold = 1.05
			},
			wantErr: true,
		},
		{
			name: "auto_apply_threshold negative",
			mutate: func(c *config.Config) {
				c.AI.AutoApplyThreshold = -0.1
			},
			wantErr: true,
		},
		{
			name: "ai enabled local missing model",
			mutate: func(c *config.Config) {
				c.AI.Enabled = true
				c.AI.ActiveProvider = config.ProviderLocal
				c.AI.Local.Model = ""
			},
			wantErr: true,
		},
		{
			name: "ai enabled gemini missing api key",
			mutate: func(c *config.Config) {
				c.AI.Enabled = true
				c.AI.ActiveProvider = config.ProviderGemini
				c.AI.Gemini.APIKey = ""
			},
			wantErr: true,
		},
		{
			name: "ai fallback equals active provider",
			mutate: func(c *config.Config) {
				c.AI.Enabled = true
				c.AI.ActiveProvider = config.ProviderLocal
				c.AI.FallbackProvider = config.ProviderLocal
			},
			wantErr: true,
		},
		{
			name: "ai enabled with local primary and gemini fallback",
			mutate: func(c *config.Config) {
				c.AI.Enabled = true
				c.AI.ActiveProvider = config.ProviderLocal
				c.AI.FallbackProvider = config.ProviderGemini
			},
			wantErr: false,
		},
		{
			name: "zero ffmpeg workers rejected",
			mutate: func(c *config.Config) {
				c.Concurrency.FFmpegWorkers = 0
			},
			wantErr: true,
		},
		{
			name: "extract_covers without cover_dir rejected",
			mutate: func(c *config.Config) {
				c.Artwork.ExtractCovers = true
				c.Artwork.CoverDir = ""
			},
			wantErr: true,
		},
		{
			name: "invalid server port rejected",
			mutate: func(c *config.Config) {
				c.Server.Port = 70000
			},
			wantErr: true,
		},
		{
			name: "invalid log level rejected",
			mutate: func(c *config.Config) {
				c.LogLevel = "verbose"
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := validBaseConfig(t)
			tt.mutate(&cfg)

			err := cfg.Validate()
			if tt.wantErr {
				if err == nil {
					t.Fatal("Validate() = nil, want error")
				}
				if !errors.Is(err, config.ErrInvalidConfig) {
					t.Errorf("Validate() error %v does not wrap ErrInvalidConfig", err)
				}
			} else if err != nil {
				t.Fatalf("Validate() unexpected error: %v", err)
			}
		})
	}
}

func TestConfig_EnsureDirsRefusesToCreateLibraryDir(t *testing.T) {
	t.Parallel()

	cfg := validBaseConfig(t)
	// LibraryDir does not exist yet -> EnsureDirs must fail without creating it.
	if err := cfg.EnsureDirs(); err == nil {
		t.Fatal("EnsureDirs() succeeded with missing library_dir, want error")
	}
	if _, err := os.Stat(cfg.Paths.LibraryDir); !os.IsNotExist(err) {
		t.Fatalf("EnsureDirs() must not create library_dir, stat err=%v", err)
	}

	// Once library_dir exists, EnsureDirs succeeds and creates working dirs.
	if err := os.MkdirAll(cfg.Paths.LibraryDir, 0o755); err != nil {
		t.Fatalf("mkdir library_dir: %v", err)
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs() failed after creating library_dir: %v", err)
	}

	for _, dir := range []string{cfg.Paths.StateDir, cfg.Paths.IncomingDir, cfg.Paths.OutputDir, cfg.Paths.ArchiveDir} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Errorf("expected directory %q to exist (err=%v)", dir, err)
		}
	}
}
