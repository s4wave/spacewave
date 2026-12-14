//go:build !js && !tinygo

package transport

import (
	"slices"
	"testing"
)

// TestFilterRemoteLANCandidatesAdmitsOverlayCGNAT verifies that RFC 6598
// Tailscale/overlay addresses (100.64.0.0/10) are admitted alongside RFC 1918
// LAN addresses while public and out-of-range addresses are rejected.
func TestFilterRemoteLANCandidatesAdmitsOverlayCGNAT(t *testing.T) {
	// Filter a mixed list of RFC 1918, RFC 6598, boundary, and public candidates.
	input := []string{
		"10.0.0.5:41000",
		"100.64.0.1:41000",
		"100.127.255.254:41000",
		"100.63.255.255:41000",
		"100.128.0.0:41000",
		"8.8.8.8:41000",
		"127.0.0.1:41000",
		"169.254.1.1:41000",
		"[fd7a:115c:a1e0::1]:41000",
	}
	got := filterRemoteLANCandidates(input, false)
	want := []string{
		"10.0.0.5:41000",
		"100.64.0.1:41000",
		"100.127.255.254:41000",
		"[fd7a:115c:a1e0::1]:41000",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("filterRemoteLANCandidates = %v, want %v", got, want)
	}
}
