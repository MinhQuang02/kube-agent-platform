package money

import "testing"

func TestParse(t *testing.T) {
	tests := []struct {
		in      string
		want    Micros
		wantErr bool
	}{
		{"0", 0, false},
		{"2", 2_000_000, false},
		{"2.5", 2_500_000, false},
		{"2.50", 2_500_000, false},
		{"0.000150", 150, false},
		{"123.456789", 123_456_789, false},
		{"", 0, true},
		{".5", 0, true},
		{"1.", 0, true},
		{"1.1234567", 0, true},
		{"-1", 0, true},
		{"abc", 0, true},
		{"99999999999999999999", 0, true},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("Parse(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("Parse(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestString(t *testing.T) {
	tests := []struct {
		in   Micros
		want string
	}{
		{0, "0.00"},
		{2_500_000, "2.50"},
		{150, "0.00015"},
		{1, "0.000001"},
		{123_456_789, "123.456789"},
		{-2_500_000, "-2.50"},
	}
	for _, tt := range tests {
		if got := tt.in.String(); got != tt.want {
			t.Errorf("Micros(%d).String() = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	for _, s := range []string{"0.00", "2.50", "0.00015", "123.456789"} {
		m := MustParse(s)
		if m.String() != s {
			t.Errorf("round trip of %q produced %q", s, m.String())
		}
	}
}

func TestTokenCost(t *testing.T) {
	tests := []struct {
		tokens int64
		price  Micros
		want   Micros
	}{
		{1_000_000, MustParse("3.00"), MustParse("3.00")},
		{1_000, MustParse("3.00"), MustParse("0.003")},
		{1, MustParse("3.00"), 3},
		{1, MustParse("0.15"), 1}, // 0.15 micros rounds up to 1
		{0, MustParse("3.00"), 0},
		{100, 0, 0},
	}
	for _, tt := range tests {
		if got := TokenCost(tt.tokens, tt.price); got != tt.want {
			t.Errorf("TokenCost(%d, %s) = %s, want %s", tt.tokens, tt.price, got, tt.want)
		}
	}
}
