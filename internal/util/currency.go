package util

import "strings"

// NormalizeCurrencyCode normalizes currency aliases to ISO 4217 currency codes.
func NormalizeCurrencyCode(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	switch c {
	case "RMB":
		return "CNY"
	default:
		return c
	}
}
