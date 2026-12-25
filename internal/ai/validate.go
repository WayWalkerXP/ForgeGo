package ai

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

const (
	maxTagValueLen = 400
	maxCommentLen  = 4000
)

var (
	asinPattern = regexp.MustCompile(`^[A-Z0-9]{10}$`)
)

// ParseAndValidateProposal extracts JSON from rawText, decodes it into
// CleanProposal, and strictly enforces every schema and safety invariant.
func ParseAndValidateProposal(rawText string, req CleanRequest) (CleanProposal, error) {
	cleaned := extractJSONObject(rawText)
	if cleaned == "" {
		return CleanProposal{}, fmt.Errorf("%w: response did not contain a JSON object", ErrInvalidProposal)
	}

	// Decode with raw pointer check on confidence so missing confidence is caught explicitly.
	var wire struct {
		ForgeID    string           `json:"forge_id"`
		Confidence *float64         `json:"confidence"`
		Reasoning  string           `json:"reasoning"`
		Changes    ProposedMetadata `json:"changes"`
	}
	dec := json.NewDecoder(strings.NewReader(cleaned))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return CleanProposal{}, fmt.Errorf("%w: decoding JSON: %w", ErrInvalidProposal, err)
	}

	if wire.Confidence == nil {
		return CleanProposal{}, fmt.Errorf("%w: missing required field \"confidence\"", ErrInvalidProposal)
	}
	conf := *wire.Confidence
	if math.IsNaN(conf) || math.IsInf(conf, 0) || conf < 0.0 || conf > 1.0 {
		return CleanProposal{}, fmt.Errorf("%w: confidence %v out of range [0.0, 1.0]", ErrInvalidProposal, conf)
	}

	forgeID := strings.TrimSpace(wire.ForgeID)
	if forgeID == "" {
		forgeID = req.ForgeID
	} else if req.ForgeID != "" && forgeID != req.ForgeID {
		return CleanProposal{}, fmt.Errorf("%w: forge_id mismatch (got %q, want %q)", ErrInvalidProposal, forgeID, req.ForgeID)
	}

	proposal := CleanProposal{
		ForgeID:       forgeID,
		Confidence:    conf,
		Reasoning:     strings.TrimSpace(wire.Reasoning),
		Changes:       wire.Changes,
		PromptVersion: req.PromptVersion,
	}

	if err := validateAndSanitizeChanges(&proposal.Changes); err != nil {
		return CleanProposal{}, err
	}
	return proposal, nil
}

func validateAndSanitizeChanges(c *ProposedMetadata) error {
	checkRequiredNonBlank := func(name string, ptr *string) error {
		if ptr == nil {
			return nil
		}
		v := strings.TrimSpace(*ptr)
		if v == "" {
			return fmt.Errorf("%w: %s cannot be cleared to empty", ErrInvalidProposal, name)
		}
		if err := checkSafeTagString(name, v, true); err != nil {
			return err
		}
		*ptr = v
		return nil
	}

	checkOptional := func(name string, ptr *string, forbidSlash bool) error {
		if ptr == nil {
			return nil
		}
		v := strings.TrimSpace(*ptr)
		if v != "" {
			if err := checkSafeTagString(name, v, forbidSlash); err != nil {
				return err
			}
		}
		*ptr = v
		return nil
	}

	if err := checkRequiredNonBlank("author", c.Author); err != nil {
		return err
	}
	if err := checkRequiredNonBlank("title", c.Title); err != nil {
		return err
	}
	if err := checkRequiredNonBlank("album", c.Album); err != nil {
		return err
	}
	if err := checkOptional("subtitle", c.Subtitle, false); err != nil {
		return err
	}
	if err := checkOptional("series", c.Series, true); err != nil {
		return err
	}
	if err := checkOptional("series_index", c.SeriesIndex, true); err != nil {
		return err
	}
	if err := checkOptional("narrator", c.Narrator, true); err != nil {
		return err
	}
	if err := checkOptional("genre", c.Genre, false); err != nil {
		return err
	}
	if err := checkOptional("publisher", c.Publisher, false); err != nil {
		return err
	}
	if err := checkOptional("language", c.Language, true); err != nil {
		return err
	}

	if c.Comment != nil {
		v := strings.TrimSpace(*c.Comment)
		if v != "" {
			if err := checkSafeCommentString("comment", v); err != nil {
				return err
			}
		}
		*c.Comment = v
	}

	if c.AudibleASIN != nil {
		v := strings.ToUpper(strings.TrimSpace(*c.AudibleASIN))
		if v != "" && !asinPattern.MatchString(v) {
			return fmt.Errorf("%w: audible_asin %q must be 10 uppercase alphanumeric characters", ErrInvalidProposal, v)
		}
		*c.AudibleASIN = v
	}

	if c.Year != nil {
		y := *c.Year
		if y != 0 && (y < 1800 || y > 2100) {
			return fmt.Errorf("%w: year %d out of range [1800, 2100]", ErrInvalidProposal, y)
		}
	}

	return nil
}

func checkSafeTagString(field, val string, forbidPathSep bool) error {
	if len(val) > maxTagValueLen {
		return fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidProposal, field, maxTagValueLen)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: %s contains control character or newline", ErrInvalidProposal, field)
		}
	}
	if strings.Contains(val, "..") {
		return fmt.Errorf("%w: %s contains disallowed path sequence '..'", ErrInvalidProposal, field)
	}
	if forbidPathSep && (strings.ContainsRune(val, '/') || strings.ContainsRune(val, '\\')) {
		return fmt.Errorf("%w: %s contains disallowed path separator", ErrInvalidProposal, field)
	}
	return nil
}

func checkSafeCommentString(field, val string) error {
	if len(val) > maxCommentLen {
		return fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidProposal, field, maxCommentLen)
	}
	for _, r := range val {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f {
			return fmt.Errorf("%w: %s contains disallowed control character", ErrInvalidProposal, field)
		}
	}
	return nil
}

// extractJSONObject strips optional markdown fences or surrounding prose to locate the JSON object.
func extractJSONObject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			trimmed = trimmed[nl+1:]
		}
		if end := strings.LastIndex(trimmed, "```"); end >= 0 {
			trimmed = trimmed[:end]
		}
		trimmed = strings.TrimSpace(trimmed)
	}

	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start < 0 || end < start {
		return ""
	}
	return strings.TrimSpace(trimmed[start : end+1])
}
