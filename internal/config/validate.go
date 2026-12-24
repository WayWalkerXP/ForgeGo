package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidConfig indicates one or more configuration validation failures.
var ErrInvalidConfig = errors.New("invalid configuration")

var validTemplateTags = map[string]struct{}{
	"author":      {},
	"album":       {},
	"title":       {},
	"subtitle":    {},
	"series":      {},
	"series_part": {},
	"narrator":    {},
	"asin":        {},
	"year":        {},
	"publisher":   {},
	"language":    {},
	"genre":       {},
}

var validLogLevels = map[string]struct{}{
	"debug": {},
	"info":  {},
	"warn":  {},
	"error": {},
}

var validAudibleRegions = map[string]struct{}{
	"us": {},
	"uk": {},
	"au": {},
	"ca": {},
}

// Validate checks configuration values, bounds, templates, AI provider settings,
// and directory loop-guard invariants without mutating the filesystem.
func (c Config) Validate() error {
	var errs []error

	if _, ok := validLogLevels[c.LogLevel]; !ok {
		errs = append(errs, fmt.Errorf("log_level must be one of debug, info, warn, error (got %q)", c.LogLevel))
	}

	if err := c.validatePaths(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateNaming(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateEncoding(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateSafety(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateArtwork(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateConcurrency(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateServer(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateDatabase(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateAudible(); err != nil {
		errs = append(errs, err)
	}
	if err := c.validateAI(); err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, errors.Join(errs...))
	}
	return nil
}

// EnsureDirs creates required state and pipeline working directories on disk.
// It deliberately refuses to create library_dir so a typo fails loudly rather
// than creating a parallel library beside the real one.
func (c Config) EnsureDirs() error {
	toCreate := []struct {
		label string
		path  string
	}{
		{"paths.state_dir", c.Paths.StateDir},
		{"paths.incoming_dir", c.Paths.IncomingDir},
		{"paths.output_dir", c.Paths.OutputDir},
		{"paths.archive_dir", c.Paths.ArchiveDir},
		{"artwork.cover_dir", c.Artwork.CoverDir},
	}

	for _, item := range toCreate {
		if item.path == "" {
			continue
		}
		if err := os.MkdirAll(item.path, 0o755); err != nil {
			return fmt.Errorf("creating %s at %q: %w", item.label, item.path, err)
		}
	}

	if c.Paths.LogFile != "" {
		logDir := filepath.Dir(c.Paths.LogFile)
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			return fmt.Errorf("creating log directory %q: %w", logDir, err)
		}
	}

	if c.Paths.DBPath != "" && c.Paths.DBPath != ":memory:" && !strings.HasPrefix(c.Paths.DBPath, "file:") {
		dbDir := filepath.Dir(c.Paths.DBPath)
		if err := os.MkdirAll(dbDir, 0o755); err != nil {
			return fmt.Errorf("creating database directory %q: %w", dbDir, err)
		}
	}

	if c.Paths.LibraryDir != "" {
		info, err := os.Stat(c.Paths.LibraryDir)
		if err != nil {
			return fmt.Errorf("paths.library_dir %q does not exist (forge will not auto-create it): %w", c.Paths.LibraryDir, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("paths.library_dir %q is not a directory", c.Paths.LibraryDir)
		}
	}

	return nil
}

func (c Config) validatePaths() error {
	var errs []error

	if c.Paths.StateDir == "" {
		errs = append(errs, errors.New("paths.state_dir must not be empty"))
	}

	incoming := c.Paths.IncomingDir
	output := c.Paths.OutputDir
	archive := c.Paths.ArchiveDir
	library := c.Paths.LibraryDir
	duplicates := c.Paths.DuplicatesDir

	// Directory-level loop guards: prevent forge from discovering and
	// reprocessing its own outputs or archived originals.
	if incoming != "" {
		for _, pair := range []struct {
			name string
			dir  string
		}{
			{"paths.output_dir", output},
			{"paths.archive_dir", archive},
		} {
			if pair.dir == "" {
				continue
			}
			if samePath(pair.dir, incoming) {
				errs = append(errs, fmt.Errorf("%s must not be the same as paths.incoming_dir", pair.name))
			} else if isSubpath(incoming, pair.dir) {
				errs = append(errs, fmt.Errorf("%s (%q) must not be inside paths.incoming_dir (%q)", pair.name, pair.dir, incoming))
			}
		}
	}

	if output != "" && archive != "" && samePath(output, archive) {
		errs = append(errs, errors.New("paths.output_dir and paths.archive_dir must be different"))
	}

	if library == "" {
		if duplicates != "" {
			errs = append(errs, errors.New("paths.duplicates_dir requires paths.library_dir to be set"))
		}
	} else {
		for _, pair := range []struct {
			name string
			dir  string
		}{
			{"paths.incoming_dir", incoming},
			{"paths.output_dir", output},
			{"paths.archive_dir", archive},
		} {
			if pair.dir != "" && samePath(library, pair.dir) {
				errs = append(errs, fmt.Errorf("paths.library_dir must not be the same as %s", pair.name))
			}
		}

		for _, pair := range []struct {
			name string
			dir  string
		}{
			{"paths.incoming_dir", incoming},
			{"paths.output_dir", output},
		} {
			if pair.dir == "" {
				continue
			}
			if isSubpath(pair.dir, library) {
				errs = append(errs, fmt.Errorf("paths.library_dir (%q) must not be inside %s (%q)", library, pair.name, pair.dir))
			}
			if isSubpath(library, pair.dir) {
				errs = append(errs, fmt.Errorf("%s (%q) must not be inside paths.library_dir (%q)", pair.name, pair.dir, library))
			}
		}

		if duplicates != "" && (samePath(duplicates, library) || isSubpath(library, duplicates)) {
			errs = append(errs, errors.New("paths.duplicates_dir must not be equal to or inside paths.library_dir"))
		}
	}

	return errors.Join(errs...)
}

func (c Config) validateNaming() error {
	var errs []error
	if err := validateTemplate("naming.shelf_template", c.Naming.ShelfTemplate, true); err != nil {
		errs = append(errs, err)
	}
	if err := validateTemplate("naming.filename_template", c.Naming.FilenameTemplate, false); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func validateTemplate(field, tmpl string, allowSlash bool) error {
	if tmpl == "" {
		return fmt.Errorf("%s must not be empty", field)
	}

	inTag := false
	tagStart := -1
	tagCount := 0
	var literalBuilder strings.Builder

	for i := 0; i < len(tmpl); i++ {
		ch := tmpl[i]
		switch ch {
		case '<':
			if inTag {
				return fmt.Errorf("%s contains nested '<' at position %d", field, i)
			}
			inTag = true
			tagStart = i + 1
		case '>':
			if !inTag {
				return fmt.Errorf("%s contains unmatched '>' at position %d", field, i)
			}
			tagName := tmpl[tagStart:i]
			if _, ok := validTemplateTags[tagName]; !ok {
				return fmt.Errorf("%s contains unknown template tag <%s>", field, tagName)
			}
			tagCount++
			inTag = false
		default:
			if !inTag {
				if !allowSlash && ch == '/' {
					return fmt.Errorf("%s must not contain path separator '/'", field)
				}
				if isIllegalTemplateChar(ch) {
					return fmt.Errorf("%s contains illegal character %q", field, ch)
				}
				literalBuilder.WriteByte(ch)
			}
		}
	}

	if inTag {
		return fmt.Errorf("%s contains unclosed '<'", field)
	}
	if tagCount == 0 && strings.TrimSpace(literalBuilder.String()) == "" {
		return fmt.Errorf("%s must contain at least one tag or non-empty literal", field)
	}
	return nil
}

func isIllegalTemplateChar(ch byte) bool {
	if ch < 0x20 || ch == 0x7f {
		return true
	}
	switch ch {
	case '\\', ':', '*', '?', '"', '|':
		return true
	default:
		return false
	}
}

func (c Config) validateEncoding() error {
	var errs []error
	if c.Encoding.MaxBitrateKbps <= 0 {
		errs = append(errs, errors.New("encoding.max_bitrate_kbps must be greater than zero"))
	}
	if c.Encoding.PreferredCodec == "" {
		errs = append(errs, errors.New("encoding.preferred_codec must not be empty"))
	}
	if c.Encoding.FallbackCodec == "" {
		errs = append(errs, errors.New("encoding.fallback_codec must not be empty"))
	}
	return errors.Join(errs...)
}

func (c Config) validateSafety() error {
	var errs []error
	if c.Safety.SettleSeconds < 0 {
		errs = append(errs, errors.New("safety.settle_seconds must not be negative"))
	}
	if c.Safety.MinAgeSeconds < 0 {
		errs = append(errs, errors.New("safety.min_age_seconds must not be negative"))
	}
	return errors.Join(errs...)
}

func (c Config) validateArtwork() error {
	if c.Artwork.ExtractCovers && c.Artwork.CoverDir == "" {
		return errors.New("artwork.cover_dir is required when artwork.extract_covers is true")
	}
	return nil
}

func (c Config) validateConcurrency() error {
	var errs []error
	if c.Concurrency.FFmpegWorkers < 1 {
		errs = append(errs, errors.New("concurrency.ffmpeg_workers must be at least 1"))
	}
	if c.Concurrency.IOWorkers < 1 {
		errs = append(errs, errors.New("concurrency.io_workers must be at least 1"))
	}
	if c.Concurrency.AIWorkers < 1 {
		errs = append(errs, errors.New("concurrency.ai_workers must be at least 1"))
	}
	return errors.Join(errs...)
}

func (c Config) validateServer() error {
	var errs []error
	if c.Server.Host == "" {
		errs = append(errs, errors.New("server.host must not be empty"))
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		errs = append(errs, fmt.Errorf("server.port must be between 1 and 65535 (got %d)", c.Server.Port))
	}
	return errors.Join(errs...)
}

func (c Config) validateDatabase() error {
	if c.Database.BusyTimeout < 0 {
		return errors.New("database.busy_timeout must not be negative")
	}
	return nil
}

func (c Config) validateAudible() error {
	var errs []error
	if c.Audible.Region != "" {
		if _, ok := validAudibleRegions[c.Audible.Region]; !ok {
			errs = append(errs, fmt.Errorf("audible.region must be one of us, uk, au, ca (got %q)", c.Audible.Region))
		}
	}
	if c.Audible.CacheTTL < 0 {
		errs = append(errs, errors.New("audible.cache_ttl must not be negative"))
	}
	if c.Audible.RequestTimeout < 0 {
		errs = append(errs, errors.New("audible.request_timeout must not be negative"))
	}
	return errors.Join(errs...)
}

func (c Config) validateAI() error {
	var errs []error

	if c.AI.AutoApplyThreshold < 0.0 || c.AI.AutoApplyThreshold > 1.0 {
		errs = append(errs, fmt.Errorf("ai.auto_apply_threshold must be between 0.0 and 1.0 (got %v)", c.AI.AutoApplyThreshold))
	}
	if c.AI.RequestTimeout <= 0 {
		errs = append(errs, errors.New("ai.request_timeout must be greater than zero"))
	}
	if c.AI.MaxRetries < 0 {
		errs = append(errs, errors.New("ai.max_retries must not be negative"))
	}

	if c.AI.ActiveProvider != "" && !isValidProvider(c.AI.ActiveProvider) {
		errs = append(errs, fmt.Errorf("ai.active_provider must be %q or %q (got %q)", ProviderLocal, ProviderGemini, c.AI.ActiveProvider))
	}
	if c.AI.FallbackProvider != "" {
		if !isValidProvider(c.AI.FallbackProvider) {
			errs = append(errs, fmt.Errorf("ai.fallback_provider must be empty, %q, or %q (got %q)", ProviderLocal, ProviderGemini, c.AI.FallbackProvider))
		} else if c.AI.FallbackProvider == c.AI.ActiveProvider {
			errs = append(errs, errors.New("ai.fallback_provider must differ from ai.active_provider"))
		}
	}

	if c.AI.Enabled {
		if c.AI.ActiveProvider == "" {
			errs = append(errs, errors.New("ai.active_provider is required when ai.enabled is true"))
		} else if err := c.validateProviderConfig(c.AI.ActiveProvider); err != nil {
			errs = append(errs, err)
		}
		if c.AI.FallbackProvider != "" {
			if err := c.validateProviderConfig(c.AI.FallbackProvider); err != nil {
				errs = append(errs, fmt.Errorf("fallback provider: %w", err))
			}
		}
	}

	return errors.Join(errs...)
}

func (c Config) validateProviderConfig(provider string) error {
	switch provider {
	case ProviderLocal:
		var errs []error
		if c.AI.Local.BaseURL == "" {
			errs = append(errs, errors.New("ai.local.base_url is required for local AI provider"))
		}
		if c.AI.Local.Model == "" {
			errs = append(errs, errors.New("ai.local.model is required for local AI provider"))
		}
		return errors.Join(errs...)
	case ProviderGemini:
		var errs []error
		if c.AI.Gemini.BaseURL == "" {
			errs = append(errs, errors.New("ai.gemini.base_url is required for gemini AI provider"))
		}
		if c.AI.Gemini.Model == "" {
			errs = append(errs, errors.New("ai.gemini.model is required for gemini AI provider"))
		}
		if c.AI.Gemini.APIKey.IsEmpty() {
			errs = append(errs, errors.New("ai.gemini.api_key (or GEMINI_API_KEY) is required for gemini AI provider"))
		}
		return errors.Join(errs...)
	default:
		return fmt.Errorf("unknown AI provider %q", provider)
	}
}

func isValidProvider(p string) bool {
	return p == ProviderLocal || p == ProviderGemini
}

func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func isSubpath(parent, child string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
