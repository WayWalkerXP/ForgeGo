package audible_test

import (
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/audible"
)

func TestResolveRegion_SupportedAndUnsupportedLocaleWarning(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		locale      string
		def         string
		allowUS     bool
		wantRegion  string
		wantWarn    bool
		wantErrType bool
	}{
		{
			name:       "empty locale uses default US",
			locale:     "",
			def:        "us",
			wantRegion: "us",
		},
		{
			name:       "uk locale supported",
			locale:     "uk",
			def:        "us",
			wantRegion: "uk",
		},
		{
			name:       "australia alias supported",
			locale:     "Australia",
			def:        "us",
			wantRegion: "au",
		},
		{
			name:       "canada alias supported",
			locale:     "en-CA",
			def:        "us",
			wantRegion: "ca",
		},
		{
			name:        "germany rejected with warning and US fallback suggestion",
			locale:      "germany",
			def:         "us",
			allowUS:     false,
			wantErrType: true,
		},
		{
			name:       "germany falls back to US when user approves",
			locale:     "germany",
			def:        "us",
			allowUS:    true,
			wantRegion: "us",
			wantWarn:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := audible.ResolveRegion(tt.locale, tt.def, tt.allowUS)
			if tt.wantErrType {
				if !errors.Is(err, audible.ErrUnsupportedLocale) {
					t.Fatalf("err = %v, want ErrUnsupportedLocale", err)
				}
				unsup, ok := errors.AsType[*audible.UnsupportedLocaleError](err)
				if !ok || !unsup.SuggestUSFallback || unsup.Locale != tt.locale {
					t.Fatalf("unexpected UnsupportedLocaleError: %+v", unsup)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveRegion unexpected error: %v", err)
			}
			if res.Region != tt.wantRegion {
				t.Errorf("Region = %q, want %q", res.Region, tt.wantRegion)
			}
			if tt.wantWarn && res.Warning == "" {
				t.Error("expected non-empty fallback warning")
			}
		})
	}
}
