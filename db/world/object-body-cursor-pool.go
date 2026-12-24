package world

import (
	"sync"
	"sync/atomic"
)

// defaultObjectBodyCursorPoolMaxBytes bounds aggregate verified object body
// bytes retained across all production ObjectBodyCursors in a process that sets
// no budget of its own, such as a browser worker.
const defaultObjectBodyCursorPoolMaxBytes int64 = 8 << 20

// ObjectBodyCursorStats reports process-wide live metrics for production
// ObjectBodyCursors without recording keys, credentials, or body contents.
type ObjectBodyCursorStats struct {
	// MaxAggregateBytes is the process-wide retained byte limit across cursors.
	MaxAggregateBytes int64
	// RetainedBytes is the bytes currently held across all live cursors.
	RetainedBytes int64
	// ActiveCursors is the number of currently registered live cursors.
	ActiveCursors int64
	// Requests counts conditional ReadStatePage / ReadState calls.
	Requests uint64
	// UnchangedSkips counts object body fetches skipped via matching revision.
	UnchangedSkips uint64
	// UnchangedSkipBytes counts retained body bytes served without re-fetching.
	UnchangedSkipBytes uint64
	// FullFetches counts object body entries fetched from the World store.
	FullFetches uint64
	// Evictions counts retained entries evicted for per-cursor or pool budget.
	Evictions uint64
	// Invalidations counts entries dropped by change-stream invalidation.
	Invalidations uint64
	// Resets counts full cursor resets (gaps, disconnects, revocation, close).
	Resets uint64
}

// ObjectBodyCursorPool enforces an aggregate retained-byte ceiling across
// independent subscriber-private ObjectBodyCursors without ever sharing
// plaintext between them. Lock ordering is always pool.mtx before cursor.mtx.
type ObjectBodyCursorPool struct {
	// maxBytes is the hard aggregate retained byte ceiling across cursors.
	maxBytes atomic.Int64
	// held tracks aggregate retained bytes across all registered cursors.
	held atomic.Int64
	// activeCursors tracks the number of currently registered live cursors.
	activeCursors atomic.Int64
	// requests counts conditional page reads across pooled cursors.
	requests atomic.Uint64
	// unchangedSkips counts body fetches avoided via verified revision match.
	unchangedSkips atomic.Uint64
	// unchangedSkipBytes counts body bytes served without re-fetching.
	unchangedSkipBytes atomic.Uint64
	// fullFetches counts body entries read from the store.
	fullFetches atomic.Uint64
	// evictions counts entries evicted to stay within per-cursor or pool cap.
	evictions atomic.Uint64
	// invalidations counts entries removed by change-stream notifications.
	invalidations atomic.Uint64
	// resets counts full cursor resets.
	resets atomic.Uint64

	// mtx guards cursors and nextTrim for cross-cursor eviction.
	mtx sync.Mutex
	// cursors lists registered live cursors for round-robin eviction.
	cursors []*ObjectBodyCursor
	// nextTrim is the round-robin index into cursors.
	nextTrim int
}

// NewObjectBodyCursorPool creates a pool enforcing maxBytes aggregate retained
// body bytes across all cursors bound to it.
func NewObjectBodyCursorPool(maxBytes int64) *ObjectBodyCursorPool {
	if maxBytes <= 0 {
		maxBytes = defaultObjectBodyCursorPoolMaxBytes
	}
	p := &ObjectBodyCursorPool{}
	p.maxBytes.Store(maxBytes)
	return p
}

// defaultObjectBodyCursorPool holds the process-wide pool used by production
// EngineResource mounts.
var defaultObjectBodyCursorPool = sync.OnceValue(func() *ObjectBodyCursorPool {
	return NewObjectBodyCursorPool(defaultObjectBodyCursorPoolMaxBytes)
})

// DefaultObjectBodyCursorPool returns the process-wide pool bounding aggregate
// retained bytes across all production ObjectBodyCursors.
func DefaultObjectBodyCursorPool() *ObjectBodyCursorPool {
	return defaultObjectBodyCursorPool()
}

// SetSharedObjectBodyCursorMaxBytes sets the aggregate retained byte ceiling of
// the process-wide pool, evicting any excess. Non-positive ceilings are ignored.
func SetSharedObjectBodyCursorMaxBytes(maxBytes int64) {
	DefaultObjectBodyCursorPool().SetMaxBytes(maxBytes)
}

// SharedObjectBodyCursorStats returns a lock-free snapshot of the process-wide
// ObjectBodyCursor pool's live counters and retained bytes.
func SharedObjectBodyCursorStats() ObjectBodyCursorStats {
	return DefaultObjectBodyCursorPool().Stats()
}

// Stats returns a point-in-time snapshot of the pool's budget, holdings, and
// cumulative counters.
func (p *ObjectBodyCursorPool) Stats() ObjectBodyCursorStats {
	if p == nil {
		return ObjectBodyCursorStats{}
	}
	return ObjectBodyCursorStats{
		MaxAggregateBytes:  p.maxBytes.Load(),
		RetainedBytes:      p.held.Load(),
		ActiveCursors:      p.activeCursors.Load(),
		Requests:           p.requests.Load(),
		UnchangedSkips:     p.unchangedSkips.Load(),
		UnchangedSkipBytes: p.unchangedSkipBytes.Load(),
		FullFetches:        p.fullFetches.Load(),
		Evictions:          p.evictions.Load(),
		Invalidations:      p.invalidations.Load(),
		Resets:             p.resets.Load(),
	}
}

// SetMaxBytes sets the pool's aggregate retained byte ceiling and evicts from
// its cursors in turn down to it. A cursor keeps the cap of its own it was made
// with. A body recorded during the call may exceed a lowered ceiling until the
// next one is recorded. Non-positive ceilings are ignored.
func (p *ObjectBodyCursorPool) SetMaxBytes(maxBytes int64) {
	// Ignore a missing pool or ceiling.
	if p == nil || maxBytes <= 0 {
		return
	}

	// Publish the ceiling and trim every cursor to it.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.maxBytes.Store(maxBytes)
	p.trimLocked(0, nil)
}

// register adds c to the pool's live cursor list.
func (p *ObjectBodyCursorPool) register(c *ObjectBodyCursor) {
	// Append c under p.mtx and increment the live cursor count.
	if p == nil || c == nil {
		return
	}
	p.mtx.Lock()
	p.cursors = append(p.cursors, c)
	p.mtx.Unlock()
	p.activeCursors.Add(1)
}

// unregister removes c from the pool's live cursor list.
func (p *ObjectBodyCursorPool) unregister(c *ObjectBodyCursor) {
	// Swap-remove c from p.cursors under p.mtx.
	if p == nil || c == nil {
		return
	}
	p.mtx.Lock()
	removed := false
	for i, cur := range p.cursors {
		if cur == c {
			last := len(p.cursors) - 1
			p.cursors[i] = p.cursors[last]
			p.cursors[last] = nil
			p.cursors = p.cursors[:last]
			if p.nextTrim >= len(p.cursors) {
				p.nextTrim = 0
			}
			removed = true
			break
		}
	}
	p.mtx.Unlock()

	// Decrement activeCursors when c was still registered.
	if removed {
		p.activeCursors.Add(-1)
	}
}

// evictOthers trims oldest entries from other registered cursors until
// p.held + need fits within p.maxBytes or no other cursor holds bytes.
// Callers must NOT hold any cursor mutex when calling evictOthers.
func (p *ObjectBodyCursorPool) evictOthers(need int64, self *ObjectBodyCursor) {
	// Acquire p.mtx first so lock order stays strictly pool.mtx -> cursor.mtx.
	if p == nil || need <= 0 {
		return
	}
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.trimLocked(need, self)
}

// trimLocked evicts oldest entries round-robin from live cursors other than self
// until p.held + need fits within p.maxBytes or no such cursor holds bytes. The
// caller must hold p.mtx and no cursor mutex.
func (p *ObjectBodyCursorPool) trimLocked(need int64, self *ObjectBodyCursor) {
	maxBytes := p.maxBytes.Load()
	for p.held.Load()+need > maxBytes && len(p.cursors) > 0 {
		progressed := false
		for range len(p.cursors) {
			if p.nextTrim >= len(p.cursors) {
				p.nextTrim = 0
			}
			target := p.cursors[p.nextTrim]
			p.nextTrim++
			if target == self {
				continue
			}
			if freed := target.evictOldest(); freed > 0 {
				progressed = true
				if p.held.Load()+need <= maxBytes {
					return
				}
			}
		}
		if !progressed {
			return
		}
	}
}
