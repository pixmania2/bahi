package money

import (
	"errors"
	"fmt"
)

// Kind says whether an asset is a currency or a security. The string values
// match the API contract and the assets.kind check constraint.
type Kind string

// The two asset kinds. The zero value "" is not a valid Kind.
const (
	Currency Kind = "currency"
	Security Kind = "security"
)

// Scale limits (ADR-0008). Scale is the number of decimal places in one
// major unit: INR has scale 2 (100 paise to the rupee).
const (
	MinScale = 0
	MaxScale = 8
)

// maxCodeLen is the longest asset code the contract allows (AssetCode pattern).
const maxCodeLen = 32

// Errors returned by Asset.Validate and ParseKind.
var (
	ErrInvalidCode     = errors.New("money: invalid asset code")
	ErrInvalidKind     = errors.New("money: asset kind must be currency or security")
	ErrInvalidScale    = errors.New("money: asset scale must be between 0 and 8")
	ErrUnknownCurrency = errors.New("money: currency code is not in the ISO 4217 table")
	ErrCurrencyScale   = errors.New("money: currency scale disagrees with ISO 4217")
	ErrReservedCode    = errors.New("money: currency code cannot name a security")
)

// Asset is what an account holds: a currency such as INR or a security such
// as an ISIN-like instrument code. Scale is fixed when the asset is
// registered and never changes (ADR-0008).
type Asset struct {
	Code  string
	Kind  Kind
	Scale int8
}

// iso4217 maps the currency codes Bahi accepts to their ISO 4217 minor-unit
// exponent. A tenant cannot register a currency outside this table, or with
// a different scale, so every tenant agrees on what "INR" means.
var iso4217 = map[string]int8{
	"AED": 2,
	"EUR": 2,
	"GBP": 2,
	"INR": 2,
	"JPY": 0,
	"SGD": 2,
	"USD": 2,
}

// CurrencyScale returns the ISO 4217 scale for code and whether the code is
// in the table.
func CurrencyScale(code string) (int8, bool) {
	s, ok := iso4217[code]
	return s, ok
}

// ParseKind converts the contract's kind string to a Kind.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case Currency, Security:
		return k, nil
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidKind, s)
}

// Validate reports the first problem with a, or nil. It checks the code's
// shape against the contract, the kind, the scale range, and for a currency
// that the code and scale match the ISO 4217 table. A security may not use a
// code from that table: it could then have any scale, and no tenant may
// register INR with the wrong scale (ADR-0008).
func (a Asset) Validate() error {
	if !ValidCode(a.Code) {
		return fmt.Errorf("%w: %q", ErrInvalidCode, a.Code)
	}
	if _, err := ParseKind(string(a.Kind)); err != nil {
		return err
	}
	if a.Scale < MinScale || a.Scale > MaxScale {
		return fmt.Errorf("%w: got %d", ErrInvalidScale, a.Scale)
	}
	if a.Kind == Security {
		if _, taken := iso4217[a.Code]; taken {
			return fmt.Errorf("%w: %q", ErrReservedCode, a.Code)
		}
	}
	if a.Kind == Currency {
		want, ok := iso4217[a.Code]
		if !ok {
			return fmt.Errorf("%w: %q", ErrUnknownCurrency, a.Code)
		}
		if a.Scale != want {
			return fmt.Errorf("%w: %s has scale %d, got %d", ErrCurrencyScale, a.Code, want, a.Scale)
		}
	}
	return nil
}

// ValidCode reports whether code has the shape of an asset code. It matches
// the contract's AssetCode pattern ^[A-Z0-9][A-Z0-9._-]{0,31}$ without a
// regular expression: 1 to 32 bytes of upper-case ASCII letters,
// digits, '.', '_' or '-', starting with a letter or digit.
func ValidCode(code string) bool {
	if len(code) == 0 || len(code) > maxCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}
