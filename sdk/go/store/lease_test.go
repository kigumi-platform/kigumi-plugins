package store

import (
	"testing"
	"time"
)

// ShortLeases makes leases short for a test.
func ShortLeases(t *testing.T) {
	a, b, c := leaseFor, leaseEvery, leaseStop
	leaseFor, leaseEvery, leaseStop = 1500*time.Millisecond, 100*time.Millisecond, time.Second
	t.Cleanup(func() { leaseFor, leaseEvery, leaseStop = a, b, c })
}
