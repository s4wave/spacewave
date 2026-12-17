//go:build !js

package spacewave_cli

import (
	"os"
	"runtime/debug"

	"github.com/s4wave/spacewave/bldr/util/hostmem"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/sirupsen/logrus"
)

const (
	// serveMemoryShare is the divisor of physical memory that sets the daemon's
	// default soft memory limit.
	serveMemoryShare = 10
	// minServeMemoryLimit is the smallest default soft memory limit in bytes.
	minServeMemoryLimit = 1 << 30

	// serveS4DBCacheShare is the divisor of physical memory that sets the
	// shared s4db block cache budget, clamped to [minServeS4DBCacheBytes, maxServeS4DBCacheBytes].
	serveS4DBCacheShare = 128
	// minServeS4DBCacheBytes is the smallest shared s4db cache budget serve picks.
	minServeS4DBCacheBytes int64 = 64 << 20
	// maxServeS4DBCacheBytes caps the shared s4db cache budget on large hosts.
	maxServeS4DBCacheBytes int64 = 512 << 20

	// serveDecodedCacheShare is the divisor of physical memory that sets the
	// shared decoded-block cache and read-cache budget, clamped to
	// [minServeDecodedCacheBytes, maxServeDecodedCacheBytes].
	serveDecodedCacheShare = 192
	// minServeDecodedCacheBytes is the smallest decoded-block cache budget serve picks.
	minServeDecodedCacheBytes int64 = 48 << 20
	// maxServeDecodedCacheBytes caps the decoded-block cache budget on large hosts.
	maxServeDecodedCacheBytes int64 = block.DefaultDecodedBlockCacheMaxCost
)

// serveMemoryBudgets derives the daemon's shared s4db block cache budget,
// shared decoded-block cache budget, and soft Go memory limit from host
// physical memory. Large hosts (>= 64 GiB) keep the full 512 MiB / 256 MiB
// cache ceilings, while 16-18 GiB laptops avoid dedicating gigabytes to caches
// and a 4 GiB soft-limit floor.
func serveMemoryBudgets(total uint64) (s4dbCache, decodedCache, memLimit int64) {
	// Derive bounded shared cache budgets from physical memory.
	s4dbShare := int64(total / serveS4DBCacheShare)       // #nosec G115 -- a fraction of physical RAM fits in int64.
	decodedShare := int64(total / serveDecodedCacheShare) // #nosec G115 -- a fraction of physical RAM fits in int64.
	s4dbCache = min(max(s4dbShare, minServeS4DBCacheBytes), maxServeS4DBCacheBytes)
	decodedCache = min(max(decodedShare, minServeDecodedCacheBytes), maxServeDecodedCacheBytes)

	// Derive the soft Go memory limit with a 1 GiB floor.
	memShare := int64(total / serveMemoryShare) // #nosec G115 -- a fraction of physical RAM fits in int64.
	memLimit = max(memShare, minServeMemoryLimit)
	return s4dbCache, decodedCache, memLimit
}

// setServeMemoryLimit sizes the daemon's shared read caches and soft Go memory
// limit from host physical memory. Without a limit the collector lets the heap
// grow to twice its live size; without host-scaled caches an 18 GB laptop fills
// 768 MiB of caches on startup. Honors GOMEMLIMIT when set by the operator.
func setServeMemoryLimit(le *logrus.Entry) {
	// Read physical memory to derive proportional cache and heap budgets.
	total, err := hostmem.Total()
	if err != nil {
		le.WithError(err).Warn("leaving memory limit and shared cache budgets at defaults")
		return
	}
	s4dbCache, decodedCache, limit := serveMemoryBudgets(total)

	// Scale the process-wide s4db and decoded-block caches before volumes open.
	s4db.SetSharedCacheBytes(s4dbCache)
	block.SetSharedDecodedBlockCacheMaxCost(decodedCache)
	fields := logrus.Fields{
		"s4db-cache-bytes":    s4dbCache,
		"decoded-cache-bytes": decodedCache,
	}

	// Apply the derived soft memory limit unless the operator set GOMEMLIMIT.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(limit)
		fields["memory-limit-bytes"] = limit
	}
	le.WithFields(fields).Info("configured serve memory budgets")
}
