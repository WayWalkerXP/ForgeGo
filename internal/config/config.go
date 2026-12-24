// Package config loads, merges, and validates forge application configuration.
//
// Configuration supports YAML and TOML files, environment variable overrides
// (prefixed with FORGE_), and caller-supplied flag overrides via Viper.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
)

const (
	// AppName is the canonical application name used in default paths and env prefixes.
	AppName = "forge"

	// DefaultShelfTemplate is the default directory hierarchy template for shelving.
	DefaultShelfTemplate = "<author>/<series>/<series_part> - <album>"
	// DefaultFilenameTemplate is the default output filename template.
	DefaultFilenameTemplate = "<album> (<year>) [<asin>]"

	// ProviderLocal identifies the OpenAI-compatible local AI provider.
	ProviderLocal = "local"
	// ProviderGemini identifies the Gemini API provider.
	ProviderGemini = "gemini"
)

// Secret wraps sensitive string values such as API keys so they are redacted
// when formatted, marshaled, or logged via slog.
type Secret string

// Value returns the underlying raw secret string.
func (s Secret) Value() string {
	return string(s)
}

// IsEmpty reports whether the secret contains no non-whitespace characters.
func (s Secret) IsEmpty() bool {
	return strings.TrimSpace(string(s)) == ""
}

// String implements fmt.Stringer with redaction.
func (s Secret) String() string {
	if s.IsEmpty() {
		return ""
	}
	return "[REDACTED]"
}

// GoString implements fmt.GoStringer with redaction.
func (s Secret) GoString() string {
	return s.String()
}

// LogValue implements slog.LogValuer with redaction.
func (s Secret) LogValue() slog.Value {
	return slog.StringValue(s.String())
}

// MarshalText implements encoding.TextMarshaler with redaction.
func (s Secret) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Secret) UnmarshalText(text []byte) error {
	*s = Secret(text)
	return nil
}

// Config is the validated root configuration for forge.
type Config struct {
	LogLevel       string               `mapstructure:"log_level"`
	Paths          PathsConfig          `mapstructure:"paths"`
	Naming         NamingConfig         `mapstructure:"naming"`
	Encoding       EncodingConfig       `mapstructure:"encoding"`
	Safety         SafetyConfig         `mapstructure:"safety"`
	Artwork        ArtworkConfig        `mapstructure:"artwork"`
	Concurrency    ConcurrencyConfig    `mapstructure:"concurrency"`
	Server         ServerConfig         `mapstructure:"server"`
	Database       DatabaseConfig       `mapstructure:"database"`
	Audible        AudibleConfig        `mapstructure:"audible"`
	AI             AIConfig             `mapstructure:"ai"`
	Audiobookshelf AudiobookshelfConfig `mapstructure:"audiobookshelf"`

	// ConfigFile records the resolved configuration file path if one was loaded.
	ConfigFile string `mapstructure:"-"`
}

// PathsConfig defines filesystem locations for pipeline stages and persistent state.
type PathsConfig struct {
	IncomingDir   string `mapstructure:"incoming_dir"`
	OutputDir     string `mapstructure:"output_dir"`
	ArchiveDir    string `mapstructure:"archive_dir"`
	LibraryDir    string `mapstructure:"library_dir"`
	DuplicatesDir string `mapstructure:"duplicates_dir"`
	StateDir      string `mapstructure:"state_dir"`
	DBPath        string `mapstructure:"db_path"`
	LogFile       string `mapstructure:"log_file"`
}

// NamingConfig defines directory and filename templates for pipeline outputs.
type NamingConfig struct {
	ShelfTemplate    string `mapstructure:"shelf_template"`
	FilenameTemplate string `mapstructure:"filename_template"`
}

// EncodingConfig defines audio conversion parameters.
type EncodingConfig struct {
	MaxBitrateKbps int    `mapstructure:"max_bitrate_kbps"`
	PreferredCodec string `mapstructure:"preferred_codec"`
	FallbackCodec  string `mapstructure:"fallback_codec"`
}

// SafetyConfig defines tag-writing and file-settling safeguards.
type SafetyConfig struct {
	SafeTagWrites bool    `mapstructure:"safe_tag_writes"`
	SettleSeconds float64 `mapstructure:"settle_seconds"`
	MinAgeSeconds float64 `mapstructure:"min_age_seconds"`
}

// ArtworkConfig controls cover extraction behavior.
type ArtworkConfig struct {
	ExtractCovers bool   `mapstructure:"extract_covers"`
	CoverDir      string `mapstructure:"cover_dir"`
}

// ConcurrencyConfig defines bounded worker limits for CPU and I/O/AI work.
type ConcurrencyConfig struct {
	FFmpegWorkers int `mapstructure:"ffmpeg_workers"`
	IOWorkers     int `mapstructure:"io_workers"`
	AIWorkers     int `mapstructure:"ai_workers"`
}

// ServerConfig defines local HTTP/SSE API server binding settings.
type ServerConfig struct {
	Host string `mapstructure:"host"`
	Port int    `mapstructure:"port"`
}

// DatabaseConfig defines SQLite runtime tuning options.
type DatabaseConfig struct {
	BusyTimeout time.Duration `mapstructure:"busy_timeout"`
}

// AudibleConfig controls external Audible catalogue lookups and SQLite caching.
type AudibleConfig struct {
	Enabled        bool          `mapstructure:"enabled"`
	Region         string        `mapstructure:"region"`
	CacheTTL       time.Duration `mapstructure:"cache_ttl"`
	RequestTimeout time.Duration `mapstructure:"request_timeout"`
}

// AIConfig defines dual-provider AI settings and auto-apply thresholds.
type AIConfig struct {
	Enabled            bool           `mapstructure:"enabled"`
	ActiveProvider     string         `mapstructure:"active_provider"`
	FallbackProvider   string         `mapstructure:"fallback_provider"`
	AutoApplyThreshold float64        `mapstructure:"auto_apply_threshold"`
	RequestTimeout     time.Duration  `mapstructure:"request_timeout"`
	MaxRetries         int            `mapstructure:"max_retries"`
	Local              LocalAIConfig  `mapstructure:"local"`
	Gemini             GeminiAIConfig `mapstructure:"gemini"`
}

// LocalAIConfig configures an OpenAI-compatible local inference endpoint.
type LocalAIConfig struct {
	BaseURL string `mapstructure:"base_url"`
	Model   string `mapstructure:"model"`
	APIKey  Secret `mapstructure:"api_key"`
}

// GeminiAIConfig configures the Gemini API adapter.
type GeminiAIConfig struct {
	BaseURL string `mapstructure:"base_url"`
	Model   string `mapstructure:"model"`
	APIKey  Secret `mapstructure:"api_key"`
}

// AudiobookshelfConfig holds optional read-only Audiobookshelf lookup settings.
type AudiobookshelfConfig struct {
	URL       string `mapstructure:"url"`
	APIKey    Secret `mapstructure:"api_key"`
	LibraryID string `mapstructure:"library_id"`
}

// LoadOptions customizes configuration loading.
type LoadOptions struct {
	// ConfigFile specifies an explicit config file path (YAML or TOML).
	// If non-empty and the file does not exist, Load returns an error.
	ConfigFile string
	// SearchPaths overrides the default config search directories when ConfigFile is empty.
	SearchPaths []string
	// SkipValidation disables semantic validation when true.
	SkipValidation bool
	// BindHook allows callers (such as Cobra commands) to bind flags or overrides
	// onto the Viper instance before unmarshaling.
	BindHook func(*viper.Viper) error
}

// CanShelve reports whether a library directory is configured.
func (c Config) CanShelve() bool {
	return c.Paths.LibraryDir != ""
}

// HasAudiobookshelf reports whether Audiobookshelf URL and API key are configured.
func (c Config) HasAudiobookshelf() bool {
	return strings.TrimSpace(c.Audiobookshelf.URL) != "" && !c.Audiobookshelf.APIKey.IsEmpty()
}

// EffectiveDuplicatesDir returns the duplicates directory for a given source directory.
func (c Config) EffectiveDuplicatesDir(sourceDir string) string {
	if c.Paths.DuplicatesDir != "" {
		return c.Paths.DuplicatesDir
	}
	return filepath.Join(sourceDir, "duplicates")
}

// EffectiveDBPath returns the resolved SQLite path, falling back to <state_dir>/forge.sqlite3.
func (c Config) EffectiveDBPath() string {
	if c.Paths.DBPath != "" {
		return c.Paths.DBPath
	}
	return filepath.Join(c.Paths.StateDir, "forge.sqlite3")
}

// ListenAddr returns the host:port address for the HTTP API server.
func (c Config) ListenAddr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.Port)
}

// Load reads configuration from file (if found), environment variables, and
// optional bind hooks, then normalizes paths and validates the resulting Config.
func Load(opts LoadOptions) (Config, error) {
	v := viper.New()
	setDefaults(v)

	v.SetEnvPrefix(strings.ToUpper(AppName))
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()

	cfgFile := strings.TrimSpace(opts.ConfigFile)
	if cfgFile == "" {
		cfgFile = strings.TrimSpace(os.Getenv("FORGE_CONFIG"))
	}

	if cfgFile != "" {
		expanded, err := expandPath(cfgFile)
		if err != nil {
			return Config{}, fmt.Errorf("expanding config file path: %w", err)
		}
		v.SetConfigFile(expanded)
		if err := v.ReadInConfig(); err != nil {
			return Config{}, fmt.Errorf("reading config file %q: %w", expanded, err)
		}
	} else {
		v.SetConfigName("config")
		for _, dir := range resolveSearchPaths(opts.SearchPaths) {
			v.AddConfigPath(dir)
		}
		if err := v.ReadInConfig(); err != nil {
			var notFound viper.ConfigFileNotFoundError
			if !errors.As(err, &notFound) {
				return Config{}, fmt.Errorf("reading discovered config file: %w", err)
			}
		}
	}

	if opts.BindHook != nil {
		if err := opts.BindHook(v); err != nil {
			return Config{}, fmt.Errorf("applying config overrides: %w", err)
		}
	}

	var cfg Config
	decodeHook := mapstructure.ComposeDecodeHookFunc(
		mapstructure.StringToTimeDurationHookFunc(),
		mapstructure.TextUnmarshallerHookFunc(),
	)
	if err := v.Unmarshal(&cfg, viper.DecodeHook(decodeHook)); err != nil {
		return Config{}, fmt.Errorf("unmarshaling config: %w", err)
	}

	if used := v.ConfigFileUsed(); used != "" {
		if abs, err := filepath.Abs(used); err == nil {
			cfg.ConfigFile = abs
		} else {
			cfg.ConfigFile = used
		}
	}

	applyFallbackEnvSecrets(&cfg)

	if err := normalize(&cfg); err != nil {
		return Config{}, fmt.Errorf("normalizing config: %w", err)
	}

	if !opts.SkipValidation {
		if err := cfg.Validate(); err != nil {
			return Config{}, err
		}
	}

	return cfg, nil
}

func setDefaults(v *viper.Viper) {
	home, _ := os.UserHomeDir()
	defaultStateDir := filepath.Join(home, ".local", "share", AppName)
	if home == "" {
		defaultStateDir = filepath.Join(".", ".forge")
	}

	v.SetDefault("log_level", "info")

	v.SetDefault("paths.incoming_dir", "")
	v.SetDefault("paths.output_dir", "")
	v.SetDefault("paths.archive_dir", "")
	v.SetDefault("paths.library_dir", "")
	v.SetDefault("paths.duplicates_dir", "")
	v.SetDefault("paths.state_dir", defaultStateDir)
	v.SetDefault("paths.db_path", "")
	v.SetDefault("paths.log_file", "")

	v.SetDefault("naming.shelf_template", DefaultShelfTemplate)
	v.SetDefault("naming.filename_template", DefaultFilenameTemplate)

	v.SetDefault("encoding.max_bitrate_kbps", 64)
	v.SetDefault("encoding.preferred_codec", "libfdk_aac")
	v.SetDefault("encoding.fallback_codec", "aac")

	v.SetDefault("safety.safe_tag_writes", true)
	v.SetDefault("safety.settle_seconds", 5.0)
	v.SetDefault("safety.min_age_seconds", 120.0)

	v.SetDefault("artwork.extract_covers", false)
	v.SetDefault("artwork.cover_dir", "")

	v.SetDefault("concurrency.ffmpeg_workers", 2)
	v.SetDefault("concurrency.io_workers", 4)
	v.SetDefault("concurrency.ai_workers", 2)

	v.SetDefault("server.host", "127.0.0.1")
	v.SetDefault("server.port", 8484)

	v.SetDefault("database.busy_timeout", 5*time.Second)

	v.SetDefault("audible.enabled", true)
	v.SetDefault("audible.region", "us")
	v.SetDefault("audible.cache_ttl", 30*24*time.Hour)
	v.SetDefault("audible.request_timeout", 15*time.Second)

	v.SetDefault("ai.enabled", false)
	v.SetDefault("ai.active_provider", ProviderLocal)
	v.SetDefault("ai.fallback_provider", "")
	v.SetDefault("ai.auto_apply_threshold", 0.90)
	v.SetDefault("ai.request_timeout", 60*time.Second)
	v.SetDefault("ai.max_retries", 1)
	v.SetDefault("ai.local.base_url", "http://127.0.0.1:11434/v1")
	v.SetDefault("ai.local.model", "")
	v.SetDefault("ai.local.api_key", "")
	v.SetDefault("ai.gemini.base_url", "https://generativelanguage.googleapis.com")
	v.SetDefault("ai.gemini.model", "gemini-2.5-flash")
	v.SetDefault("ai.gemini.api_key", "")

	v.SetDefault("audiobookshelf.url", "")
	v.SetDefault("audiobookshelf.api_key", "")
	v.SetDefault("audiobookshelf.library_id", "")
}

func resolveSearchPaths(override []string) []string {
	if len(override) > 0 {
		return override
	}
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".config", AppName))
	}
	paths = append(paths, ".")
	return paths
}

func applyFallbackEnvSecrets(cfg *Config) {
	if cfg.AI.Gemini.APIKey.IsEmpty() {
		if key := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); key != "" {
			cfg.AI.Gemini.APIKey = Secret(key)
		}
	}
	if strings.TrimSpace(cfg.Audiobookshelf.URL) == "" {
		if u := strings.TrimSpace(os.Getenv("AUDIOBOOKSHELF_URL")); u != "" {
			cfg.Audiobookshelf.URL = u
		}
	}
	if cfg.Audiobookshelf.APIKey.IsEmpty() {
		if key := strings.TrimSpace(os.Getenv("AUDIOBOOKSHELF_API_KEY")); key != "" {
			cfg.Audiobookshelf.APIKey = Secret(key)
		}
	}
	if strings.TrimSpace(cfg.Audiobookshelf.LibraryID) == "" {
		if id := strings.TrimSpace(os.Getenv("AUDIOBOOKSHELF_LIBRARY_ID")); id != "" {
			cfg.Audiobookshelf.LibraryID = id
		}
	}
}

func normalize(cfg *Config) error {
	cfg.LogLevel = strings.ToLower(strings.TrimSpace(cfg.LogLevel))
	cfg.Naming.ShelfTemplate = strings.TrimSpace(cfg.Naming.ShelfTemplate)
	cfg.Naming.FilenameTemplate = strings.TrimSpace(cfg.Naming.FilenameTemplate)
	cfg.Encoding.PreferredCodec = strings.TrimSpace(cfg.Encoding.PreferredCodec)
	cfg.Encoding.FallbackCodec = strings.TrimSpace(cfg.Encoding.FallbackCodec)
	cfg.Server.Host = strings.TrimSpace(cfg.Server.Host)
	cfg.Audible.Region = strings.ToLower(strings.TrimSpace(cfg.Audible.Region))
	cfg.AI.ActiveProvider = strings.ToLower(strings.TrimSpace(cfg.AI.ActiveProvider))
	cfg.AI.FallbackProvider = strings.ToLower(strings.TrimSpace(cfg.AI.FallbackProvider))
	cfg.AI.Local.BaseURL = strings.TrimSpace(cfg.AI.Local.BaseURL)
	cfg.AI.Local.Model = strings.TrimSpace(cfg.AI.Local.Model)
	cfg.AI.Gemini.BaseURL = strings.TrimSpace(cfg.AI.Gemini.BaseURL)
	cfg.AI.Gemini.Model = strings.TrimSpace(cfg.AI.Gemini.Model)
	cfg.Audiobookshelf.URL = strings.TrimSpace(cfg.Audiobookshelf.URL)
	cfg.Audiobookshelf.LibraryID = strings.TrimSpace(cfg.Audiobookshelf.LibraryID)

	pathFields := []*string{
		&cfg.Paths.IncomingDir,
		&cfg.Paths.OutputDir,
		&cfg.Paths.ArchiveDir,
		&cfg.Paths.LibraryDir,
		&cfg.Paths.DuplicatesDir,
		&cfg.Paths.StateDir,
		&cfg.Paths.LogFile,
		&cfg.Artwork.CoverDir,
	}
	for _, field := range pathFields {
		norm, err := normalizePath(*field)
		if err != nil {
			return err
		}
		*field = norm
	}

	dbPath := strings.TrimSpace(cfg.Paths.DBPath)
	if dbPath == "" {
		cfg.Paths.DBPath = filepath.Join(cfg.Paths.StateDir, "forge.sqlite3")
	} else if dbPath == ":memory:" || strings.HasPrefix(dbPath, "file:") {
		cfg.Paths.DBPath = dbPath
	} else {
		norm, err := normalizePath(dbPath)
		if err != nil {
			return err
		}
		cfg.Paths.DBPath = norm
	}

	return nil
}

func normalizePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	expanded, err := expandPath(trimmed)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolving absolute path for %q: %w", raw, err)
	}
	return filepath.Clean(abs), nil
}

func expandPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolving home directory for %q: %w", p, err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}
