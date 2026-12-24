package config_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/waywalkerxp/forgego/internal/config"
)

func TestSecretRedaction(t *testing.T) {
	t.Parallel()

	s := config.Secret("super-secret-token")
	if got := s.Value(); got != "super-secret-token" {
		t.Fatalf("Value() = %q, want raw secret", got)
	}
	if got := s.String(); got != "[REDACTED]" {
		t.Fatalf("String() = %q, want [REDACTED]", got)
	}
	if got := s.GoString(); got != "[REDACTED]" {
		t.Fatalf("GoString() = %q, want [REDACTED]", got)
	}

	rawJSON, err := json.Marshal(struct {
		Key config.Secret `json:"key"`
	}{Key: s})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(rawJSON), "super-secret-token") {
		t.Fatalf("json.Marshal leaked secret: %s", rawJSON)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	logger.Info("testing secret", "api_key", s)
	if strings.Contains(logBuf.String(), "super-secret-token") {
		t.Fatalf("slog leaked secret: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "[REDACTED]") {
		t.Fatalf("slog output missing [REDACTED]: %s", logBuf.String())
	}

	var empty config.Secret
	if !empty.IsEmpty() || empty.String() != "" {
		t.Fatalf("empty secret unexpected state: isEmpty=%v string=%q", empty.IsEmpty(), empty.String())
	}
}

func TestLoad_DefaultsWithoutConfigFile(t *testing.T) {
	emptyDir := t.TempDir()
	t.Setenv("FORGE_CONFIG", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("AUDIOBOOKSHELF_URL", "")
	t.Setenv("AUDIOBOOKSHELF_API_KEY", "")
	t.Setenv("AUDIOBOOKSHELF_LIBRARY_ID", "")

	cfg, err := config.Load(config.LoadOptions{
		SearchPaths: []string{emptyDir},
	})
	if err != nil {
		t.Fatalf("Load defaults failed: %v", err)
	}

	if cfg.ConfigFile != "" {
		t.Errorf("ConfigFile = %q, want empty", cfg.ConfigFile)
	}
	if cfg.AI.AutoApplyThreshold != 0.90 {
		t.Errorf("AutoApplyThreshold = %v, want 0.90", cfg.AI.AutoApplyThreshold)
	}
	if cfg.Encoding.MaxBitrateKbps != 64 {
		t.Errorf("MaxBitrateKbps = %d, want 64", cfg.Encoding.MaxBitrateKbps)
	}
	if cfg.Concurrency.FFmpegWorkers != 2 || cfg.Concurrency.IOWorkers != 4 || cfg.Concurrency.AIWorkers != 2 {
		t.Errorf("unexpected concurrency defaults: %+v", cfg.Concurrency)
	}
	if cfg.Server.Host != "127.0.0.1" || cfg.Server.Port != 8484 {
		t.Errorf("unexpected server defaults: %+v", cfg.Server)
	}
	if !strings.HasSuffix(cfg.EffectiveDBPath(), "forge.sqlite3") {
		t.Errorf("EffectiveDBPath = %q, want suffix forge.sqlite3", cfg.EffectiveDBPath())
	}
}

func TestLoad_YAMLAndTOML(t *testing.T) {
	base := t.TempDir()

	yamlContent := `
log_level: debug
paths:
  incoming_dir: ` + filepath.Join(base, "in") + `
  output_dir: ` + filepath.Join(base, "out") + `
  archive_dir: ` + filepath.Join(base, "archive") + `
  library_dir: ` + filepath.Join(base, "library") + `
  duplicates_dir: ` + filepath.Join(base, "dups") + `
  state_dir: ` + filepath.Join(base, "state") + `
concurrency:
  ffmpeg_workers: 3
  io_workers: 8
  ai_workers: 4
server:
  host: 0.0.0.0
  port: 9090
database:
  busy_timeout: 12s
ai:
  enabled: true
  active_provider: local
  fallback_provider: gemini
  auto_apply_threshold: 0.92
  request_timeout: 45s
  max_retries: 2
  local:
    base_url: http://127.0.0.1:11434/v1
    model: qwen2.5:14b
    api_key: local-key
  gemini:
    model: gemini-2.5-pro
    api_key: gemini-key
`
	tomlContent := `
log_level = "warn"

[paths]
incoming_dir = "` + filepath.ToSlash(filepath.Join(base, "in")) + `"
output_dir = "` + filepath.ToSlash(filepath.Join(base, "out")) + `"
archive_dir = "` + filepath.ToSlash(filepath.Join(base, "archive")) + `"
library_dir = "` + filepath.ToSlash(filepath.Join(base, "library")) + `"
state_dir = "` + filepath.ToSlash(filepath.Join(base, "state")) + `"

[concurrency]
ffmpeg_workers = 1
io_workers = 6
ai_workers = 3

[server]
host = "127.0.0.1"
port = 7777

[database]
busy_timeout = "8s"

[ai]
enabled = true
active_provider = "gemini"
auto_apply_threshold = 0.85
request_timeout = "30s"

[ai.gemini]
model = "gemini-2.5-flash"
api_key = "toml-gemini-key"
`

	yamlPath := filepath.Join(base, "config.yaml")
	tomlPath := filepath.Join(base, "config.toml")
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	if err := os.WriteFile(tomlPath, []byte(tomlContent), 0o600); err != nil {
		t.Fatalf("write toml: %v", err)
	}

	tests := []struct {
		name              string
		path              string
		wantLogLevel      string
		wantPort          int
		wantBusyTimeout   time.Duration
		wantProvider      string
		wantThreshold     float64
		wantGeminiKey     string
		wantFFmpegWorkers int
	}{
		{
			name:              "yaml dual provider config",
			path:              yamlPath,
			wantLogLevel:      "debug",
			wantPort:          9090,
			wantBusyTimeout:   12 * time.Second,
			wantProvider:      config.ProviderLocal,
			wantThreshold:     0.92,
			wantGeminiKey:     "gemini-key",
			wantFFmpegWorkers: 3,
		},
		{
			name:              "toml gemini config",
			path:              tomlPath,
			wantLogLevel:      "warn",
			wantPort:          7777,
			wantBusyTimeout:   8 * time.Second,
			wantProvider:      config.ProviderGemini,
			wantThreshold:     0.85,
			wantGeminiKey:     "toml-gemini-key",
			wantFFmpegWorkers: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := config.Load(config.LoadOptions{ConfigFile: tt.path})
			if err != nil {
				t.Fatalf("Load(%q) failed: %v", tt.path, err)
			}
			if cfg.LogLevel != tt.wantLogLevel {
				t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, tt.wantLogLevel)
			}
			if cfg.Server.Port != tt.wantPort {
				t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, tt.wantPort)
			}
			if cfg.Database.BusyTimeout != tt.wantBusyTimeout {
				t.Errorf("Database.BusyTimeout = %v, want %v", cfg.Database.BusyTimeout, tt.wantBusyTimeout)
			}
			if cfg.AI.ActiveProvider != tt.wantProvider {
				t.Errorf("AI.ActiveProvider = %q, want %q", cfg.AI.ActiveProvider, tt.wantProvider)
			}
			if cfg.AI.AutoApplyThreshold != tt.wantThreshold {
				t.Errorf("AI.AutoApplyThreshold = %v, want %v", cfg.AI.AutoApplyThreshold, tt.wantThreshold)
			}
			if cfg.AI.Gemini.APIKey.Value() != tt.wantGeminiKey {
				t.Errorf("AI.Gemini.APIKey = %q, want %q", cfg.AI.Gemini.APIKey.Value(), tt.wantGeminiKey)
			}
			if cfg.Concurrency.FFmpegWorkers != tt.wantFFmpegWorkers {
				t.Errorf("FFmpegWorkers = %d, want %d", cfg.Concurrency.FFmpegWorkers, tt.wantFFmpegWorkers)
			}
			if !cfg.CanShelve() {
				t.Error("expected CanShelve() == true")
			}
		})
	}
}

func TestLoad_PrecedenceAndEnvOverrides(t *testing.T) {
	base := t.TempDir()
	cfgPath := filepath.Join(base, "config.yaml")
	err := os.WriteFile(cfgPath, []byte(`
log_level: info
server:
  port: 8100
ai:
  enabled: true
  active_provider: gemini
  auto_apply_threshold: 0.80
  gemini:
    model: gemini-2.5-flash
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	t.Setenv("FORGE_SERVER_PORT", "8200")
	t.Setenv("FORGE_AI_AUTO_APPLY_THRESHOLD", "0.95")
	t.Setenv("GEMINI_API_KEY", "env-gemini-secret")
	t.Setenv("AUDIOBOOKSHELF_URL", "http://abs.local:13378")
	t.Setenv("AUDIOBOOKSHELF_API_KEY", "abs-secret")

	cfg, err := config.Load(config.LoadOptions{
		ConfigFile: cfgPath,
		BindHook: func(v *viper.Viper) error {
			// Simulate CLI flag overriding env var.
			v.Set("server.port", 8300)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.Server.Port != 8300 {
		t.Errorf("Server.Port = %d, want 8300 (flag override)", cfg.Server.Port)
	}
	if cfg.AI.AutoApplyThreshold != 0.95 {
		t.Errorf("AutoApplyThreshold = %v, want 0.95 (env override)", cfg.AI.AutoApplyThreshold)
	}
	if cfg.AI.Gemini.APIKey.Value() != "env-gemini-secret" {
		t.Errorf("Gemini APIKey = %q, want env fallback", cfg.AI.Gemini.APIKey.Value())
	}
	if !cfg.HasAudiobookshelf() {
		t.Error("expected HasAudiobookshelf() == true from env vars")
	}
}

func TestLoad_MissingExplicitFileReturnsError(t *testing.T) {
	t.Parallel()

	_, err := config.Load(config.LoadOptions{
		ConfigFile: filepath.Join(t.TempDir(), "does-not-exist.yaml"),
	})
	if err == nil {
		t.Fatal("expected error when explicit ConfigFile does not exist")
	}
}

func TestLoad_TildePathExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home directory configured in test environment")
	}

	base := t.TempDir()
	cfgPath := filepath.Join(base, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("paths:\n  state_dir: ~/forge-test-state\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := config.Load(config.LoadOptions{ConfigFile: cfgPath})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	want := filepath.Join(home, "forge-test-state")
	if cfg.Paths.StateDir != want {
		t.Errorf("StateDir = %q, want %q", cfg.Paths.StateDir, want)
	}
}
