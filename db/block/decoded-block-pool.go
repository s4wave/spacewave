package block

import (
	"encoding/binary"
	"hash/maphash"
	"maps"
	"sync"
	"sync/atomic"
)

const (
	// decodedBlockPoolMaxShards bounds the shards of a pool. A shard refuses an
	// entry larger than its budget, and serve lowers the shared pool's budget
	// after it is built, to 60 MiB on a small host. Sixteen shards still hold
	// an object body of 3.75 MiB there.
	decodedBlockPoolMaxShards = 16
	// decodedBlockShardMinCost is the smallest budget a shard gets when the
	// pool is created, so a small pool keeps room for large blocks.
	decodedBlockShardMinCost = 4 << 20
	// decodedBlockProbationDivisor sets the probation queue's share of a
	// shard's budget to one part in this many.
	decodedBlockProbationDivisor = 10
	// decodedBlockMaxFreq caps the lookups an entry remembers, and so the
	// passes of the main queue it survives once lookups stop.
	decodedBlockMaxFreq = 3
	// decodedBlockShardPad separates shards by more than a cache line, so
	// lookups on neighboring shards do not contend.
	decodedBlockShardPad = 128
)

// decodedBlockPoolKey is the pointer-free map key for decodedBlockShard.entries.
// Standard 32-byte hashes populate digest, hashType, and hasDigest inline;
// non-standard refs are interned per shard into extraRefID.
type decodedBlockPoolKey struct {
	// scopeID identifies the owning DecodedBlockCache scope.
	scopeID uint64
	// digest holds the raw 32-byte hash when hasDigest is true.
	digest [32]byte
	// hashType is the protobuf hash.HashType when hasDigest is true.
	hashType int32
	// extraRefID identifies the shard-local interned non-standard ref string.
	extraRefID uint32
	// blockTypeID identifies the interned block type key.
	blockTypeID uint32
	// transformID identifies the interned transform key.
	transformID uint32
	// trustID identifies the interned trust key.
	trustID uint32
	// hasDigest reports whether digest and hashType hold the ref identity.
	hasDigest bool
}

// decodedBlockMetaInterner interns block type, transform, and trust key
// strings into compact uint32 IDs. Lookups read an immutable atomic map
// snapshot so hot cache hits take no lock and bounce no cache line.
type decodedBlockMetaInterner struct {
	// snap holds the current read-only string-to-ID map.
	snap atomic.Pointer[map[string]uint32]
	// mtx serializes additions to toID and byID.
	mtx sync.Mutex
	// toID maps each interned string to its non-zero ID.
	toID map[string]uint32
	// byID holds interned strings indexed by ID, with index 0 reserved for "".
	byID []string
}

// lookup returns the interned ID for s without locking or allocating.
func (in *decodedBlockMetaInterner) lookup(s string) (uint32, bool) {
	// Treat the empty string as ID zero without loading the snapshot.
	if s == "" {
		return 0, true
	}

	// Read the published lookup map without taking mtx.
	m := in.snap.Load()
	if m == nil {
		return 0, false
	}
	id, ok := (*m)[s]
	return id, ok
}

// intern returns the interned ID for s, registering it if absent.
func (in *decodedBlockMetaInterner) intern(s string) uint32 {
	// Fast path reads the immutable snapshot without taking mtx.
	if s == "" {
		return 0
	}
	if id, ok := in.lookup(s); ok {
		return id
	}

	// Acquire mtx and reuse an ID registered by a racing writer.
	in.mtx.Lock()
	defer in.mtx.Unlock()
	if id, ok := in.toID[s]; ok {
		return id
	}
	if in.toID == nil {
		in.toID = make(map[string]uint32)
		in.byID = []string{""}
	}

	// Assign the next ID and publish an immutable snapshot for readers.
	id := uint32(len(in.byID)) //nolint:gosec // distinct cache metadata keys fit in uint32.
	in.toID[s] = id
	in.byID = append(in.byID, s)
	next := maps.Clone(in.toID)
	in.snap.Store(&next)
	return id
}

// lookupString returns the interned string for id, or empty when absent.
func (in *decodedBlockMetaInterner) lookupString(id uint32) string {
	// Reserve ID zero for the empty string.
	if id == 0 {
		return ""
	}

	// Read the interned string under mtx.
	in.mtx.Lock()
	defer in.mtx.Unlock()
	if int(id) >= len(in.byID) {
		return ""
	}
	return in.byID[id]
}

// decodedBlockExtraRefs interns non-standard ref strings per shard with
// reference counts so evicted entries release their strings.
type decodedBlockExtraRefs struct {
	// toID maps each non-standard ref string to its shard-local ID.
	toID map[string]uint32
	// byID maps each shard-local ID to its string and live entry count.
	byID map[uint32]decodedBlockExtraRef
	// nextID allocates shard-local IDs starting at 1.
	nextID uint32
}

// decodedBlockExtraRef tracks one interned non-standard ref string and its
// live entry count within a shard.
type decodedBlockExtraRef struct {
	// value is the marshaled non-standard BlockRef key.
	value string
	// refs counts live shard entries referencing this ID.
	refs int
}

// decodedBlockPool is a byte-budgeted cache of decoded blocks shared by
// scopes. A store is visible to the next lookup and is never refused for being
// new: each World commit replaces the pages from the root to its changed keys,
// and every reader of the new head needs exactly those pages.
//
// Each shard keeps two FIFO queues. A new entry joins the probation queue,
// which holds a tenth of the budget. When it reaches the head of probation it
// moves to the main queue if a lookup found it, and is evicted otherwise, so a
// scan that reads each page once displaces only other probation entries. The
// main queue gives each entry one more pass per remembered lookup. Lookups only
// raise counters under the shard's read lock, and each shard keeps its own
// counters, so lookups on different shards share no cache line.
type decodedBlockPool struct {
	// shards holds the entries by key hash. Nil when caching is disabled.
	shards []decodedBlockShard
	// seed mixes key hashes when selecting shards.
	seed uint64
	// meta interns block type, transform, and trust strings.
	meta decodedBlockMetaInterner
	// maxCost is the budget of the whole pool.
	maxCost atomic.Int64
	// off bypasses the shards from then on, as a disabled pool does.
	off atomic.Bool
	// budget is the shared read-cache budget the pool draws on when set.
	// The pool runs its Reclaim after every store.
	budget *ReadCacheBudget
	// nextEvict rotates the shard ReadCacheEvict starts from.
	nextEvict atomic.Uint64
}

// decodedBlockShard is one lock's share of a pool.
type decodedBlockShard struct {
	// mtx guards entries, extraRefs, and the queues. Lookups take it for reading.
	mtx sync.RWMutex
	// hits and misses count lookups. They share the cache line of mtx, which
	// every lookup writes anyway.
	hits, misses atomic.Uint64
	// entries holds the shard's entries by pointer-free pool key.
	entries map[decodedBlockPoolKey]*decodedBlockPoolEntry
	// extraRefs interns non-standard ref keys held by entries. Nil until used.
	extraRefs *decodedBlockExtraRefs
	// version advances with each accepted store, under mtx.
	version uint64
	// probation holds entries not yet found by a lookup at its head.
	probation decodedBlockQueue
	// main holds entries promoted from probation.
	main decodedBlockQueue
	// stores, rejections and evictions count the shard's other events, and
	// costAdded and costEvicted sum their costs.
	stores, rejections, evictions atomic.Uint64
	costAdded, costEvicted        atomic.Int64
	// retained is the cost of the entries held, readable without mtx.
	retained atomic.Int64
	// count is the number of entries held, readable without mtx. It changes
	// under mtx with entries.
	count atomic.Int64
	// readCost and readSlots are the bytes and the number of slots whose
	// traversal metadata is attached, readable without mtx. They change under
	// mtx with the attachment. readCost is part of retained.
	readCost, readSlots atomic.Int64
	// _ keeps the next shard's lock off this shard's cache lines.
	_ [decodedBlockShardPad]byte
}

// decodedBlockPoolStats sums the counters of a pool's shards.
type decodedBlockPoolStats struct {
	hits, misses, stores, rejections, evictions uint64
	costAdded, costEvicted, retained            int64
	entries, readCost, readSlots                int64
}

// decodedBlockPoolEntry is one cached block in a shard queue.
type decodedBlockPoolEntry struct {
	// key is the entry's pointer-free pool key.
	key decodedBlockPoolKey
	// value is the cached block and the epochs it was stored under.
	value decodedBlockCacheEntry
	// cost is the budget the entry is charged.
	cost int64
	// freq counts lookups since the entry last moved. Lookups raise it under
	// the read lock, so it may pass decodedBlockMaxFreq. Eviction clamps
	// the count.
	freq atomic.Int32
	// queue is the queue holding the entry.
	queue *decodedBlockQueue
	// prev and next link the entry in its queue.
	prev, next *decodedBlockPoolEntry
}

// decodedBlockQueue is a FIFO of entries with their total cost.
type decodedBlockQueue struct {
	// head is the oldest entry and tail the newest.
	head, tail *decodedBlockPoolEntry
	// cost is the total cost of the queued entries.
	cost int64
}

// charge adds delta to the queue's total cost, for an entry of the queue whose
// cost changed in place.
func (q *decodedBlockQueue) charge(delta int64) {
	q.cost += delta
}

// newDecodedBlockPoolShards returns a pool with one shard per
// decodedBlockShardMinCost of maxCost, up to decodedBlockPoolMaxShards.
func newDecodedBlockPoolShards(maxCost int64) *decodedBlockPool {
	// Size the shards from the budget and make their maps.
	n := int(min(max(maxCost/decodedBlockShardMinCost, 1), decodedBlockPoolMaxShards))
	pool := &decodedBlockPool{shards: make([]decodedBlockShard, n), seed: maphash.Bytes(maphash.MakeSeed(), nil)}
	for i := range pool.shards {
		pool.shards[i].entries = make(map[decodedBlockPoolKey]*decodedBlockPoolEntry)
	}
	pool.maxCost.Store(maxCost)
	return pool
}

// joinBudget makes the pool draw on budget, the shared read-cache budget, and
// joins it as the decoded-block member. A pool built disabled joins nothing.
func (p *decodedBlockPool) joinBudget(budget *ReadCacheBudget) {
	if p.shards == nil {
		return
	}
	p.budget = budget
	budget.Join(ReadCacheDecoded, p)
}

// setMaxCost sets the budget of the whole pool and the limit of the shared
// read-cache budget it draws on, so the two stay one setting. Lowering it
// evicts entries from each shard at its next store. A non-positive budget,
// or a pool built disabled, keeps its budget.
func (p *decodedBlockPool) setMaxCost(maxCost int64) {
	// Keep the budget of a disabled pool and refuse a non-positive one.
	if maxCost <= 0 || p.shards == nil {
		return
	}

	// Set the pool's budget, then the shared limit it counts against.
	p.maxCost.Store(maxCost)
	if p.budget != nil {
		p.budget.SetLimit(maxCost)
	}
}

// disable stops the pool from serving or retaining blocks from then on.
func (p *decodedBlockPool) disable() {
	p.off.Store(true)
}

// serving reports whether the pool serves and retains blocks: it was built
// with shards and has not been disabled.
func (p *decodedBlockPool) serving() bool {
	return p.shards != nil && !p.off.Load()
}

// shard returns the shard holding key. For non-standard refs, extra holds
// the marshaled ref string so shard selection does not depend on shard-local
// extraRefID values.
func (p *decodedBlockPool) shard(key decodedBlockPoolKey, extra string) *decodedBlockShard {
	// Mix the fixed metadata fields with the pool seed.
	h := mixHash64(p.seed ^ key.scopeID)
	h = mixHash64(h ^ uint64(key.blockTypeID)<<32 ^ uint64(key.transformID))
	h = mixHash64(h ^ uint64(key.trustID)<<32 ^ uint64(uint32(key.hashType))) //nolint:gosec // hash mixing only.

	// Mix the digest words inline, or hash the non-standard ref string.
	if key.hasDigest {
		h = mixHash64(h ^ binary.LittleEndian.Uint64(key.digest[0:8]))
		h = mixHash64(h ^ binary.LittleEndian.Uint64(key.digest[8:16]))
		h = mixHash64(h ^ binary.LittleEndian.Uint64(key.digest[16:24]))
		h = mixHash64(h ^ binary.LittleEndian.Uint64(key.digest[24:32]))
	} else {
		h = mixHash64(h ^ decodedBlockRefHash(extra))
	}
	return &p.shards[h%uint64(len(p.shards))]
}

// mixHash64 mixes x using SplitMix64 finalization for shard distribution.
func mixHash64(x uint64) uint64 {
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// lookupExtraRef returns the shard-local ID for a non-standard ref string.
// The caller holds s.mtx for reading or writing.
func (s *decodedBlockShard) lookupExtraRef(extra string) (uint32, bool) {
	if s.extraRefs == nil {
		return 0, false
	}
	id, ok := s.extraRefs.toID[extra]
	return id, ok
}

// acquireExtraRef returns the shard-local ID for extra and increments its live
// entry count. The caller holds s.mtx for writing.
func (s *decodedBlockShard) acquireExtraRef(extra string) uint32 {
	// Lazily initialize the per-shard non-standard ref table.
	if s.extraRefs == nil {
		s.extraRefs = &decodedBlockExtraRefs{
			toID: make(map[string]uint32),
			byID: make(map[uint32]decodedBlockExtraRef),
		}
	}

	// Reuse an existing ID or allocate the next non-zero ID.
	if id, ok := s.extraRefs.toID[extra]; ok {
		rec := s.extraRefs.byID[id]
		rec.refs++
		s.extraRefs.byID[id] = rec
		return id
	}
	s.extraRefs.nextID++
	id := s.extraRefs.nextID
	s.extraRefs.toID[extra] = id
	s.extraRefs.byID[id] = decodedBlockExtraRef{value: extra, refs: 1}
	return id
}

// lookupPoolKey resolves key's interned pool key for scopeID without
// allocating. It returns false if any metadata string has not been interned.
func (p *decodedBlockPool) lookupPoolKey(scopeID uint64, key decodedBlockCacheKey) (decodedBlockPoolKey, bool) {
	// Require all three metadata strings to exist in the pool's interner.
	blockTypeID, ok := p.meta.lookup(key.blockType)
	if !ok {
		return decodedBlockPoolKey{}, false
	}
	transformID, ok := p.meta.lookup(key.transform)
	if !ok {
		return decodedBlockPoolKey{}, false
	}
	trustID, ok := p.meta.lookup(key.trust)
	if !ok {
		return decodedBlockPoolKey{}, false
	}
	return decodedBlockPoolKey{
		scopeID:     scopeID,
		digest:      key.ref.digest,
		hashType:    key.ref.hashType,
		blockTypeID: blockTypeID,
		transformID: transformID,
		trustID:     trustID,
		hasDigest:   key.ref.hasDigest,
	}, true
}

// internPoolKey resolves or assigns interned metadata IDs for scopeID and key.
func (p *decodedBlockPool) internPoolKey(scopeID uint64, key decodedBlockCacheKey) decodedBlockPoolKey {
	return decodedBlockPoolKey{
		scopeID:     scopeID,
		digest:      key.ref.digest,
		hashType:    key.ref.hashType,
		blockTypeID: p.meta.intern(key.blockType),
		transformID: p.meta.intern(key.transform),
		trustID:     p.meta.intern(key.trust),
		hasDigest:   key.ref.hasDigest,
	}
}

// metaString returns the interned metadata string for id.
func (p *decodedBlockPool) metaString(id uint32) string {
	return p.meta.lookupString(id)
}

// releaseExtraRef decrements the live entry count for id and removes the
// interned string once no shard entry references it. The caller holds s.mtx.
func (s *decodedBlockShard) releaseExtraRef(id uint32) {
	// Look up the live record for id.
	if s.extraRefs == nil {
		return
	}
	rec, ok := s.extraRefs.byID[id]
	if !ok {
		return
	}

	// Decrement the count and forget the string when no entry remains.
	rec.refs--
	if rec.refs <= 0 {
		delete(s.extraRefs.byID, id)
		delete(s.extraRefs.toID, rec.value)
		return
	}
	s.extraRefs.byID[id] = rec
}

// shardBudget returns the budget of each shard.
func (p *decodedBlockPool) shardBudget() int64 {
	return p.maxCost.Load() / int64(len(p.shards))
}

// stats sums the shards' counters.
func (p *decodedBlockPool) stats() decodedBlockPoolStats {
	var st decodedBlockPoolStats
	for i := range p.shards {
		s := &p.shards[i]
		st.hits += s.hits.Load()
		st.misses += s.misses.Load()
		st.stores += s.stores.Load()
		st.rejections += s.rejections.Load()
		st.evictions += s.evictions.Load()
		st.costAdded += s.costAdded.Load()
		st.costEvicted += s.costEvicted.Load()
		st.retained += s.retained.Load()
		st.entries += s.count.Load()
		st.readCost += s.readCost.Load()
		st.readSlots += s.readSlots.Load()
	}
	return st
}

// lookup resolves key's pool key for scopeID and returns its entry, and
// records the lookup. A key whose metadata was never interned has no entry, so
// it counts as a miss like any other. The pool key is valid only on a hit.
func (p *decodedBlockPool) lookup(scopeID uint64, key decodedBlockCacheKey) (decodedBlockPoolKey, decodedBlockCacheEntry, bool) {
	// Count the miss of an unknown type on the shard its ref selects, so these
	// misses spread over the shards too.
	poolKey, ok := p.lookupPoolKey(scopeID, key)
	if !ok {
		refOnly := decodedBlockPoolKey{
			scopeID:   scopeID,
			digest:    key.ref.digest,
			hashType:  key.ref.hashType,
			hasDigest: key.ref.hasDigest,
		}
		p.shard(refOnly, key.ref.extra).misses.Add(1)
		return decodedBlockPoolKey{}, decodedBlockCacheEntry{}, false
	}

	// Find the entry, which counts the hit or miss.
	entry, ok := p.get(poolKey, key.ref.extra)
	return poolKey, entry, ok
}

// get returns the entry for key and records the lookup.
func (p *decodedBlockPool) get(key decodedBlockPoolKey, extra string) (decodedBlockCacheEntry, bool) {
	// Find the entry and raise its count under the read lock.
	s := p.shard(key, extra)
	s.mtx.RLock()
	var e *decodedBlockPoolEntry
	if key.hasDigest {
		e = s.entries[key]
	} else if id, ok := s.lookupExtraRef(extra); ok {
		key.extraRefID = id
		e = s.entries[key]
	}
	var value decodedBlockCacheEntry
	if e != nil {
		if e.freq.Load() < decodedBlockMaxFreq {
			e.freq.Add(1)
		}
		value = e.value
	}
	s.mtx.RUnlock()

	// Count the hit or miss.
	if e == nil {
		s.misses.Add(1)
		return decodedBlockCacheEntry{}, false
	}
	s.hits.Add(1)
	return value, true
}

// put stores value under key with cost, evicting older entries to stay within
// the shard's budget. It rejects oversized entries and reads older than a
// removal of refKey. A zero refKey denotes an entry with no block ref.
func (p *decodedBlockPool) put(key decodedBlockPoolKey, refKey RefKey, value decodedBlockCacheEntry, cost int64) bool {
	// Refuse an entry larger than a whole shard.
	s := p.shard(key, refKey.extra)
	budget := p.shardBudget()
	if cost > budget {
		s.rejections.Add(1)
		return false
	}

	// Resolve the stripe once and reject reads already stale at lock entry.
	hasRef := refKey != (RefKey{})
	var stripe BlockRemovalStripe
	if hasRef {
		stripe = decodedBlockRemovalStripeForRef(refKey)
	}
	s.mtx.Lock()
	if hasRef && removedStripeSince(stripe, value.durableGen) {
		s.mtx.Unlock()
		s.rejections.Add(1)
		return false
	}

	// Resolve the shard-local ID for non-standard refs before looking up entries.
	if !key.hasDigest {
		if id, ok := s.lookupExtraRef(refKey.extra); ok {
			key.extraRefID = id
		}
	}

	// Charge the candidate provisionally under the shard lock. Keep the old
	// value and its traversal metadata in place until admission commits.
	e := s.entries[key]
	existing := e != nil
	delta := cost
	if existing {
		delta -= e.cost
		e.queue.charge(delta)
	}
	if !existing {
		if !key.hasDigest {
			key.extraRefID = s.acquireExtraRef(refKey.extra)
		}
		e = &decodedBlockPoolEntry{key: key, cost: cost}
		s.probation.push(e)
	}

	// I3: the removal check commits admission after the provisional charge.
	// If backing was lost, undo the charge before it can evict another entry.
	if hasRef && removedStripeSince(stripe, value.durableGen) {
		if existing {
			e.queue.charge(-delta)
		}
		if !existing {
			s.queueRemoveAndRelease(e)
		}
		s.mtx.Unlock()
		s.rejections.Add(1)
		return false
	}

	// Publish the accepted value and charge, or replace the previous version.
	if existing {
		s.retireReadData(e.value.read)
	}
	if !existing {
		s.entries[key] = e
		s.count.Add(1)
	}
	s.version++
	value.version = s.version
	e.value, e.cost = value, cost
	s.retained.Add(delta)

	// Evict until the shard fits its budget, keeping the stored entry.
	var evicted, evictedCost int64
	for s.probation.cost+s.main.cost > budget {
		victim := s.evictOne(budget, e)
		if victim == nil {
			break
		}
		evicted++
		evictedCost += victim.cost
	}
	s.mtx.Unlock()

	// Count the store and the evictions.
	s.stores.Add(1)
	s.costAdded.Add(cost)
	if evicted != 0 {
		s.retained.Add(-evictedCost)
		s.evictions.Add(uint64(evicted))
		s.costEvicted.Add(evictedCost)
	}
	if p.budget != nil {
		p.budget.Reclaim()
	}
	return true
}

// queueRemoveAndRelease unlinks an unpublished entry and releases any
// shard-local extra ref ID acquired for it. The caller holds s.mtx.
func (s *decodedBlockShard) queueRemoveAndRelease(e *decodedBlockPoolEntry) {
	e.queue.remove(e)
	if !e.key.hasDigest {
		s.releaseExtraRef(e.key.extraRefID)
	}
}

// evictOne evicts one entry other than keep and returns it, or nil when keep
// is the only entry. Entries found by a lookup move on instead of leaving, so
// the loop ends within decodedBlockMaxFreq passes over the shard. The caller
// must hold mtx for writing.
func (s *decodedBlockShard) evictOne(budget int64, keep *decodedBlockPoolEntry) *decodedBlockPoolEntry {
	// Bound the existing clock passes even when lock-free readers keep touching
	// nodes while this shard's writer retires entries.
	limit := (len(s.entries) + 1) * (decodedBlockMaxFreq + 1)
	for attempt := range limit {
		// Take from probation while it is over its share, or when main has
		// nothing else, and never the entry being stored.
		fromProbation := s.probation.cost > budget/decodedBlockProbationDivisor
		e := s.main.oldestExcept(keep)
		if fromProbation || e == nil {
			if p := s.probation.oldestExcept(keep); p != nil {
				e, fromProbation = p, true
			} else {
				fromProbation = false
			}
		}
		if e == nil {
			return nil
		}
		e.queue.remove(e)

		// A probation entry found by a lookup moves to main. A main
		// entry found by a lookup gets another pass with one lookup fewer.
		f := min(e.freq.Load(), decodedBlockMaxFreq)
		if e.value.read != nil && e.value.read.recent.Swap(false) {
			f = max(f, 1)
		}
		if f > 0 && attempt+1 < limit {
			if fromProbation {
				e.freq.Store(0)
			} else {
				e.freq.Store(f - 1)
			}
			s.main.push(e)
			continue
		}
		delete(s.entries, e.key)
		if !e.key.hasDigest {
			s.releaseExtraRef(e.key.extraRefID)
		}
		s.count.Add(-1)
		s.retireReadData(e.value.read)
		return e
	}
	return nil
}

// delIfCurrent removes the observed version of key. A stale lookup can
// race with a new publication of the same key.
func (p *decodedBlockPool) delIfCurrent(key decodedBlockPoolKey, extra string, version uint64) {
	// Unlink the entry and release its cost if the lookup still selects it.
	s := p.shard(key, extra)
	s.mtx.Lock()
	var e *decodedBlockPoolEntry
	if key.hasDigest {
		e = s.entries[key]
	} else if id, ok := s.lookupExtraRef(extra); ok {
		key.extraRefID = id
		e = s.entries[key]
	}
	if e != nil && e.value.version == version {
		delete(s.entries, e.key)
		if !e.key.hasDigest {
			s.releaseExtraRef(e.key.extraRefID)
		}
		s.count.Add(-1)
		s.retireReadData(e.value.read)
		e.queue.remove(e)
		s.retained.Add(-e.cost)
	}
	s.mtx.Unlock()
}

// clear removes every entry.
func (p *decodedBlockPool) clear() {
	for i := range p.shards {
		s := &p.shards[i]
		s.mtx.Lock()
		s.retained.Add(-(s.probation.cost + s.main.cost))
		for _, entry := range s.entries {
			s.retireReadData(entry.value.read)
		}
		s.entries = make(map[decodedBlockPoolKey]*decodedBlockPoolEntry)
		s.extraRefs = nil
		s.count.Store(0)
		s.probation, s.main = decodedBlockQueue{}, decodedBlockQueue{}
		s.mtx.Unlock()
	}
}

// push appends e as the newest entry.
func (q *decodedBlockQueue) push(e *decodedBlockPoolEntry) {
	e.queue, e.prev, e.next = q, q.tail, nil
	if q.tail != nil {
		q.tail.next = e
	} else {
		q.head = e
	}
	q.tail = e
	q.cost += e.cost
}

// oldestExcept returns the oldest entry other than keep, or nil.
func (q *decodedBlockQueue) oldestExcept(keep *decodedBlockPoolEntry) *decodedBlockPoolEntry {
	if e := q.head; e == nil || e != keep {
		return e
	}
	return keep.next
}

// remove unlinks e from the queue.
func (q *decodedBlockQueue) remove(e *decodedBlockPoolEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		q.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		q.tail = e.prev
	}
	e.queue, e.prev, e.next = nil, nil, nil
	q.cost -= e.cost
}

// retireReadData releases decoded payloads and child links before an entry leaves,
// and uncounts the metadata it had charged. The caller holds the shard lock.
// Existing readers may finish with local data.
func (s *decodedBlockShard) retireReadData(slot *decodedBlockReadSlot) {
	if slot == nil {
		return
	}
	if data := slot.data.Swap(nil); data != nil {
		s.readCost.Add(-data.cost)
		s.readSlots.Add(-1)
	}
}

// attachReadData charges immutable traversal metadata to its existing entry.
// It compares slot identity under the shard lock so an eviction or replacement
// cannot resurrect a retired entry. Block callbacks and storage run elsewhere.
func (p *decodedBlockPool) attachReadData(key decodedBlockPoolKey, extra string, slot *decodedBlockReadSlot, data *decodedBlockReadData, cost int64) bool {
	attached := p.attachReadDataLocked(key, extra, slot, data, cost)
	if attached && p.budget != nil {
		p.budget.Reclaim()
	}
	return attached
}

// attachReadDataLocked is attachReadData under the shard lock.
func (p *decodedBlockPool) attachReadDataLocked(key decodedBlockPoolKey, extra string, slot *decodedBlockReadSlot, data *decodedBlockReadData, cost int64) bool {
	// Attach once, only while the entry and its whole metadata fit this shard.
	s := p.shard(key, extra)
	budget := p.shardBudget()
	s.mtx.Lock()
	defer s.mtx.Unlock()
	var entry *decodedBlockPoolEntry
	if key.hasDigest {
		entry = s.entries[key]
	} else if id, ok := s.lookupExtraRef(extra); ok {
		key.extraRefID = id
		entry = s.entries[key]
	}

	// Reject retired, duplicate, or oversized metadata attachments.
	if entry == nil || entry.value.read != slot {
		return false
	}
	if slot.data.Load() != nil {
		return true
	}
	if entry.cost+cost > budget {
		return false
	}

	// Charge the complete metadata before exposing any memoized child slots.
	entry.cost += cost
	entry.queue.charge(cost)
	s.retained.Add(cost)
	s.costAdded.Add(cost)
	s.readCost.Add(cost)
	s.readSlots.Add(1)
	data.cost = cost
	slot.data.Store(data)

	// Retire other entries until the complete charged shard fits its budget.
	for s.probation.cost+s.main.cost > budget {
		victim := s.evictOne(budget, entry)
		if victim == nil {
			break
		}
		s.retained.Add(-victim.cost)
		s.evictions.Add(1)
		s.costEvicted.Add(victim.cost)
	}
	return true
}

// ReadCacheUsed returns the cost of the entries held.
func (p *decodedBlockPool) ReadCacheUsed() int64 {
	var n int64
	for i := range p.shards {
		n += p.shards[i].retained.Load()
	}
	return n
}

// ReadCacheEvict evicts about want bytes, starting at a rotating shard so no
// shard is drained first. It takes one shard lock at a time and never the
// lock of an entry being stored, which put and attachReadData hold.
func (p *decodedBlockPool) ReadCacheEvict(want int64) int64 {
	// Visit shards in rotating order until enough unprotected bytes are freed.
	var freed int64
	n := uint64(len(p.shards))
	if n == 0 {
		return 0
	}
	start := p.nextEvict.Add(1)
	for i := uint64(0); i < n && freed < want; i++ {
		s := &p.shards[(start+i)%n]
		var evicted, cost int64
		s.mtx.Lock()
		for freed+cost < want {
			victim := s.evictOne(p.shardBudget(), nil)
			if victim == nil {
				break
			}
			evicted++
			cost += victim.cost
		}
		s.mtx.Unlock()
		if evicted != 0 {
			s.retained.Add(-cost)
			s.evictions.Add(uint64(evicted))
			s.costEvicted.Add(cost)
		}
		freed += cost
	}
	return freed
}
