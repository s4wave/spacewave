//go:build !js

package spacewave_cli

import "testing"

// TestServeMemoryBudgets verifies that serve's shared cache budgets and soft
// memory limit scale proportionally on laptops and keep full ceilings on large
// servers.
func TestServeMemoryBudgets(t *testing.T) {
	// Check small, 18 GiB Mac, 32 GiB, and 64 GiB hosts.
	const giB uint64 = 1 << 30
	const miB int64 = 1 << 20
	cases := []struct {
		name        string
		total       uint64
		wantS4DB    int64
		wantDecoded int64
		wantLimit   int64
	}{
		{name: "8GiB", total: 8 * giB, wantS4DB: 64 * miB, wantDecoded: 48 * miB, wantLimit: 1 << 30},
		{name: "18GiB", total: 18 * giB, wantS4DB: 144 * miB, wantDecoded: 96 * miB, wantLimit: int64(18 * giB / 10)},
		{name: "32GiB", total: 32 * giB, wantS4DB: 256 * miB, wantDecoded: int64(32 * giB / 192), wantLimit: int64(32 * giB / 10)},
		{name: "64GiB", total: 64 * giB, wantS4DB: 512 * miB, wantDecoded: 256 * miB, wantLimit: int64(64 * giB / 10)},
	}
	for _, tc := range cases {
		s4dbCache, decodedCache, memLimit := serveMemoryBudgets(tc.total)
		if s4dbCache != tc.wantS4DB || decodedCache != tc.wantDecoded || memLimit != tc.wantLimit {
			t.Errorf("%s: got (%d, %d, %d), want (%d, %d, %d)",
				tc.name, s4dbCache, decodedCache, memLimit,
				tc.wantS4DB, tc.wantDecoded, tc.wantLimit)
		}
	}
}
