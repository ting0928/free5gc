package main

import "testing"

// Cases from NFs/smf/internal/context/session_ambr_build_internal_test.go.
func TestSessionAMBRBps(t *testing.T) {
	for _, tc := range []struct {
		rate string
		bps  int64
		ok   bool
	}{
		{"10 Mbps", 10_000_000, true},
		{"1 Mbps", 1_000_000, true},
		{"0.125 Mbps", 125_000, true},
		{"1.5 Mbps", 1_500_000, true},
		{"10000 Kbps", 10_000_000, true},
		{"0 Kbps", 0, true},
		{"4 Tbps", 4_000_000_000_000, true},
		{"125001 bps", 0, false},
		{"1500 bps", 0, false},
		{"5 Tbps", 0, false},
		{"not-a-rate", 0, false},
		{"10 bananas", 0, false},
		{"10Mbps", 0, false},
		{"1.2345 Kbps", 0, false},
	} {
		bps, err := sessionAMBRBps("uplink", tc.rate)
		if (err == nil) != tc.ok || bps != tc.bps {
			t.Errorf("sessionAMBRBps(%q) = %d, %v; want %d, ok %v", tc.rate, bps, err, tc.bps, tc.ok)
		}
	}
}
