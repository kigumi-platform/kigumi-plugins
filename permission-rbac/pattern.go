package main

import (
	"regexp"
	"strings"
)

var (
	permissionRE = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)
	segmentRE    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// ValidPermission reports whether s is a concrete permission name.
func ValidPermission(s string) bool { return permissionRE.MatchString(s) }

// ValidPattern reports whether s is a permission pattern: "*" alone, or two or
// more dot-separated segments that are each "*" or a permission segment.
func ValidPattern(s string) bool {
	if s == "*" {
		return true
	}
	segs := strings.Split(s, ".")
	if len(segs) < 2 {
		return false
	}
	for _, seg := range segs {
		if seg != "*" && !segmentRE.MatchString(seg) {
			return false
		}
	}
	return true
}

// MatchPermission reports whether pattern matches permission. A "*" segment
// matches exactly one segment, except a final "*", which matches one or more
// remaining segments; the pattern "*" matches every permission. Invalid
// patterns or permissions never match.
func MatchPermission(pattern, permission string) bool {
	if !ValidPattern(pattern) || !ValidPermission(permission) {
		return false
	}
	if pattern == "*" {
		return true
	}
	ps := strings.Split(pattern, ".")
	xs := strings.Split(permission, ".")
	for i, p := range ps {
		if i >= len(xs) {
			return false
		}
		if p == "*" && i == len(ps)-1 {
			return true // one or more remaining segments
		}
		if p != "*" && p != xs[i] {
			return false
		}
	}
	return len(ps) == len(xs)
}
