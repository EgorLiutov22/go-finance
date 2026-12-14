// Package money converts between human-readable amounts ("1 500,50") and
// integer minor units (kopecks). Integer cents avoid float rounding errors.
package money

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// MaxCents limits a single amount to 10 billion units.
const MaxCents int64 = 1_000_000_000_000

var ErrInvalid = errors.New("invalid amount")

// Parse accepts "1500", "1500.5", "1500,50", "1 500.00", "-250.10".
// Spaces (incl. non-breaking) are ignored, comma is treated as a decimal separator.
func Parse(s string) (int64, error) {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer(" ", "", " ", "", " ", "", "'", "").Replace(s)
	s = strings.ReplaceAll(s, ",", ".")
	if s == "" {
		return 0, fmt.Errorf("%w: empty", ErrInvalid)
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		s = s[1:]
	}
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" && !hasFrac {
		return 0, fmt.Errorf("%w: %q", ErrInvalid, s)
	}
	if intPart == "" {
		intPart = "0"
	}
	if hasFrac && (len(fracPart) == 0 || len(fracPart) > 2) {
		return 0, fmt.Errorf("%w: at most 2 decimal places allowed", ErrInvalid)
	}
	for _, r := range intPart + fracPart {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("%w: %q", ErrInvalid, s)
		}
	}
	units, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil || units > MaxCents/100 {
		return 0, fmt.Errorf("%w: too large", ErrInvalid)
	}
	var frac int64
	if hasFrac {
		if len(fracPart) == 1 {
			fracPart += "0"
		}
		frac, _ = strconv.ParseInt(fracPart, 10, 64)
	}
	cents := units*100 + frac
	if cents > MaxCents {
		return 0, fmt.Errorf("%w: too large", ErrInvalid)
	}
	if neg {
		cents = -cents
	}
	return cents, nil
}

// FromFloat converts a JSON number to cents with rounding to the nearest kopeck.
func FromFloat(f float64) (int64, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, ErrInvalid
	}
	c := math.Round(f * 100)
	if math.Abs(c) > float64(MaxCents) {
		return 0, fmt.Errorf("%w: too large", ErrInvalid)
	}
	return int64(c), nil
}

// ToFloat converts cents to a float for JSON responses.
func ToFloat(cents int64) float64 { return float64(cents) / 100 }

// Format renders cents as "1500.50".
func Format(cents int64) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}
