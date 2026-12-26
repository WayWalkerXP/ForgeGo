package pipeline

import (
	"errors"
	"strings"

	"github.com/waywalkerxp/forgego/internal/store"
)

// ErrMissingCoreMetadata indicates a book lacks a real Author (Artist) or Title (Album)
// and must be held back for manual enrichment before shelving into the ABS library.
var ErrMissingCoreMetadata = errors.New("book is missing required author or title metadata")

var placeholderValues = map[string]struct{}{
	"":               {},
	"unknown":        {},
	"unknown author": {},
	"unknown title":  {},
	"audiobook":      {},
	"untitled":       {},
}

// HasValidCoreMetadata reports whether both author (Artist) and title (Album) are
// populated with real, non-placeholder values.
func HasValidCoreMetadata(author, title string) bool {
	a := strings.ToLower(strings.TrimSpace(author))
	t := strings.ToLower(strings.TrimSpace(title))
	if _, bad := placeholderValues[a]; bad {
		return false
	}
	if _, bad := placeholderValues[t]; bad {
		return false
	}
	return true
}

// IsBookReadyForRun reports whether an incoming book is eligible to be encoded,
// tagged, and moved into the ABS library on the next pipeline run.
//
// Hard gate: a book is NEVER eligible if Author or Title is missing/placeholder
// or if it has an unresolved DuplicateOf link, even when confidence is high or
// include_in_run is toggled. Otherwise it is ready when either the user explicitly
// marked include_in_run, or it meets confidenceThreshold with no unresolved
// runtime mismatch warning.
func IsBookReadyForRun(b store.Book, confidenceThreshold float64) bool {
	if !HasValidCoreMetadata(b.Author, b.Title) {
		return false
	}
	if strings.TrimSpace(b.DuplicateOf) != "" {
		return false
	}
	if b.IncludeInRun {
		return true
	}
	if strings.TrimSpace(b.RuntimeWarning) != "" {
		return false
	}
	if b.MatchConfidence != nil && *b.MatchConfidence >= confidenceThreshold {
		return true
	}
	return false
}

// IncomingStatus returns a concise UI status label for an incoming book.
func IncomingStatus(b store.Book, confidenceThreshold float64, hasPendingProposal bool) string {
	if b.Disposition == store.DispositionQuarantined {
		return "quarantined"
	}
	if !HasValidCoreMetadata(b.Author, b.Title) {
		return "needs_metadata"
	}
	if IsBookReadyForRun(b, confidenceThreshold) {
		return "ready"
	}
	if strings.TrimSpace(b.DuplicateOf) != "" {
		return "duplicate"
	}
	if strings.TrimSpace(b.RuntimeWarning) != "" {
		return "runtime_mismatch"
	}
	if hasPendingProposal {
		return "pending_review"
	}
	return "unmatched"
}
