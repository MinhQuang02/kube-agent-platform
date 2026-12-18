// Package money provides exact arithmetic for US dollar amounts used in cost
// accounting. Amounts are represented as integer micro-dollars to avoid floating
// point rounding errors when many small costs are accumulated.
package money

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Micros is an amount of US dollars expressed in millionths of a dollar.
type Micros int64

// PerDollar is the number of Micros in one US dollar.
const PerDollar Micros = 1_000_000

// Parse converts a decimal dollar string such as "2.50" into Micros. At most
// six fractional digits are accepted.
func Parse(s string) (Micros, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty amount")
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	if whole == "" || (hasFrac && frac == "") {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	if len(frac) > 6 {
		return 0, fmt.Errorf("amount %q has more than six fractional digits", s)
	}
	w, err := strconv.ParseUint(whole, 10, 63)
	if err != nil {
		return 0, fmt.Errorf("invalid amount %q: %w", s, err)
	}
	var f uint64
	if hasFrac {
		f, err = strconv.ParseUint(frac+strings.Repeat("0", 6-len(frac)), 10, 63)
		if err != nil {
			return 0, fmt.Errorf("invalid amount %q: %w", s, err)
		}
	}
	if w > uint64(math.MaxInt64/int64(PerDollar)) {
		return 0, fmt.Errorf("amount %q is too large", s)
	}
	return Micros(int64(w)*int64(PerDollar) + int64(f)), nil
}

// MustParse is like Parse but panics on error. It is intended for tests and
// constants.
func MustParse(s string) Micros {
	m, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return m
}

// String formats m as a decimal dollar amount with six fractional digits, with
// trailing zeros trimmed to at least two digits, for example "2.50" or "0.000150".
func (m Micros) String() string {
	sign := ""
	v := int64(m)
	if v < 0 {
		sign = "-"
		v = -v
	}
	s := fmt.Sprintf("%s%d.%06d", sign, v/int64(PerDollar), v%int64(PerDollar))
	for strings.HasSuffix(s, "0") && len(s)-strings.IndexByte(s, '.') > 3 {
		s = s[:len(s)-1]
	}
	return s
}

// Dollars returns m as a floating point dollar amount, for metrics and display only.
func (m Micros) Dollars() float64 {
	return float64(m) / float64(PerDollar)
}

// TokenCost returns the cost of tokens at the given price per one million
// tokens, rounded up to the next micro-dollar so that costs are never
// under-reported.
func TokenCost(tokens int64, pricePerMillion Micros) Micros {
	if tokens <= 0 || pricePerMillion <= 0 {
		return 0
	}
	// tokens * price / 1e6, computed with big integers to avoid overflow.
	n := new(big.Int).Mul(big.NewInt(tokens), big.NewInt(int64(pricePerMillion)))
	q, r := new(big.Int).QuoRem(n, big.NewInt(1_000_000), new(big.Int))
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return Micros(math.MaxInt64)
	}
	return Micros(q.Int64())
}
