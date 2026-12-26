// Package pipeline implements forge's deterministic audiobook processing stages:
// archive extraction, scanning, settling, probing, conversion, tagging,
// collision-safe atomic shelving, duplicate FORGE_ID conflict detection, and
// operation rollback.
package pipeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/media"
)

const maxComponentBytes = 255

var (
	// ErrEmptyRenderedName is returned when a naming template renders completely empty.
	ErrEmptyRenderedName = errors.New("rendered filename is empty")

	windowsReserved = map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
		"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
		"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	}

	multiSpaceRe = regexp.MustCompile(`\s{2,}`)
	orphanLeadRe = regexp.MustCompile(`^[\s\-–—:,;._]+`)
	orphanTailRe = regexp.MustCompile(`[\s\-–—:,;._]+$`)
)

// SanitizeComponent normalizes a single path component so it is safe on Linux,
// macOS, Windows, and SMB shares.
func SanitizeComponent(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}

	cleaned := multiSpaceRe.ReplaceAllString(strings.TrimSpace(b.String()), " ")
	cleaned = strings.TrimRight(cleaned, ". ")
	cleaned = strings.TrimLeft(cleaned, ". ")
	if cleaned == "" {
		return ""
	}

	upper := strings.ToUpper(cleaned)
	if dot := strings.IndexByte(upper, '.'); dot >= 0 {
		upper = upper[:dot]
	}
	if _, reserved := windowsReserved[upper]; reserved {
		cleaned += "_"
	}

	// Enforce 255-byte component limit without slicing mid-rune.
	for len(cleaned) > maxComponentBytes {
		runes := []rune(cleaned)
		cleaned = strings.TrimRight(string(runes[:len(runes)-1]), ". ")
	}
	return cleaned
}

// FormatSeriesPart zero-pads integer series parts to two digits (e.g. "1" -> "01", "1.5" -> "01.5").
func FormatSeriesPart(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if n, err := strconv.Atoi(trimmed); err == nil && n >= 0 {
		return fmt.Sprintf("%02d", n)
	}
	if whole, frac, ok := strings.Cut(trimmed, "."); ok {
		if n, err := strconv.Atoi(whole); err == nil && n >= 0 {
			return fmt.Sprintf("%02d.%s", n, frac)
		}
	}
	return trimmed
}

// RenderFilename renders filenameTmpl with meta and appends ext (e.g. ".m4b").
func RenderFilename(filenameTmpl string, meta media.Metadata, ext string) (string, error) {
	vals := templateValues(meta)
	rendered := SanitizeComponent(renderSegment(filenameTmpl, vals))
	if rendered == "" {
		return "", fmt.Errorf("%w: template %q produced no characters", ErrEmptyRenderedName, filenameTmpl)
	}
	if ext != "" && !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	maxStem := maxComponentBytes - len(ext) - 6 // room for " (999)" collision suffix
	for len(rendered) > maxStem && len(rendered) > 1 {
		runes := []rune(rendered)
		rendered = strings.TrimRight(string(runes[:len(runes)-1]), ". ")
	}
	return rendered + ext, nil
}

// FormatShelfSuffix normalizes an optional folder disambiguator (e.g. "Ray Porter" ->
// "(Ray Porter)", "[B01L082SCI]" -> "[B01L082SCI]") so it is path-safe and consistently delimited.
func FormatShelfSuffix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) >= 2 && trimmed[0] == '(' && trimmed[len(trimmed)-1] == ')' {
		inner := SanitizeComponent(trimmed[1 : len(trimmed)-1])
		if inner == "" {
			return ""
		}
		return "(" + inner + ")"
	}
	if len(trimmed) >= 2 && trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']' {
		inner := SanitizeComponent(trimmed[1 : len(trimmed)-1])
		if inner == "" {
			return ""
		}
		return "[" + inner + "]"
	}
	cleaned := SanitizeComponent(trimmed)
	if cleaned == "" {
		return ""
	}
	return "(" + cleaned + ")"
}

// RenderShelfPath builds the full target path under root using shelfTmpl and filenameTmpl.
// Empty directory segments (such as <series> on standalone books) are omitted cleanly.
func RenderShelfPath(root, shelfTmpl, filenameTmpl string, meta media.Metadata, ext string) (string, error) {
	return RenderShelfPathWithSuffix(root, shelfTmpl, filenameTmpl, meta, "", ext)
}

// RenderShelfPathWithSuffix builds the full target path under root using shelfTmpl and
// filenameTmpl, appending a normalized shelfSuffix to the leaf book directory so each
// edition/book keeps its own dedicated ABS folder (strictly one .m4b per folder).
func RenderShelfPathWithSuffix(root, shelfTmpl, filenameTmpl string, meta media.Metadata, shelfSuffix, ext string) (string, error) {
	vals := templateValues(meta)
	parts := []string{root}

	for _, seg := range strings.Split(shelfTmpl, "/") {
		rendered := SanitizeComponent(renderSegment(seg, vals))
		if rendered == "" {
			continue
		}
		parts = append(parts, rendered)
	}

	if formatted := FormatShelfSuffix(shelfSuffix); formatted != "" {
		hasTitleSeg := strings.Contains(shelfTmpl, "<album>") || strings.Contains(shelfTmpl, "<title>")
		if len(parts) > 1 && hasTitleSeg {
			parts[len(parts)-1] = SanitizeComponent(parts[len(parts)-1] + " " + formatted)
		} else {
			bookDir := strings.TrimSpace(meta.EffectiveTitle() + " " + formatted)
			if cleanDir := SanitizeComponent(bookDir); cleanDir != "" {
				parts = append(parts, cleanDir)
			}
		}
	}

	filename, err := RenderFilename(filenameTmpl, meta, ext)
	if err != nil {
		return "", err
	}
	parts = append(parts, filename)
	return filepath.Join(parts...), nil
}

// CollisionSafePath returns path if unused (case-insensitively on disk and in reserved),
// otherwise appends " (2)", " (3)", ... up to " (999)".
func CollisionSafePath(path string, reserved map[string]struct{}) (string, error) {
	parent := filepath.Dir(path)
	siblings := make(map[string]struct{})
	if entries, err := os.ReadDir(parent); err == nil {
		for _, e := range entries {
			siblings[strings.ToLower(e.Name())] = struct{}{}
		}
	}

	reservedFolded := make(map[string]struct{})
	for cand := range reserved {
		if filepath.Clean(filepath.Dir(cand)) == filepath.Clean(parent) {
			reservedFolded[strings.ToLower(filepath.Base(cand))] = struct{}{}
		}
	}

	isTaken := func(candidate string) bool {
		base := strings.ToLower(filepath.Base(candidate))
		if _, ok := siblings[base]; ok {
			return true
		}
		if _, ok := reservedFolded[base]; ok {
			return true
		}
		return false
	}

	if !isTaken(path) {
		return path, nil
	}

	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(filepath.Base(path), ext)
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		stem = filepath.Base(path)
		ext = ""
	}

	for i := 2; i < 1000; i++ {
		cand := filepath.Join(parent, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if !isTaken(cand) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("could not find collision-free filename near %q", path)
}

func templateValues(meta media.Metadata) map[string]string {
	yearStr := ""
	if meta.Year != nil && *meta.Year > 0 {
		yearStr = strconv.Itoa(*meta.Year)
	}
	album := meta.EffectiveTitle()
	title := meta.Title
	if title == "" {
		title = album
	}
	return map[string]string{
		"author":      meta.EffectiveAuthor(),
		"album":       album,
		"title":       title,
		"subtitle":    meta.Subtitle,
		"series":      meta.Series,
		"series_part": FormatSeriesPart(meta.SeriesIndex),
		"narrator":    meta.Narrator,
		"asin":        meta.AudibleASIN,
		"year":        yearStr,
		"publisher":   meta.Publisher,
		"language":    meta.Language,
		"genre":       meta.Genre,
	}
}

// renderSegment expands <tag> placeholders while dropping empty bracketed runs
// like "(<year>)" or "[<asin>]" and orphaned glue around missing tags.
func renderSegment(seg string, vals map[string]string) string {
	var out strings.Builder
	i := 0
	for i < len(seg) {
		ch := seg[i]
		if ch == '(' || ch == '[' {
			closeCh := byte(')')
			if ch == '[' {
				closeCh = ']'
			}
			end := strings.IndexByte(seg[i+1:], closeCh)
			if end >= 0 {
				inner := seg[i+1 : i+1+end]
				expanded, hasTag, anyNonEmpty := expandTags(inner, vals)
				if !hasTag || anyNonEmpty {
					expanded = strings.TrimSpace(expanded)
					if expanded != "" {
						out.WriteByte(ch)
						out.WriteString(expanded)
						out.WriteByte(closeCh)
					}
				}
				i += end + 2
				continue
			}
		}
		if ch == '<' {
			end := strings.IndexByte(seg[i+1:], '>')
			if end >= 0 {
				tagName := seg[i+1 : i+1+end]
				val := strings.TrimSpace(vals[tagName])
				if val != "" {
					out.WriteString(val)
				}
				i += end + 2
				continue
			}
		}
		out.WriteByte(ch)
		i++
	}

	rendered := multiSpaceRe.ReplaceAllString(strings.TrimSpace(out.String()), " ")
	rendered = orphanLeadRe.ReplaceAllString(rendered, "")
	rendered = orphanTailRe.ReplaceAllString(rendered, "")
	return strings.TrimSpace(rendered)
}

func expandTags(s string, vals map[string]string) (result string, hasTag bool, anyNonEmpty bool) {
	var b strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '<' {
			end := strings.IndexByte(s[i+1:], '>')
			if end >= 0 {
				hasTag = true
				tagName := s[i+1 : i+1+end]
				val := strings.TrimSpace(vals[tagName])
				if val != "" {
					anyNonEmpty = true
					b.WriteString(val)
				}
				i += end + 2
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), hasTag, anyNonEmpty
}
