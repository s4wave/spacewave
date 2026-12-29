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
	"github.com/sirupsen/logrus"
)

const (
	// serveGCPercent is the daemon's default GOGC under tight memory budgets
	// (2 GiB or less), bounding steady-state heap growth to 1.5x live size.
	serveGCPercent = 50
	// serveHighMemGCPercent is the daemon's default GOGC when the soft memory
	// limit exceeds serveHighMemGCThreshold, cutting GC frequency roughly in
	// half while GOMEMLIMIT caps heap spikes.
	serveHighMemGCPercent = 100
	// serveHighMemGCThreshold is the soft memory limit above which serve uses
	// serveHighMemGCPercent instead of serveGCPercent.
	serveHighMemGCThreshold int64 = 2 << 30

	// serveMemoryShare is the divisor of physical memory that sets the daemon's
	// default soft memory limit. The limit backs up serveGCPercent when the live
	// heap grows without bound. It must stay well above the live heap of a large
	// Volume, near 1 GiB with bursts past 2 GiB, since the runtime collects
	// continuously once the live heap nears it.
	serveMemoryShare = 4
	// minServeMemoryLimit is the smallest default soft memory limit in bytes.
	minServeMemoryLimit = 1 << 30

	// serveS4DBCacheShare is the divisor of physical memory that sets the
	// shared s4db block cache budget, clamped to [minServeS4DBCacheBytes, maxServeS4DBCacheBytes].
	serveS4DBCacheShare = 64
	// minServeS4DBCacheBytes is the smallest shared s4db cache budget serve picks.
	minServeS4DBCacheBytes int64 = 64 << 20
	// maxServeS4DBCacheBytes caps the shared s4db cache budget on large hosts.
	maxServeS4DBCacheBytes int64 = 512 << 20

	// serveDecodedCacheShare is the divisor of physical memory that sets the
	// shared decoded-block cache and read-cache budget, clamped to
	// [minServeDecodedCacheBytes, maxServeDecodedCacheBytes].
	serveDecodedCacheShare = 128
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

	// serveObjectBodyShare is the divisor of the decoded-block cache budget
	// that sets how much serve adds to it for the object bodies it sends to
	// clients, which the cache keeps as bytes.
	serveObjectBodyShare = 4

	// serveS4DBCacheBytesEnv sets the shared s4db block cache budget in bytes.
	serveS4DBCacheBytesEnv = "SPACEWAVE_S4DB_CACHE_BYTES"
	// serveDecodedCacheBytesEnv sets the shared decoded-block cache budget in
	// bytes.
	serveDecodedCacheBytesEnv = "SPACEWAVE_DECODED_CACHE_BYTES"
)

// serveMemoryBudgets derives the daemon's shared s4db block cache budget,
// shared decoded-block cache budget, and soft Go memory limit from host
// physical memory. Hosts of 32 GiB and more get the full 512 MiB / 256 MiB
// cache ceilings, a 16 GiB laptop gets half of each, and a host of 4 GiB or
// less gets the floors.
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
// with the share for object bodies.
func serveLimitCacheBudgets(total uint64, limit int64) (s4dbCache, decodedCache int64) {
	// Take the limit, within the host's share, as the memory to divide.
	base := min(limit, int64(total/serveLimitHostShare)) // #nosec G115 -- a fraction of physical RAM fits in int64.

	// Give each cache its share within its clamp.
	s4dbCache = min(max(base/serveLimitS4DBCacheShare, minServeS4DBCacheBytes), maxServeS4DBCacheBytes)
	decodedCache = min(max(base/serveLimitDecodedCacheShare, minServeDecodedCacheBytes), maxServeDecodedCacheBytes)
	return s4dbCache, decodedCache
}

// serveGCPercentForLimit returns the daemon's default GOGC for an effective
// soft memory limit. Tight budgets (2 GiB or less) stay at GOGC=50 to cap
// steady-state heap growth, while larger budgets keep Go's default GOGC=100 so
// GOMEMLIMIT bounds spikes without doubling GC frequency.
func serveGCPercentForLimit(limit int64) int {
	if limit > serveHighMemGCThreshold {
		return serveHighMemGCPercent
	}
	return serveGCPercent
}

// withObjectBodies adds the share for object bodies to a derived decoded-block
// cache budget.
func withObjectBodies(decodedCache int64) int64 {
	return decodedCache + decodedCache/serveObjectBodyShare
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

// setServeMemoryLimit sizes the daemon's shared read caches, GC percent and soft
// Go memory limit. Without host-scaled caches an 18 GB laptop fills 768 MiB of
// caches on startup. Budgets above 2 GiB keep GOGC=100 and rely on GOMEMLIMIT
// to cap spikes; tighter budgets use GOGC=50. An operator's GOGC and GOMEMLIMIT
// stay in force. That GOMEMLIMIT also sizes the caches, unless
// SPACEWAVE_S4DB_CACHE_BYTES and SPACEWAVE_DECODED_CACHE_BYTES set them
// outright.
func setServeMemoryLimit(le *logrus.Entry) {
	// Read physical memory to derive proportional cache and heap budgets.
	total, err := hostmem.Total()
	if err != nil {
		if os.Getenv("GOGC") == "" {
			debug.SetGCPercent(serveGCPercent)
		}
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

	// Set the default GC percent from the effective memory limit unless the
	// operator configured GOGC explicitly.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(serveGCPercentForLimit(limit))
	}

	// Let an explicit budget replace the derived one.
	s4dbCache = serveBudgetFromEnv(le, serveS4DBCacheBytesEnv, s4dbCache)
	decodedCache = serveBudgetFromEnv(le, serveDecodedCacheBytesEnv, withObjectBodies(decodedCache))

	// Scale the process-wide caches before volumes open.
	s4db.SetSharedCacheBytes(s4dbCache)
	block.SetSharedDecodedBlockCacheMaxCost(decodedCache)

	// Apply the derived soft memory limit unless the operator set one.
	if !operatorLimit {
		debug.SetMemoryLimit(limit)
	}
	le.WithFields(logrus.Fields{
		"s4db-cache-bytes":    s4dbCache,
		"decoded-cache-bytes": decodedCache,
		"memory-limit-bytes":  limit,
	}).Info("configured serve memory budgets")
}
