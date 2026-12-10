package util

import "testing"

func TestNormalizeCurrencyCode(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "RMB", want: "CNY"},
		{in: "rmb", want: "CNY"},
		{in: " CNY ", want: "CNY"},
		{in: "usd", want: "USD"},
		{in: "", want: ""},
	}

	for _, c := range cases {
		got := NormalizeCurrencyCode(c.in)
		if got != c.want {
			t.Fatalf("NormalizeCurrencyCode(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
