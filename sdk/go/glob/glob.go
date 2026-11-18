// Package glob is the one pattern syntax kigumi's selectors take, such as
// the catalog's page layouts and catalog-validation's rules, so a pattern
// means the same everywhere: * for any run of characters, matched against
// the whole value.
package glob

import "strings"

// Match reports whether s matches pattern, where each * stands for any run
// of characters and the rest must be equal: the pattern is the whole
// value, so "*-prod" matches "payments-prod" but not "payments-prod-eu".
func Match(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	first, last := parts[0], parts[len(parts)-1]
	if len(s) < len(first)+len(last) || !strings.HasPrefix(s, first) || !strings.HasSuffix(s, last) {
		return false
	}
	s = s[len(first) : len(s)-len(last)]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return true
}
