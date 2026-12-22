package money

import (
	"errors"
	"testing"
)

func TestAssetValidate(t *testing.T) {
	tests := []struct {
		name    string
		asset   Asset
		wantErr error
	}{
		{"INR scale 2", Asset{Code: "INR", Kind: Currency, Scale: 2}, nil},
		{"JPY scale 0", Asset{Code: "JPY", Kind: Currency, Scale: 0}, nil},
		{"INR scale 3", Asset{Code: "INR", Kind: Currency, Scale: 3}, ErrCurrencyScale},
		{"INR scale 0", Asset{Code: "INR", Kind: Currency, Scale: 0}, ErrCurrencyScale},
		{"unknown currency XXQ", Asset{Code: "XXQ", Kind: Currency, Scale: 2}, ErrUnknownCurrency},
		{"lower-case currency", Asset{Code: "inr", Kind: Currency, Scale: 2}, ErrInvalidCode},
		{"security scale 0", Asset{Code: "INE000X01010", Kind: Security, Scale: 0}, nil},
		{"security scale 8", Asset{Code: "INE000X01010", Kind: Security, Scale: 8}, nil},
		{"security named like a currency", Asset{Code: "INR", Kind: Security, Scale: 0}, ErrReservedCode},
		{"security named like a currency, same scale", Asset{Code: "INR", Kind: Security, Scale: 2}, ErrReservedCode},
		{"scale 9", Asset{Code: "INE000X01010", Kind: Security, Scale: 9}, ErrInvalidScale},
		{"scale -1", Asset{Code: "INE000X01010", Kind: Security, Scale: -1}, ErrInvalidScale},
		{"empty code", Asset{Code: "", Kind: Currency, Scale: 2}, ErrInvalidCode},
		{"code with space", Asset{Code: "IN R", Kind: Security, Scale: 0}, ErrInvalidCode},
		{"code starting with dot", Asset{Code: ".INR", Kind: Security, Scale: 0}, ErrInvalidCode},
		{"code 32 chars", Asset{Code: "A2345678901234567890123456789012", Kind: Security, Scale: 0}, nil},
		{"code 33 chars", Asset{Code: "A23456789012345678901234567890123", Kind: Security, Scale: 0}, ErrInvalidCode},
		{"code with allowed punctuation", Asset{Code: "NSE.RELIANCE-EQ_1", Kind: Security, Scale: 0}, nil},
		{"missing kind", Asset{Code: "INR", Scale: 2}, ErrInvalidKind},
		{"unknown kind", Asset{Code: "INR", Kind: Kind("bond"), Scale: 2}, ErrInvalidKind},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.asset.Validate(); !errors.Is(err, tt.wantErr) {
				t.Fatalf("%+v.Validate() = %v, want %v", tt.asset, err, tt.wantErr)
			}
		})
	}
}

func TestISO4217Table(t *testing.T) {
	want := map[string]int8{"INR": 2, "USD": 2, "EUR": 2, "GBP": 2, "JPY": 0, "AED": 2, "SGD": 2}
	for code, scale := range want {
		got, ok := CurrencyScale(code)
		if !ok || got != scale {
			t.Errorf("CurrencyScale(%q) = %d, %v; want %d, true", code, got, ok, scale)
		}
	}
	if _, ok := CurrencyScale("XXQ"); ok {
		t.Error(`CurrencyScale("XXQ") found a scale for an unknown code`)
	}
	// Every table entry must itself be a valid currency asset.
	for code, scale := range iso4217 {
		a := Asset{Code: code, Kind: Currency, Scale: scale}
		if err := a.Validate(); err != nil {
			t.Errorf("table entry %q scale %d does not validate: %v", code, scale, err)
		}
	}
}

func TestParseKind(t *testing.T) {
	for _, s := range []string{"currency", "security"} {
		k, err := ParseKind(s)
		if err != nil || string(k) != s {
			t.Errorf("ParseKind(%q) = %q, %v", s, k, err)
		}
	}
	for _, s := range []string{"", "Currency", "bond"} {
		if _, err := ParseKind(s); !errors.Is(err, ErrInvalidKind) {
			t.Errorf("ParseKind(%q) error = %v, want ErrInvalidKind", s, err)
		}
	}
}
