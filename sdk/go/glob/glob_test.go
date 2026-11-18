package glob

import "testing"

// A pattern is the whole value, each * any run of characters.
func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, s string
		want       bool
	}{
		{"payments-prod", "payments-prod", true},
		{"payments-prod", "payments-dev", false},
		{"*-prod", "payments-prod", true},
		{"*-prod", "payments-prod-eu", false},
		{"*-prod", "product", false},
		{"*-prod*", "payments-prod-eu", true},
		{"payments-*", "payments-dev", true},
		{"payments-*", "billing-dev", false},
		{"a*b*c", "abc", true},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "acb", false},
		{"ab*ba", "aba", false},
		{"*", "", true},
		{"*", "anything", true},
	} {
		if got := Match(c.pattern, c.s); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}
