package main

import "testing"

func TestMatchPermission(t *testing.T) {
	tests := []struct {
		pattern, perm string
		want          bool
	}{
		{"catalog.entity.*", "catalog.entity.read", true},
		{"catalog.entity.*", "catalog.entity", false},
		{"*.read", "catalog.read", true},
		{"*.read", "catalog.entity.read", false},
		{"catalog.*", "catalog.entity.read", true},
		{"catalog.*", "catalog.read", true},
		{"catalog.*", "catalogs.read", false},
		{"a.*.c", "a.b.c", true},
		{"a.*.c", "a.b.d", false},
		{"a.*.c", "a.b.x.c", false},
		{"a.*.c", "a.c", false},
		{"*", "catalog.entity.read", true},
		{"*", "plugin.access", true},
		{"a.b", "a.b", true},
		{"a.b", "a.b.c", false},
		{"a.b.c", "a.b", false},
		{"a..b", "a.b", false},
		{"a.*b", "a.xb", false},
		{"a.*b", "a.b", false},
		{"catalog.entity.read", "catalog.entity.read", true},
		{"*", "NotValid", false},
		{"*.*", "a.b.c", true},
	}
	for _, tt := range tests {
		if got := MatchPermission(tt.pattern, tt.perm); got != tt.want {
			t.Errorf("MatchPermission(%q, %q) = %v, want %v", tt.pattern, tt.perm, got, tt.want)
		}
	}
}

func TestValidPermissionAndPattern(t *testing.T) {
	tests := []struct {
		s             string
		perm, pattern bool
	}{
		{"catalog.entity.read", true, true},
		{"plugin.access", true, true},
		{"a-b.c1", true, true},
		{"*", false, true},
		{"a.*", false, true},
		{"*.a", false, true},
		{"a.*.c", false, true},
		{"catalog", false, false},
		{"", false, false},
		{"a..b", false, false},
		{".a.b", false, false},
		{"a.b.", false, false},
		{"a.*b", false, false},
		{"A.b", false, false},
		{"1a.b", false, false},
		{"a.b c", false, false},
	}
	for _, tt := range tests {
		if got := ValidPermission(tt.s); got != tt.perm {
			t.Errorf("ValidPermission(%q) = %v, want %v", tt.s, got, tt.perm)
		}
		if got := ValidPattern(tt.s); got != tt.pattern {
			t.Errorf("ValidPattern(%q) = %v, want %v", tt.s, got, tt.pattern)
		}
	}
}
