// Package audible looks up audiobook metadata from Audible's public catalogue
// API across US, UK, AU, and CA marketplaces with SQLite response caching and
// rate-limit retry handling.
package audible

import (
	"errors"
	"fmt"
	"strings"
)

const (
	RegionUS = "us"
	RegionUK = "uk"
	RegionAU = "au"
	RegionCA = "ca"
)

var (
	// ErrUnsupportedLocale is returned when a book's AUDIBLE_LOCALE is outside the
	// supported English marketplaces (us, uk, au, ca) and US fallback was not approved.
	ErrUnsupportedLocale = errors.New("unsupported audible locale")
	// ErrInvalidASIN indicates an ASIN does not match the 10-character alphanumeric format.
	ErrInvalidASIN = errors.New("invalid audible ASIN")
	// ErrNotFound indicates Audible returned no matching product.
	ErrNotFound = errors.New("audible product not found")
)

// SupportedRegions maps the four supported marketplace codes to their API base URLs.
var SupportedRegions = map[string]string{
	RegionUS: "https://api.audible.com",
	RegionUK: "https://api.audible.co.uk",
	RegionAU: "https://api.audible.com.au",
	RegionCA: "https://api.audible.ca",
}

// UnsupportedLocaleError carries structured details so callers/UI can warn the
// user and ask whether to retry against the US marketplace.
type UnsupportedLocaleError struct {
	Locale            string
	SuggestUSFallback bool
}

func (e *UnsupportedLocaleError) Error() string {
	return fmt.Sprintf(
		"%v: %q is outside supported marketplaces (us, uk, au, ca); confirm whether to attempt a US lookup",
		ErrUnsupportedLocale,
		e.Locale,
	)
}

func (e *UnsupportedLocaleError) Unwrap() error {
	return ErrUnsupportedLocale
}

// RegionResolution reports the resolved marketplace code and any warning emitted.
type RegionResolution struct {
	Region  string
	Warning string
}

// NormalizeRegion maps common locale labels (such as "united kingdom" or "en-au")
// to one of the four supported marketplace codes (us, uk, au, ca).
// Returns ("", false) for unrecognized or unsupported locales.
func NormalizeRegion(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "us", "usa", "united states", "en-us", "en_us":
		return RegionUS, true
	case "uk", "gb", "gbr", "united kingdom", "great britain", "en-gb", "en_gb":
		return RegionUK, true
	case "au", "aus", "australia", "en-au", "en_au":
		return RegionAU, true
	case "ca", "can", "canada", "en-ca", "en_ca":
		return RegionCA, true
	default:
		return "", false
	}
}

// ResolveRegion selects the target marketplace from an optional requested locale
// and defaultRegion. If requestedLocale is non-empty and unsupported:
//   - when allowUSFallback is false, it returns *UnsupportedLocaleError;
//   - when allowUSFallback is true, it falls back to "us" with a warning string.
func ResolveRegion(requestedLocale, defaultRegion string, allowUSFallback bool) (RegionResolution, error) {
	def, ok := NormalizeRegion(defaultRegion)
	if !ok {
		def = RegionUS
	}

	trimmed := strings.TrimSpace(requestedLocale)
	if trimmed == "" {
		return RegionResolution{Region: def}, nil
	}

	if norm, supported := NormalizeRegion(trimmed); supported {
		return RegionResolution{Region: norm}, nil
	}

	if allowUSFallback {
		return RegionResolution{
			Region:  RegionUS,
			Warning: fmt.Sprintf("audible locale %q is unsupported; falling back to US marketplace", trimmed),
		}, nil
	}

	return RegionResolution{}, &UnsupportedLocaleError{
		Locale:            trimmed,
		SuggestUSFallback: true,
	}
}
