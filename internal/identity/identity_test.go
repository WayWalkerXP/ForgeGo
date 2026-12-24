package identity_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/waywalkerxp/forgego/internal/identity"
)

func TestNewForgeID_UUIDv7AndValidation(t *testing.T) {
	t.Parallel()

	id1, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID 1: %v", err)
	}
	id2, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID 2: %v", err)
	}

	u1, err := identity.ParseForgeID(id1)
	if err != nil {
		t.Fatalf("ParseForgeID(%q): %v", id1, err)
	}
	if u1.Version() != 7 {
		t.Errorf("UUID version = %d, want 7", u1.Version())
	}
	if id1 == id2 {
		t.Errorf("expected distinct UUIDv7s, got duplicate %q", id1)
	}
	if !identity.IsValidForgeID(id2) {
		t.Errorf("IsValidForgeID(%q) = false, want true", id2)
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "whitespace", raw: "   "},
		{name: "garbage", raw: "not-a-uuid"},
		{name: "nil uuid", raw: uuid.Nil.String()},
	}
	for _, tt := range invalidCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := identity.ParseForgeID(tt.raw); !errors.Is(err, identity.ErrInvalidForgeID) {
				t.Errorf("ParseForgeID(%q) err = %v, want ErrInvalidForgeID", tt.raw, err)
			}
			if identity.IsValidForgeID(tt.raw) {
				t.Errorf("IsValidForgeID(%q) = true, want false", tt.raw)
			}
		})
	}
}

func TestShortID(t *testing.T) {
	t.Parallel()

	id1, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID 1: %v", err)
	}
	id2, err := identity.NewForgeID()
	if err != nil {
		t.Fatalf("NewForgeID 2: %v", err)
	}

	s1 := identity.ShortID(id1)
	s2 := identity.ShortID(id2)
	if want := "~" + id1[len(id1)-8:]; s1 != want {
		t.Errorf("ShortID(%q) = %q, want %q", id1, s1, want)
	}
	if s1 == s2 {
		t.Errorf("expected distinct ShortIDs for UUIDv7 batch, both got %q", s1)
	}

	cases := []struct {
		in   string
		want string
	}{
		{in: "", want: ""},
		{in: "abcd1234", want: "abcd1234"},
		{in: "0195a1b2-c3d4-7e5f-8901-23456789abcd", want: "~6789abcd"},
	}
	for _, tc := range cases {
		if got := identity.ShortID(tc.in); got != tc.want {
			t.Errorf("ShortID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
