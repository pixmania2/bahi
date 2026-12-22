package ledger

import (
	"slices"
	"strings"
	"testing"
)

func TestAccountSpecCheck(t *testing.T) {
	good := AccountSpec{Code: "2100:sup-x_1", Name: "Supplier X", Type: TypeLiability, Asset: "INR"}
	if p := good.Check(); p != nil {
		t.Fatalf("good spec: %v", p)
	}
	tests := []struct {
		name  string
		edit  func(*AccountSpec)
		field string // "" means valid
	}{
		{"code of 64", func(s *AccountSpec) { s.Code = strings.Repeat("a", 64) }, ""},
		{"code of 65", func(s *AccountSpec) { s.Code = strings.Repeat("a", 65) }, "code"},
		{"empty code", func(s *AccountSpec) { s.Code = "" }, "code"},
		{"code with space", func(s *AccountSpec) { s.Code = "1 0" }, "code"},
		{"code with dot", func(s *AccountSpec) { s.Code = "1.0" }, "code"},
		{"code with non-ASCII digit", func(s *AccountSpec) { s.Code = "१" }, "code"},
		{"empty name", func(s *AccountSpec) { s.Name = "" }, "name"},
		{"name of 200 characters", func(s *AccountSpec) { s.Name = strings.Repeat("क", 200) }, ""},
		{"name of 201", func(s *AccountSpec) { s.Name = strings.Repeat("a", 201) }, "name"},
		{"NUL in name", func(s *AccountSpec) { s.Name = "a\x00" }, "name"},
		{"unknown type", func(s *AccountSpec) { s.Type = "Asset" }, "type"},
		{"bad asset code", func(s *AccountSpec) { s.Asset = "inr" }, "asset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := good
			tt.edit(&s)
			p := s.Check()
			if tt.field == "" && p != nil || tt.field != "" && (len(p) != 1 || p[0].Field != tt.field) {
				t.Errorf("Check() = %v, want field %q", p, tt.field)
			}
		})
	}
}

// The bit values are stored in accounts.flags (migration 00002).
func TestFlags(t *testing.T) {
	for name, bit := range map[string]Flags{
		"DEBITS_MUST_NOT_EXCEED_CREDITS": 1, "CREDITS_MUST_NOT_EXCEED_DEBITS": 2, "SYSTEM_ONLY": 4,
	} {
		f, ok := ParseFlag(name)
		if !ok || f != bit || !slices.Equal(f.Names(), []string{name}) {
			t.Errorf("%s: %d, %v, names %v", name, f, ok, f.Names())
		}
	}
	if _, ok := ParseFlag("system_only"); ok {
		t.Error("flag names are case-sensitive")
	}
	if n := Flags(0).Names(); n == nil || len(n) != 0 {
		t.Errorf("Flags(0).Names() = %#v, want an empty, non-nil slice", n)
	}
}
