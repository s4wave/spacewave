package resource_world

import (
	"encoding/binary"
	"math/rand/v2"
	"sync"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// defaultObjectBodyReuseCap bounds each ring-evicted tracking map in the
// process-local reuse tracker so telemetry never grows with workload size.
const defaultObjectBodyReuseCap = 4096

// nextObjectBodySubscriberID assigns anonymous monotonic local IDs to World
// Resource mounts so reuse counters never retain peer IDs or credentials.
var nextObjectBodySubscriberID atomic.Uint64

// defaultObjectBodyReuseTracker records bounded process-local object body
// reuse statistics across WorldStateResource.GetObjectBodiesBatch calls.
var defaultObjectBodyReuseTracker = NewObjectBodyReuseTracker(defaultObjectBodyReuseCap)

// DefaultObjectBodyReuseTracker returns the process-local bounded object body
// reuse tracker.
func DefaultObjectBodyReuseTracker() *ObjectBodyReuseTracker {
	return defaultObjectBodyReuseTracker
}

// ObjectBodyReuseSnapshot is a point-in-time copy of bounded object body reuse
// counters. Every counter uses anonymous process-local hashes and never records
// object keys, credentials, peer IDs, or body payloads.
type ObjectBodyReuseSnapshot struct {
	// Requests counts completed or in-progress GetObjectBodiesBatch calls.
	Requests uint64
	// Pages counts streamed GetObjectBodiesBatch response pages.
	Pages uint64
	// ReturnedBodies counts returned ObjectBody entries with Exists set.
	ReturnedBodies uint64
	// ReturnedBodyBytes counts serialized body bytes returned across pages.
	ReturnedBodyBytes uint64
	// SameSubscriberSameSnapshotRepeats counts unchanged object revisions read
	// again by the same subscriber and access scope at the same World seqno.
	SameSubscriberSameSnapshotRepeats uint64
	// SameSubscriberCrossSnapshotRepeats counts unchanged object revisions read
	// again by the same subscriber and access scope across a later World seqno.
	SameSubscriberCrossSnapshotRepeats uint64
	// SameSubscriberUnchangedBytes counts body bytes returned for unchanged
	// object revisions repeated by the same subscriber and access scope.
	SameSubscriberUnchangedBytes uint64
	// CrossSubscriberSameRevRepeats counts object revisions read by a different
	// subscriber than the one that first observed that revision in the window.
	CrossSubscriberSameRevRepeats uint64
	// CrossSubscriberSameBytesRepeats counts non-empty bodies whose bytes match
	// a body previously read by a different subscriber in the window.
	CrossSubscriberSameBytesRepeats uint64
	// CrossSubscriberSharedBytes counts body bytes for cross-subscriber matches.
	CrossSubscriberSharedBytes uint64
	// ScopeChanges counts times a subscriber presented a different access scope
	// hash than on its previous observation in the window.
	ScopeChanges uint64
	// Evictions counts entries evicted to keep tracking maps within their cap.
	Evictions uint64
}

// subRevKey identifies one object revision within one subscriber and scope.
type subRevKey struct {
	// subscriber is the anonymous local mount ID.
	subscriber uint64
	// scope is the seeded hash of the mount's access scope.
	scope uint64
	// revHash is the seeded hash of space, object key, rev, and mod_seqno.
	revHash uint64
}

// boundedRingMap maps K to V with FIFO eviction at a fixed capacity.
type boundedRingMap[K comparable, V any] struct {
	// cap is the maximum entry count.
	cap int
	// m stores the active entries.
	m map[K]V
	// ring stores inserted keys in FIFO order.
	ring []K
	// head indexes the oldest key in ring.
	head int
}

// newBoundedRingMap builds a bounded map capped at limit entries.
func newBoundedRingMap[K comparable, V any](limit int) boundedRingMap[K, V] {
	if limit < 1 {
		limit = 1
	}
	return boundedRingMap[K, V]{
		cap: limit,
		m:   make(map[K]V, min(limit, 64)),
	}
}

// get returns the value for k, if present.
func (b *boundedRingMap[K, V]) get(k K) (V, bool) {
	v, ok := b.m[k]
	return v, ok
}

// put inserts or updates k with v, evicting the oldest key when at capacity,
// and reports whether an entry was evicted.
func (b *boundedRingMap[K, V]) put(k K, v V) bool {
	// Update existing entries in place without changing ring position.
	if _, ok := b.m[k]; ok {
		b.m[k] = v
		return false
	}

	// Evict the oldest key when the ring reached capacity.
	evicted := false
	if len(b.m) >= b.cap {
		oldest := b.ring[b.head]
		delete(b.m, oldest)
		b.ring[b.head] = k
		b.head++
		if b.head >= len(b.ring) {
			b.head = 0
		}
		b.m[k] = v
		evicted = true
		return evicted
	}

	// Append into the ring while below capacity.
	b.ring = append(b.ring, k)
	b.m[k] = v
	return false
}

// reset clears all retained entries while preserving capacity.
func (b *boundedRingMap[K, V]) reset() {
	clear(b.m)
	b.ring = b.ring[:0]
	b.head = 0
}

// ObjectBodyReuseTracker classifies repeated object body reads by subscriber,
// access scope, and World snapshot using bounded process-local hashed maps.
// It never stores or logs raw keys, credentials, peer IDs, or body payloads.
type ObjectBodyReuseTracker struct {
	// seed randomizes process-local hashes so IDs cannot correlate externally.
	seed uint64
	// mtx guards stats and the bounded maps below.
	mtx sync.Mutex
	// stats holds cumulative reuse counters.
	stats ObjectBodyReuseSnapshot
	// subScopes records the last scope hash observed for each subscriber.
	subScopes boundedRingMap[uint64, uint64]
	// subRevs maps (subscriber, scope, revHash) to the last World seqno seen.
	subRevs boundedRingMap[subRevKey, uint64]
	// revSubs maps revHash to the first subscriber that observed it.
	revSubs boundedRingMap[uint64, uint64]
	// bodySubs maps bodyHash to the first subscriber that observed it.
	bodySubs boundedRingMap[uint64, uint64]
}

// NewObjectBodyReuseTracker returns a bounded tracker retaining at most
// maxEntries keys per classification map.
func NewObjectBodyReuseTracker(maxEntries int) *ObjectBodyReuseTracker {
	if maxEntries <= 0 {
		maxEntries = defaultObjectBodyReuseCap
	}
	return &ObjectBodyReuseTracker{
		seed:      rand.Uint64(), // #nosec G404 -- local hash seed, not cryptographic material.
		subScopes: newBoundedRingMap[uint64, uint64](maxEntries),
		subRevs:   newBoundedRingMap[subRevKey, uint64](maxEntries),
		revSubs:   newBoundedRingMap[uint64, uint64](maxEntries),
		bodySubs:  newBoundedRingMap[uint64, uint64](maxEntries),
	}
}

// Snapshot returns a copy of the tracker's counters.
func (t *ObjectBodyReuseTracker) Snapshot() ObjectBodyReuseSnapshot {
	if t == nil {
		return ObjectBodyReuseSnapshot{}
	}
	t.mtx.Lock()
	defer t.mtx.Unlock()
	return t.stats
}

// Reset clears the tracker's counters and bounded maps.
func (t *ObjectBodyReuseTracker) Reset() {
	// Return early on nil receivers, then reset stats and ring maps under lock.
	if t == nil {
		return
	}
	t.mtx.Lock()
	defer t.mtx.Unlock()
	t.stats = ObjectBodyReuseSnapshot{}
	t.subScopes.reset()
	t.subRevs.reset()
	t.revSubs.reset()
	t.bodySubs.reset()
}

// RecordRequest counts one GetObjectBodiesBatch invocation for subscriber and
// access scope, noting scope transitions for that subscriber.
func (t *ObjectBodyReuseTracker) RecordRequest(subscriberID, scopeHash uint64) {
	// Return early on nil receivers, then record the request and any scope change.
	if t == nil {
		return
	}
	t.mtx.Lock()
	defer t.mtx.Unlock()
	t.stats.Requests++
	if prevScope, ok := t.subScopes.get(subscriberID); ok && prevScope != scopeHash {
		t.stats.ScopeChanges++
	}
	if t.subScopes.put(subscriberID, scopeHash) {
		t.stats.Evictions++
	}
}

// RecordPage classifies every existing body in resp for subscriberID and
// scopeHash at resp.GetWorldSeqno(), hashing inputs outside the lock.
func (t *ObjectBodyReuseTracker) RecordPage(
	subscriberID uint64,
	scopeHash uint64,
	spaceID string,
	resp *s4wave_world.GetObjectBodiesBatchResponse,
) {
	// Skip empty pages or disabled trackers.
	if t == nil || resp == nil {
		return
	}

	// Precompute process-local hashes outside the tracker mutex.
	type bodyObs struct {
		revHash  uint64
		bodyHash uint64
		bodyLen  uint64
		hasBody  bool
	}
	bodies := resp.GetBodies()
	var obsBuf [32]bodyObs
	obs := obsBuf[:0]
	if len(bodies) > len(obsBuf) {
		obs = make([]bodyObs, 0, len(bodies))
	}
	for _, body := range bodies {
		if !body.GetExists() || body.GetWithheldSize() != 0 || !body.GetMissingRoot().GetEmpty() {
			continue
		}
		raw := body.GetBody()
		item := bodyObs{
			revHash: t.hashObjectRev(spaceID, body.GetObjectKey(), body.GetRev(), body.GetModSeqno()),
			bodyLen: uint64(len(raw)),
			hasBody: len(raw) > 0,
		}
		if item.hasBody {
			item.bodyHash = t.hashBodyBytes(raw)
		}
		obs = append(obs, item)
	}

	// Update bounded counters under a single lock acquisition per page.
	worldSeqno := resp.GetWorldSeqno()
	t.mtx.Lock()
	defer t.mtx.Unlock()
	t.stats.Pages++
	for _, item := range obs {
		t.stats.ReturnedBodies++
		t.stats.ReturnedBodyBytes += item.bodyLen

		// Classify same-subscriber repeat vs first observation in this scope.
		key := subRevKey{subscriber: subscriberID, scope: scopeHash, revHash: item.revHash}
		if lastSeqno, ok := t.subRevs.get(key); ok {
			if lastSeqno == worldSeqno {
				t.stats.SameSubscriberSameSnapshotRepeats++
			} else {
				t.stats.SameSubscriberCrossSnapshotRepeats++
			}
			t.stats.SameSubscriberUnchangedBytes += item.bodyLen
		}
		if t.subRevs.put(key, worldSeqno) {
			t.stats.Evictions++
		}

		// Classify cross-subscriber reuse of the same object revision.
		if firstSub, ok := t.revSubs.get(item.revHash); ok {
			if firstSub != subscriberID {
				t.stats.CrossSubscriberSameRevRepeats++
			}
		} else if t.revSubs.put(item.revHash, subscriberID) {
			t.stats.Evictions++
		}

		// Classify cross-subscriber reuse of identical body bytes.
		if item.hasBody {
			if firstSub, ok := t.bodySubs.get(item.bodyHash); ok {
				if firstSub != subscriberID {
					t.stats.CrossSubscriberSameBytesRepeats++
					t.stats.CrossSubscriberSharedBytes += item.bodyLen
				}
			} else if t.bodySubs.put(item.bodyHash, subscriberID) {
				t.stats.Evictions++
			}
		}
	}
}

// hashScope hashes access scope metadata with the tracker's random seed.
func (t *ObjectBodyReuseTracker) hashScope(spaceID, engineID string, readOnlyScope bool, scope *worldReadScope) uint64 {
	// Seed the digest and hash the Space and engine identifiers.
	var d xxhash.Digest
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], t.seed^0x517cc1b727220a95)
	_, _ = d.Write(buf[:])
	_, _ = d.WriteString(spaceID)
	_, _ = d.WriteString("\x00")
	_, _ = d.WriteString(engineID)

	// Fold the read-only flag into the digest.
	_, _ = d.WriteString("\x00")
	if readOnlyScope {
		_, _ = d.WriteString("\x01")
	} else {
		_, _ = d.WriteString("\x00")
	}

	// Fold compiled cross-space read-scope allow-list entries when present.
	if scope != nil {
		for _, typeID := range scope.allowedTypes {
			_, _ = d.WriteString("\x02")
			_, _ = d.WriteString(typeID)
			for _, prefix := range scope.byType[typeID] {
				_, _ = d.WriteString("\x03")
				_, _ = d.WriteString(prefix)
			}
		}
	}
	return d.Sum64()
}

// hashObjectRev hashes an object's space, key, revision, and ModSeqno with the
// tracker's process-local seed without retaining the key.
func (t *ObjectBodyReuseTracker) hashObjectRev(spaceID, objectKey string, rev, modSeqno uint64) uint64 {
	// Seed the digest with the local salt, revision, and modification seqno.
	var d xxhash.Digest
	var buf [24]byte
	binary.LittleEndian.PutUint64(buf[0:8], t.seed^0x9e3779b97f4a7c15)
	binary.LittleEndian.PutUint64(buf[8:16], rev)
	binary.LittleEndian.PutUint64(buf[16:24], modSeqno)
	_, _ = d.Write(buf[:])

	// Mix in the Space ID and object key and return the 64-bit hash.
	_, _ = d.WriteString(spaceID)
	_, _ = d.WriteString("\x00")
	_, _ = d.WriteString(objectKey)
	return d.Sum64()
}

// hashBodyBytes hashes raw body bytes with the tracker's process-local seed.
func (t *ObjectBodyReuseTracker) hashBodyBytes(body []byte) uint64 {
	// Seed the digest with the local salt and byte length, then hash body.
	var d xxhash.Digest
	var buf [16]byte
	binary.LittleEndian.PutUint64(buf[0:8], t.seed^0xbf58476d1ce4e5b9)
	binary.LittleEndian.PutUint64(buf[8:16], uint64(len(body)))
	_, _ = d.Write(buf[:])
	_, _ = d.Write(body)
	return d.Sum64()
}
