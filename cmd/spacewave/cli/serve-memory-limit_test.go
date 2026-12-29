//go:build !js

package spacewave_cli

import (
	"runtime/debug"
	"testing"

	"github.com/s4wave/spacewave/bldr/util/hostmem"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/sirupsen/logrus"
)

// TestServeMemoryBudgets verifies that serve's shared cache budgets and soft
// memory limit scale proportionally on laptops and keep full ceilings on large
// servers.
func TestServeMemoryBudgets(t *testing.T) {
	// Check two small hosts, an 18 GiB Mac, and 32 GiB and 64 GiB hosts.
	const giB uint64 = 1 << 30
	const miB int64 = 1 << 20
	cases := []struct {
		name        string
		total       uint64
		wantS4DB    int64
		wantDecoded int64
		wantLimit   int64
	}{
		{name: "4GiB", total: 4 * giB, wantS4DB: 64 * miB, wantDecoded: 48 * miB, wantLimit: 1 << 30},
		{name: "8GiB", total: 8 * giB, wantS4DB: 128 * miB, wantDecoded: 64 * miB, wantLimit: 2 << 30},
		{name: "18GiB", total: 18 * giB, wantS4DB: 288 * miB, wantDecoded: 144 * miB, wantLimit: int64(18 * giB / 4)},
		{name: "32GiB", total: 32 * giB, wantS4DB: 512 * miB, wantDecoded: 256 * miB, wantLimit: int64(32 * giB / 4)},
		{name: "64GiB", total: 64 * giB, wantS4DB: 512 * miB, wantDecoded: 256 * miB, wantLimit: int64(64 * giB / 4)},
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

// TestServeLimitCacheBudgets checks the budgets derived from an operator's
// memory limit: both ceilings at 4 GiB, a share below it, the floors, and the
// cap a small host puts on a large limit. The caches never pass a fifth of the
// limit except at the floors.
func TestServeLimitCacheBudgets(t *testing.T) {
	const giB, miB int64 = 1 << 30, 1 << 20
	for _, tc := range []struct {
		name                             string
		total, limit                     int64
		wantS4DB, wantDecoded, wantTotal int64
	}{
		{"18GiB host, 4GiB limit", 18 * giB, 4 * giB, 512 * miB, 256 * miB, 320 * miB},
		{"18GiB host, 3GiB limit", 18 * giB, 3 * giB, 384 * miB, 192 * miB, 240 * miB},
		{"64GiB host, 1GiB limit", 64 * giB, giB, 128 * miB, 64 * miB, 80 * miB},
		{"64GiB host, 256MiB limit", 64 * giB, 256 * miB, 64 * miB, 48 * miB, 60 * miB},
		{"8GiB host, 8GiB limit", 8 * giB, 8 * giB, 256 * miB, 128 * miB, 160 * miB},
		{"256GiB host, 64GiB limit", 256 * giB, 64 * giB, 512 * miB, 256 * miB, 320 * miB},
	} {
		// Derive the budgets and compare them.
		s4dbCache, decodedCache := serveLimitCacheBudgets(uint64(tc.total), tc.limit)
		withBodies := withObjectBodies(decodedCache)
		if s4dbCache != tc.wantS4DB || decodedCache != tc.wantDecoded || withBodies != tc.wantTotal {
			t.Errorf("%s: got (%d, %d, %d), want (%d, %d, %d)", tc.name,
				s4dbCache, decodedCache, withBodies, tc.wantS4DB, tc.wantDecoded, tc.wantTotal)
		}

		// Bound their sum by the limit.
		if sum := s4dbCache + withBodies; tc.limit >= giB && sum > tc.limit*21/100 {
			t.Errorf("%s: caches take %d of a %d limit", tc.name, sum, tc.limit)
		}
	}
}

// TestServeGCPercentForLimit verifies that small memory budgets keep GOGC=50
// while budgets above 2 GiB use GOGC=100.
func TestServeGCPercentForLimit(t *testing.T) {
	const giB int64 = 1 << 30
	cases := []struct {
		name  string
		limit int64
		want  int
	}{
		{name: "1GiB", limit: giB, want: serveGCPercent},
		{name: "2GiB", limit: 2 * giB, want: serveGCPercent},
		{name: "2GiB+1", limit: 2*giB + 1, want: serveHighMemGCPercent},
		{name: "4GiB", limit: 4 * giB, want: serveHighMemGCPercent},
	}
	for _, tc := range cases {
		if got := serveGCPercentForLimit(tc.limit); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestSetServeMemoryLimit applies the budgets to the process's caches under an
// operator's memory limit and explicit budgets, and checks that the limit stays
// as the operator set it, that a malformed budget is ignored, and that only an
// operator's GOGC replaces the default percent.
func TestSetServeMemoryLimit(t *testing.T) {
	// Restore the process-wide limit and budgets after the test.
	prevLimit := debug.SetMemoryLimit(-1)
	prevPercent := debug.SetGCPercent(100)
	prevS4DB := s4db.SharedCacheBytes()
	t.Cleanup(func() {
		debug.SetMemoryLimit(prevLimit)
		debug.SetGCPercent(prevPercent)
		s4db.SetSharedCacheBytes(prevS4DB)
		block.SetSharedDecodedBlockCacheMaxCost(block.DefaultDecodedBlockCacheMaxCost)
	})

	// Stand in for the runtime reading GOMEMLIMIT at startup. The explicit s4db
	// budget wins, and the decoded one is malformed, so the limit sizes it.
	const limit = 1 << 30
	t.Setenv("GOMEMLIMIT", "1GiB")
	t.Setenv("GOGC", "")
	t.Setenv(serveS4DBCacheBytesEnv, "100000000")
	t.Setenv(serveDecodedCacheBytesEnv, "lots")
	debug.SetMemoryLimit(limit)
	total, err := hostmem.Total()
	if err != nil {
		t.Skipf("host memory: %v", err)
	}
	_, wantDecoded := serveLimitCacheBudgets(total, limit)
	setServeMemoryLimit(logrus.NewEntry(logrus.New()))

	// Check the limit and the budgets that reached the caches.
	if got := debug.SetMemoryLimit(-1); got != limit {
		t.Errorf("memory limit = %d, want the operator's %d", got, limit)
	}
	if got := s4db.SharedCacheBytes(); got != 100000000 {
		t.Errorf("s4db cache = %d, want the explicit budget", got)
	}
	if got := block.SharedDecodedBlockCacheSnapshot().MaxCost; got != withObjectBodies(wantDecoded) {
		t.Errorf("decoded cache = %d, want %d", got, withObjectBodies(wantDecoded))
	}

	// Check the default percent under a 1 GiB limit, a 4 GiB limit, and an
	// operator override.
	if got := debug.SetGCPercent(80); got != serveGCPercent {
		t.Errorf("GC percent (1GiB) = %d, want %d", got, serveGCPercent)
	}
	t.Setenv("GOMEMLIMIT", "4GiB")
	debug.SetMemoryLimit(4 << 30)
	setServeMemoryLimit(logrus.NewEntry(logrus.New()))
	if got := debug.SetGCPercent(80); got != serveHighMemGCPercent {
		t.Errorf("GC percent (4GiB) = %d, want %d", got, serveHighMemGCPercent)
	}
	t.Setenv("GOGC", "80")
	setServeMemoryLimit(logrus.NewEntry(logrus.New()))
	if got := debug.SetGCPercent(100); got != 80 {
		t.Errorf("GC percent = %d, want the operator's 80", got)
	}
}
