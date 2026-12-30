package main

import (
	"testing"
	"time"
)

// Numbers have a space before their unit, and no exponent.
func TestAmounts(t *testing.T) {
	for want, got := range map[string]string{
		"1.8 ms":     amount(1.779, "ms"),
		"300 ms":     amount(300, "ms"),
		"8.3 s":      amount(8339, "ms"),
		"300 s":      amount(3e5, "ms"),
		"3 s":        span(3 * time.Second),
		"0":          amount(0, ""),
		"4997":       amount(4997, ""),
		"0.99 times": amount(0.99, "times"),
		"1 entity":   many(1, "entity", "entities"),
		"2 entities": many(2, "entity", "entities"),
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
