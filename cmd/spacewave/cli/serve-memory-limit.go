//go:build !js

package spacewave_cli

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"

	"github.com/s4wave/spacewave/bldr/util/hostmem"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/world"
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

	// serveLimitS4DBCacheShare is the divisor of an operator's GOMEMLIMIT that
	// sets the shared s4db block cache budget, within the same clamp.
	serveLimitS4DBCacheShare = 8
	// serveLimitDecodedCacheShare is the divisor of an operator's GOMEMLIMIT
	// that sets the decoded-block cache budget, within the same clamp.
	serveLimitDecodedCacheShare = 16
	// serveLimitHostShare is the divisor of physical memory that caps the
	// GOMEMLIMIT caches are sized from, so a limit near or above the host's
	// memory does not fill a small host with caches.
	serveLimitHostShare = 4

	// serveCursorPoolShare is the divisor of the decoded-block cache budget that
	// sets the object body cursor pool's, clamped to
	// [minServeCursorPoolBytes, maxServeCursorPoolBytes].
	serveCursorPoolShare = 4
	// minServeCursorPoolBytes is the smallest cursor pool budget serve picks.
	minServeCursorPoolBytes int64 = 8 << 20
	// maxServeCursorPoolBytes caps the cursor pool budget.
	maxServeCursorPoolBytes int64 = 64 << 20

	// serveS4DBCacheBytesEnv sets the shared s4db block cache budget in bytes.
	serveS4DBCacheBytesEnv = "SPACEWAVE_S4DB_CACHE_BYTES"
	// serveDecodedCacheBytesEnv sets the shared decoded-block cache budget in
	// bytes.
	serveDecodedCacheBytesEnv = "SPACEWAVE_DECODED_CACHE_BYTES"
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

// serveLimitCacheBudgets derives the shared s4db and decoded-block cache budgets
// from the operator's soft Go memory limit on a host of total bytes. A 4 GiB
// limit on a host of 16 GiB or more reaches both ceilings, a fifth of the limit
// with the cursor pool.
func serveLimitCacheBudgets(total uint64, limit int64) (s4dbCache, decodedCache int64) {
	// Take the limit, within the host's share, as the memory to divide.
	base := min(limit, int64(total/serveLimitHostShare)) // #nosec G115 -- a fraction of physical RAM fits in int64.

	// Give each cache its share within its clamp.
	s4dbCache = min(max(base/serveLimitS4DBCacheShare, minServeS4DBCacheBytes), maxServeS4DBCacheBytes)
	decodedCache = min(max(base/serveLimitDecodedCacheShare, minServeDecodedCacheBytes), maxServeDecodedCacheBytes)
	return s4dbCache, decodedCache
}

// serveCursorPoolBudget derives the object body cursor pool's budget from the
// decoded-block cache's.
func serveCursorPoolBudget(decodedCache int64) int64 {
	return min(max(decodedCache/serveCursorPoolShare, minServeCursorPoolBytes), maxServeCursorPoolBytes)
}

// serveBudgetFromEnv returns the byte budget the environment variable name sets,
// or derived when it is unset or not a positive integer.
func serveBudgetFromEnv(le *logrus.Entry, name string, derived int64) int64 {
	// Keep the derived budget when the operator set none.
	val := os.Getenv(name)
	if val == "" {
		return derived
	}

	// Refuse a budget the caches cannot take.
	budget, err := strconv.ParseInt(val, 10, 64)
	if err != nil || budget <= 0 {
		le.WithField("env", name).WithField("value", val).Warn("ignoring cache budget that is not a positive number of bytes")
		return derived
	}
	return budget
}

// setServeMemoryLimit sizes the daemon's shared read caches and soft Go memory
// limit. Without a limit the collector lets the heap grow to twice its live
// size; without host-scaled caches an 18 GB laptop fills 768 MiB of caches on
// startup. An operator's GOMEMLIMIT stays in force and sizes the caches, and
// SPACEWAVE_S4DB_CACHE_BYTES and SPACEWAVE_DECODED_CACHE_BYTES set theirs
// outright.
func setServeMemoryLimit(le *logrus.Entry) {
	// Read physical memory to derive proportional cache and heap budgets.
	total, err := hostmem.Total()
	if err != nil {
		le.WithError(err).Warn("leaving memory limit and shared cache budgets at defaults")
		return
	}
	s4dbCache, decodedCache, limit := serveMemoryBudgets(total)

	// Size the caches from the operator's GOMEMLIMIT, which the runtime has
	// already parsed and applied. GOMEMLIMIT=off gives no size to share.
	operatorLimit := os.Getenv("GOMEMLIMIT") != ""
	if operatorLimit {
		limit = debug.SetMemoryLimit(-1)
		if limit != math.MaxInt64 {
			s4dbCache, decodedCache = serveLimitCacheBudgets(total, limit)
		}
	}

	// Let an explicit budget replace the derived one.
	s4dbCache = serveBudgetFromEnv(le, serveS4DBCacheBytesEnv, s4dbCache)
	decodedCache = serveBudgetFromEnv(le, serveDecodedCacheBytesEnv, decodedCache)
	cursorPool := serveCursorPoolBudget(decodedCache)

	// Scale the process-wide caches before volumes open.
	s4db.SetSharedCacheBytes(s4dbCache)
	block.SetSharedDecodedBlockCacheMaxCost(decodedCache)
	world.SetSharedObjectBodyCursorMaxBytes(cursorPool)

	// Apply the derived soft memory limit unless the operator set one.
	if !operatorLimit {
		debug.SetMemoryLimit(limit)
	}
	le.WithFields(logrus.Fields{
		"s4db-cache-bytes":    s4dbCache,
		"decoded-cache-bytes": decodedCache,
		"cursor-pool-bytes":   cursorPool,
		"memory-limit-bytes":  limit,
	}).Info("configured serve memory budgets")
}
