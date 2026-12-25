package ai_test

import (
	"errors"
	"testing"

	"github.com/waywalkerxp/forgego/internal/ai"
)

func TestParseAndValidateProposal(t *testing.T) {
	t.Parallel()

	req := ai.CleanRequest{
		ForgeID:       "01920000-0000-7000-8000-000000000001",
		PromptVersion: "metadata_cleanup:v1",
	}

	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{
			name: "valid structured json",
			raw: `{
				"forge_id": "01920000-0000-7000-8000-000000000001",
				"confidence": 0.94,
				"reasoning": "Removed Unabridged suffix and extracted series index.",
				"changes": {
					"title": "The Rise of the Mech Smith",
					"album": "The Rise of the Mech Smith",
					"series": "The Rise of the Mech Smith",
					"series_index": "1",
					"year": 2026,
					"audible_asin": "b0hk1b4bbf"
				}
			}`,
			wantErr: false,
		},
		{
			name:    "valid json inside markdown fence",
			raw:     "```json\n{\"forge_id\":\"01920000-0000-7000-8000-000000000001\",\"confidence\":0.85,\"reasoning\":\"clean\",\"changes\":{\"author\":\"Frank Herbert\",\"comment\":\"A sweeping sci-fi epic...\\nSet on Arrakis.\"}}\n```",
			wantErr: false,
		},
		{
			name:    "missing confidence rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","reasoning":"ok","changes":{}}`,
			wantErr: true,
		},
		{
			name:    "confidence above 1.0 rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":1.2,"reasoning":"ok","changes":{}}`,
			wantErr: true,
		},
		{
			name:    "mismatched forge_id rejected",
			raw:     `{"forge_id":"different-book","confidence":0.95,"reasoning":"wrong book","changes":{}}`,
			wantErr: true,
		},
		{
			name:    "blank author rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":0.95,"reasoning":"clear","changes":{"author":"   "}}`,
			wantErr: true,
		},
		{
			name:    "path separator in author rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":0.95,"reasoning":"bad","changes":{"author":"../etc/passwd"}}`,
			wantErr: true,
		},
		{
			name:    "invalid ASIN rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":0.95,"reasoning":"bad","changes":{"audible_asin":"SHORT"}}`,
			wantErr: true,
		},
		{
			name:    "invalid year rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":0.95,"reasoning":"bad","changes":{"year":1492}}`,
			wantErr: true,
		},
		{
			name:    "unknown top-level field rejected",
			raw:     `{"forge_id":"01920000-0000-7000-8000-000000000001","confidence":0.9,"reasoning":"ok","changes":{},"extra":true}`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ai.ParseAndValidateProposal(tt.raw, req)
			if tt.wantErr {
				if !errors.Is(err, ai.ErrInvalidProposal) {
					t.Fatalf("err = %v, want ErrInvalidProposal", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.ForgeID != req.ForgeID {
				t.Errorf("ForgeID = %q, want %q", got.ForgeID, req.ForgeID)
			}
			if got.Changes.AudibleASIN != nil && *got.Changes.AudibleASIN != "B0HK1B4BBF" {
				t.Errorf("expected ASIN normalized uppercase, got %q", *got.Changes.AudibleASIN)
			}
		})
	}
}
