package provider_local

import (
	"context"
	"encoding/binary"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// readSetMax bounds the blocks a read set records in one generation. Reads
// past it go unrecorded, so their blocks age as if unread. A key takes 16
// bytes, so a full generation holds 64 MiB of keys.
const readSetMax = 1 << 22

// readKeepAge is how long a read keeps its block on the disk, at least: a block
// read within the last hour is not evicted to the backend.
const readKeepAge = time.Hour

// readSaveInterval is how often the reads recorded since the last save are
// saved, which bounds the reads a restart forgets.
const readSaveInterval = time.Minute

// readSaveChunk bounds the keys one saved chunk holds.
const readSaveChunk = 1 << 16

// readKeyLen is the length of a read key: a prefix of the block hash. A key
// shared by two blocks only keeps the other on the disk too.
const readKeyLen = 16

// readKey identifies a read block by a prefix of its hash.
type readKey [readKeyLen]byte

// newReadKey returns the read key of the block with hash h.
func newReadKey(h *hash.Hash) readKey {
	var key readKey
	copy(key[:], h.GetHash())
	return key
}

// readStore saves the read generations, so they outlive a restart.
type readStore interface {
	// SaveReads saves one chunk of reads to the generation started at
	// generation.
	SaveReads(ctx context.Context, generation time.Time, keys []byte) error
	// LoadReads returns the saved chunks of reads, oldest generation first.
	LoadReads(ctx context.Context) ([]block_store_writeback.ReadChunk, error)
	// DropReadsBefore deletes the saved reads of the generations started
	// before generation.
	DropReadsBefore(ctx context.Context, generation time.Time) error
}

// readSet records the blocks read from the local store, which eviction keeps
// for at least readKeepAge after the read. It holds two generations: the
// reads since the last turn and the ones before it. With a store, it saves
// both, so a restart keeps the blocks read before it.
//
// Invariant: a block recorded at time t is in hashes or prev until at least
// t+readKeepAge, whatever the gap between passes and the age of a loaded
// generation. A turn moves hashes to prev, and the next turn comes at least
// readKeepAge later, so a turn alone keeps it. A turn drops both generations
// at once only when hashes started two ages ago and lastRead is at least
// readKeepAge old: every key in hashes was then recorded readKeepAge ago, and
// every key in prev before hashes started. Keys loaded from the store carry
// no read time, so a load counts them as read at the load. The eviction
// routine turns the set on every save tick as well as in each pass, so a
// generation spans about readKeepAge whether or not the store is past its
// budget, and readSetMax bounds the distinct reads of one such span. Reads
// past it go unrecorded, as do the reads a restart loses before a save. A
// failed save keeps its keys for the next one, in the generation they were
// recorded in. The set reads wall time alone, the time the store keys and
// drops the saved generations by, so each turn, which needs the current
// generation readKeepAge old, starts a generation after the one it ends even
// when the wall clock steps back, and a drop of the older generations never
// reaches the current one. A step back delays the next turn until the wall
// clock passes the current start again, and a step forward turns early.
type readSet struct {
	// enabled is set while the placement has a resident budget, before the
	// budget reaches the store, so reads after it are recorded.
	enabled atomic.Bool
	// clock returns the current time, time.Now when nil.
	clock func() time.Time
	// max bounds the keys of the current generation, readSetMax when zero.
	max int
	// saveEvery is how often the eviction routine turns and saves the set,
	// readSaveInterval when zero.
	saveEvery time.Duration
	// mtx guards the fields below.
	mtx sync.Mutex
	// store saves the generations, nil to keep them only in memory and while
	// a load runs.
	store readStore
	// loading is closed when the load startLoad began ends, nil without one.
	loading chan struct{}
	// hashes holds the keys of the blocks read since turned.
	hashes map[readKey]struct{}
	// prev holds the keys of the generation before.
	prev map[readKey]struct{}
	// pending holds the keys added to hashes since the last save.
	pending []readKey
	// prevPending holds the keys of prev that a failed save left unsaved.
	prevPending []readKey
	// turned is when hashes started, zero before the first read or pass.
	turned time.Time
	// prevTurned is when prev started, zero without one.
	prevTurned time.Time
	// lastRead is when a key in hashes was last read, zero before the first.
	lastRead time.Time
	// cancelLoad cancels the load startLoad began, nil without one.
	cancelLoad context.CancelFunc
}

// applyPolicy records reads while policy gives the store a resident budget.
// The caller applies this before publishing the budget to the store.
func (r *readSet) applyPolicy(policy block_store_writeback.Policy) {
	r.enabled.Store(policy.ResidentHigh > 0)
}

// saveInterval returns how often the eviction routine turns and saves the
// set.
func (r *readSet) saveInterval() time.Duration {
	if r.saveEvery != 0 {
		return r.saveEvery
	}
	return readSaveInterval
}

// now returns the current wall time on the set's clock, without a monotonic
// reading. Time compares on the monotonic reading when both sides carry one,
// which would let a turn after the wall clock steps back start a generation
// that the store, comparing wall times, sorts before the one it ends.
func (r *readSet) now() time.Time {
	if r.clock != nil {
		return r.clock().Round(0)
	}
	return time.Now().Round(0)
}

// limit returns the bound on the keys of the current generation.
func (r *readSet) limit() int {
	if r.max != 0 {
		return r.max
	}
	return readSetMax
}

// add records a read of the block with hash h.
func (r *readSet) add(h *hash.Hash) {
	// Record nothing without a budget.
	if !r.enabled.Load() {
		return
	}

	// Start the generation at the first read. The clock is read under the
	// lock, so lastRead only moves forward across racing reads.
	key := newReadKey(h)
	r.mtx.Lock()
	defer r.mtx.Unlock()
	now := r.now()
	if r.turned.IsZero() {
		r.turned = now
	}

	// Record the key while the set has room. A key read again counts as a
	// read now, so the generation it is in does not drop whole.
	if _, ok := r.hashes[key]; !ok {
		if len(r.hashes) >= r.limit() {
			return
		}
		if r.hashes == nil {
			r.hashes = make(map[readKey]struct{})
		}
		r.hashes[key] = struct{}{}
		r.pending = append(r.pending, key)
	}
	r.lastRead = now
}

// startLoad loads the saved generations from store in the background, so a
// mount serves reads while the set fills. Reads recorded meanwhile join the
// loaded current generation, and take waits for the load, so an eviction pass
// never sees a partial set. onErr receives a failed load or a failed drop of
// the older saved generations, but not a load that stopLoad or ctx ended.
// Call it once, before the first take, and stopLoad before the store closes.
func (r *readSet) startLoad(ctx context.Context, store readStore, onErr func(error)) {
	// Mark the load as running before any pass can look.
	ctx, cancel := context.WithCancel(ctx)
	loading := make(chan struct{})
	r.mtx.Lock()
	r.loading, r.cancelLoad = loading, cancel
	r.mtx.Unlock()

	// Load, then release the passes waiting on it.
	go func() {
		defer close(loading)
		if err := r.load(ctx, store); err != nil && ctx.Err() == nil {
			onErr(err)
		}
	}()
}

// awaitLoad waits for a load startLoad began, returning at once without one.
func (r *readSet) awaitLoad(ctx context.Context) error {
	// Find the running load, if any.
	r.mtx.Lock()
	loading := r.loading
	r.mtx.Unlock()
	if loading == nil {
		return nil
	}

	// Wait for it to end or for ctx.
	select {
	case <-loading:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// stopLoad cancels a load startLoad began and waits for it to end, so a
// mount that ends early does not wait for the whole load.
func (r *readSet) stopLoad() {
	// Cancel the load, if any.
	r.mtx.Lock()
	cancel := r.cancelLoad
	r.mtx.Unlock()
	if cancel != nil {
		cancel()
	}

	// Wait for it to end.
	_ = r.awaitLoad(context.Background())
}

// load restores the saved generations and drops the older ones. The newest
// saved generation is current and the one before it previous, and they turn as
// usual once they have aged. Reads recorded before the load ends join the
// current generation, and their pending keys save to it, which turns them no
// later than their own generation would: a read is kept for readKeepAge after
// it. Saves wait for the load, which sets the store last, even when it fails.
func (r *readSet) load(ctx context.Context, store readStore) error {
	// Read the saved chunks.
	chunks, err := store.LoadReads(ctx)
	if err != nil {
		r.mtx.Lock()
		r.store = store
		r.mtx.Unlock()
		return errors.Wrap(err, "load the saved block reads, eviction keeps only new reads")
	}

	// Find the two newest generations and count their keys, newest first.
	var turned [2]time.Time
	var counts [2]int
	gens := make([]int, len(chunks))
	for i, chunk := range slices.Backward(chunks) {
		g := slices.IndexFunc(turned[:], func(t time.Time) bool { return t.IsZero() || t.Equal(chunk.Generation) })
		gens[i] = g
		if g < 0 {
			continue
		}
		turned[g] = chunk.Generation
		counts[g] += len(chunk.Keys) / readKeyLen
	}

	// Fill each generation outside the lock, so reads record meanwhile.
	var keys [2]map[readKey]struct{}
	for g := range keys {
		if !turned[g].IsZero() {
			keys[g] = make(map[readKey]struct{}, counts[g])
		}
	}
	for i, chunk := range chunks {
		if gens[i] < 0 {
			continue
		}
		gen := keys[gens[i]]
		for k := chunk.Keys; len(k) >= readKeyLen; k = k[readKeyLen:] {
			gen[readKey(k[:readKeyLen])] = struct{}{}
		}
	}

	// Take the loaded generations, adding the reads recorded during the load
	// to the current one while it has room, and let saves through. No save
	// runs during the load, so pending lists exactly the reads it recorded;
	// it keeps only the ones the store lacks. The loaded keys count as read
	// now, since the store keeps no read times.
	r.mtx.Lock()
	if !turned[0].IsZero() {
		pending := r.pending[:0]
		for _, key := range r.pending {
			if _, ok := keys[0][key]; ok || len(keys[0]) >= r.limit() {
				continue
			}
			keys[0][key] = struct{}{}
			pending = append(pending, key)
		}
		r.hashes, r.turned, r.pending = keys[0], turned[0], pending
		r.prev, r.prevTurned = keys[1], turned[1]
		r.lastRead = r.now()
	}
	r.store = store
	prevTurned := r.prevTurned
	r.mtx.Unlock()

	// Drop the saved generations older than the two loaded.
	if prevTurned.IsZero() {
		return nil
	}
	if err := store.DropReadsBefore(ctx, prevTurned); err != nil {
		return errors.Wrap(err, "drop the saved block reads older than the loaded ones")
	}
	return nil
}

// save saves the reads recorded since the last save, and the ones a failed
// save left unsaved, to their generations. Without a store it does nothing.
func (r *readSet) save(ctx context.Context) error {
	// Take the unsaved keys of both generations, leaving them while a load
	// runs.
	r.mtx.Lock()
	store := r.store
	if store == nil {
		r.mtx.Unlock()
		return nil
	}
	prevKeys, prevGen := r.prevPending, r.prevTurned
	keys, gen := r.pending, r.turned
	r.prevPending, r.pending = nil, nil
	r.mtx.Unlock()

	// Save them, previous generation first, and return the unsaved ones to
	// the set on failure.
	unsavedPrev, err := saveKeys(ctx, store, prevGen, prevKeys)
	unsaved := keys
	if err == nil {
		unsaved, err = saveKeys(ctx, store, gen, keys)
	}
	if err != nil {
		r.requeue(prevGen, unsavedPrev)
		r.requeue(gen, unsaved)
	}
	return err
}

// requeue returns keys a save left unsaved to the generation started at gen,
// whether it is still current or a turn made it previous. Keys of a
// generation a turn since dropped are past their keep, so they go.
func (r *readSet) requeue(gen time.Time, keys []readKey) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	switch {
	case len(keys) == 0:
	case r.turned.Equal(gen):
		r.pending = append(keys, r.pending...)
	case r.prevTurned.Equal(gen):
		r.prevPending = append(keys, r.prevPending...)
	}
}

// saveKeys saves keys to the generation in store in chunks, returning the
// keys left unsaved by an error.
func saveKeys(ctx context.Context, store readStore, generation time.Time, keys []readKey) ([]readKey, error) {
	for len(keys) != 0 {
		n := min(len(keys), readSaveChunk)
		chunk := make([]byte, 0, n*readKeyLen)
		for _, key := range keys[:n] {
			chunk = append(chunk, key[:]...)
		}
		if err := store.SaveReads(ctx, generation, chunk); err != nil {
			return keys, err
		}
		keys = keys[n:]
	}
	return nil, nil
}

// take returns a keep test for an eviction pass: it keeps the blocks read in
// both generations, so every block read within readKeepAge. It waits for the
// load, then turns the set as turn describes.
func (r *readSet) take(ctx context.Context) (func(*hash.Hash) bool, error) {
	// Wait for the saved reads, so a pass never evicts on a partial set, then
	// turn and save the generations.
	if err := r.awaitLoad(ctx); err != nil {
		return nil, err
	}
	if err := r.turn(ctx); err != nil {
		return nil, err
	}

	// Keep the blocks either generation recorded, and the ones decoded caches
	// served or live values hold.
	return func(h *hash.Hash) bool {
		// Look the key up in both generations.
		key := newReadKey(h)
		r.mtx.Lock()
		_, cur := r.hashes[key]
		_, prev := r.prev[key]
		r.mtx.Unlock()
		return cur || prev || keptByCache(h)
	}, nil
}

// turn turns the generations once the current one is readKeepAge old, saves
// the reads of the generation that ended and the current one's unsaved reads,
// and drops the saved generations the turn ended. The eviction routine calls
// it on every save tick and through take in every pass, so the generations
// turn on time while the store stays under its budget. While a load runs it
// does nothing, since take waits for the load and saves wait for its store.
func (r *readSet) turn(ctx context.Context) error {
	// Leave the set to a running load.
	r.mtx.Lock()
	if r.loading != nil {
		select {
		case <-r.loading:
		default:
			r.mtx.Unlock()
			return nil
		}
	}

	// Turn the generations when the current one is old enough, timing the
	// first from the first read or turn. A generation two ages old with no
	// read for readKeepAge drops both; one read since turns as usual, and
	// its unsaved keys stay unsaved in the previous generation. Unsaved keys
	// of the generation a turn drops are past their keep.
	turned := false
	switch now := r.now(); {
	case r.turned.IsZero():
		r.turned = now
	case now.Sub(r.turned) >= 2*readKeepAge && now.Sub(r.lastRead) >= readKeepAge:
		r.prev, r.hashes, r.pending, r.prevPending = nil, nil, nil, nil
		r.turned, r.prevTurned, turned = now, time.Time{}, true
	case now.Sub(r.turned) >= readKeepAge:
		r.prev, r.hashes, r.pending, r.prevPending = r.hashes, nil, nil, r.pending
		r.turned, r.prevTurned, turned = now, r.turned, true
	}

	// Note the saved generations the turn ended and the store to save to.
	dropBefore := r.prevTurned
	if dropBefore.IsZero() {
		dropBefore = r.turned
	}
	store := r.store
	r.mtx.Unlock()

	// Save the unsaved reads of both generations, then drop the saved
	// generations the turn ended.
	if store == nil {
		return nil
	}
	if err := r.save(ctx); err != nil {
		return err
	}
	if !turned {
		return nil
	}
	return store.DropReadsBefore(ctx, dropBefore)
}

// CacheReadsEnv references the environment variable that stops eviction
// counting reads served from decoded-block caches when set to "off", which
// restores the eviction before it: only reads that reach the local store
// keep a block.
const CacheReadsEnv = "SPACEWAVE_EVICT_CACHE_READS"

// cacheReadsOff is read once at startup from CacheReadsEnv.
var cacheReadsOff = os.Getenv(CacheReadsEnv) == "off"

// EvictRefusedRetryEnv enables refused-entry retries when set to "on".
// Every other value, including an unset variable, keeps the default off.
const EvictRefusedRetryEnv = "SPACEWAVE_EVICT_REFUSED_RETRY"

// EvictConfirmEnv references the environment variable that, set to "remote",
// makes eviction ask the backend's bucket whether it holds each block, as
// block_store_writeback.SetEvictRemoteProbe describes, instead of confirming
// from the backend's local pack index. Every other value, including an unset
// variable, confirms locally where the backend can.
const EvictConfirmEnv = "SPACEWAVE_EVICT_CONFIRM"

// EvictQueueIndexEnv enables indexed accounting only at the exact value on.
// Refusal retry must also be on. Every other combination keeps legacy metadata.
const EvictQueueIndexEnv = "SPACEWAVE_EVICT_QUEUE_INDEX"

// init selects the provider's refusal, accounting and confirmation
// policies once at process startup.
func init() {
	block_store_writeback.SetEvictRefusedRetry(os.Getenv(EvictRefusedRetryEnv) == "on")
	block_store_writeback.SetEvictQueueIndex(os.Getenv(EvictQueueIndexEnv) == "on")
	block_store_writeback.SetEvictRemoteProbe(os.Getenv(EvictConfirmEnv) == "remote")
}

// cacheHits records the blocks served from decoded-block caches, a read the
// local store never sees: without it, a block the backend keeps decoded in
// memory looks unread, eviction drops its local copy, and the first read after
// a restart goes to the remote. Live views and cached values also hold the
// blocks they were built from through block.RefHold, which outlasts
// readKeepAge for a value served from memory for hours.
//
// Invariant: eviction may only keep more blocks than before, never drop one
// it would have kept. Both sources are separate from every placement's
// readSet, so they never start or turn its generations or take its slots.
// The keep test only adds them to what the readSet keeps.
var cacheHits hitSet

// startCacheHits installs the decoded-block hit observer and enables holds,
// once, unless CacheReadsEnv turns them off.
var startCacheHits = sync.OnceFunc(func() {
	if cacheReadsOff {
		return
	}
	block.SetDecodedBlockHitObserver(func(ref *block.BlockRef) {
		cacheHits.add(ref.GetHash())
	})
	block.EnableRefHolds()
})

// keptByCache reports whether a decoded-cache hit within readKeepAge or a live
// hold keeps the block with hash h. With CacheReadsEnv off it keeps nothing
// and touches neither table.
func keptByCache(h *hash.Hash) bool {
	return !cacheReadsOff && (cacheHits.has(h) || block.Held(h))
}

// hitSlotWays is the number of slots in one hitSet bucket.
const hitSlotWays = 4

// hitSlots is the number of hitSet slots: eight bytes each, 16 MiB in all.
const hitSlots = 1 << 21

// hitSet records blocks on its own clock, so a block recorded is kept for at
// least readKeepAge. It is a flat table of atomic slots in buckets of
// hitSlotWays, chosen by the key's leading bytes: each slot holds a key
// fingerprint and the readKeepAge generation of its latest hit, so recording
// and testing take no lock. A slot counts while its generation is the current
// one or the one before. A hit into a full bucket replaces its oldest slot,
// and two hits racing for one slot may lose one. Either only shortens how
// long a cache hit keeps its block, never what a readSet keeps.
type hitSet struct {
	// clock returns the current time, time.Now when nil.
	clock func() time.Time
	// once allocates slots at the first use.
	once sync.Once
	// slots holds fingerprint<<32 | generation, zero when unused.
	slots []atomic.Uint64
}

// gen returns the current generation, numbered from one.
func (s *hitSet) gen() uint32 {
	now := time.Now()
	if s.clock != nil {
		now = s.clock()
	}
	return uint32(now.UnixNano()/int64(readKeepAge)) + 1 // #nosec G115 -- hours since 1970 fit
}

// unpackHit splits a slot into its fingerprint and generation.
func unpackHit(v uint64) (fp, gen uint32) {
	return uint32(v >> 32), uint32(v) // #nosec G115 -- splits the two halves
}

// bucket returns the slots of the bucket of key and its fingerprint.
func (s *hitSet) bucket(key readKey) ([]atomic.Uint64, uint32) {
	s.once.Do(func() { s.slots = make([]atomic.Uint64, hitSlots) })
	b := binary.LittleEndian.Uint64(key[:8]) % (hitSlots / hitSlotWays) * hitSlotWays
	return s.slots[b : b+hitSlotWays], binary.LittleEndian.Uint32(key[8:12])
}

// add records the block with hash h.
func (s *hitSet) add(h *hash.Hash) {
	// Skip a ref without a hash.
	if len(h.GetHash()) == 0 {
		return
	}

	// Refresh the key's slot, or else take the bucket's oldest.
	gen := s.gen()
	slots, fp := s.bucket(newReadKey(h))
	next := uint64(fp)<<32 | uint64(gen)
	oldest, oldestGen := 0, uint32(1<<32-1)
	for i := range slots {
		v := slots[i].Load()
		vfp, vgen := unpackHit(v)
		if vfp == fp && v != 0 {
			if vgen < gen {
				slots[i].CompareAndSwap(v, next)
			}
			return
		}
		if vgen < oldestGen {
			oldest, oldestGen = i, vgen
		}
	}
	slots[oldest].Store(next)
}

// has reports whether the block with hash h was recorded in the current
// generation or the one before.
func (s *hitSet) has(h *hash.Hash) bool {
	// Look for the key's slot with a recent generation.
	gen := s.gen()
	slots, fp := s.bucket(newReadKey(h))
	for i := range slots {
		v := slots[i].Load()
		if vfp, vgen := unpackHit(v); v != 0 && vfp == fp && vgen+1 >= gen {
			return true
		}
	}
	return false
}

// readRecorder records the blocks the local store serves to reads.
type readRecorder struct {
	block.StoreOps
	// reads records the blocks served.
	reads *readSet
}

// GetBlock reads the block and records a hit.
func (r *readRecorder) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	data, found, err := r.StoreOps.GetBlock(ctx, ref)
	if found {
		r.reads.add(ref.GetHash())
	}
	return data, found, err
}

// GetStoredBlock reads the block with its refs and records a hit.
func (r *readRecorder) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := r.StoreOps.GetStoredBlock(ctx, ref)
	if stored != nil {
		r.reads.add(ref.GetHash())
	}
	return stored, err
}

// GetStoredBlockBatch reads the blocks in one batch and records each hit.
func (r *readRecorder) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockBatch(ctx, r.StoreOps, refs, func(i int, stored *block.StoredBlock, err error) error {
		if stored != nil {
			r.reads.add(refs[i].GetHash())
		}
		return fn(i, stored, err)
	})
}

// evictShortWait is the most eviction waits after a pass that left the store
// over its budget. The blocks it left were read within readKeepAge or refused,
// so a pass at the next upload would mostly check and queue them again. The
// wait ends early once as many evictable bytes arrived as the pass left, so
// the bytes left behind are walked again at most once per as many new ones,
// and a few of them do not hold up the eviction of a long upload.
const evictShortWait = 10 * time.Minute

// evictLogInterval bounds pass summaries to one per minute while the routine runs.
const evictLogInterval = time.Minute

// evictBusyWait is how long eviction waits to retry a pass that ended on a
// busy database, after the pass's own retries of the busy transaction.
const evictBusyWait = 30 * time.Second

// runEviction keeps the store's resident bytes under its placement's budget.
// When the resident bytes cross the high mark, a pass drops the uploaded
// blocks not read within readKeepAge, oldest queued first, down to the low
// mark. A pass cut short keeps the loop evicting toward the low mark after the
// resident bytes fall below the high mark, as EvictLatch describes, until they
// reach the low mark, nothing uploaded is left to evict, or the marks change.
// Uploads and writes change the status, which starts the next check. After a
// pass that fell short of the mark, the next check waits until the evictable
// bytes double or evictShortWait passes. A policy change,
// such as SetResidentMarks lowering the high mark, starts it at once either
// way. A pass that ends on a busy database, after its own retries, is retried
// after evictBusyWait instead of ending the loop. Between passes it turns and
// saves the recorded reads every readSaveInterval, so their generations turn
// on time while no pass runs; a tick that meets a busy database leaves the
// unsaved reads for the next one. It logs each pass's start and cause, as
// passStartLog describes.
func (p *placementState) runEviction(ctx context.Context, le *logrus.Entry) error {
	// Turn and save recorded reads between passes and during the shortfall
	// wait.
	//gostyle:timer deadline
	save := time.NewTicker(p.reads.saveInterval())
	defer save.Stop()

	// Join the logger on every exit, including its last partial interval.
	passes := make(chan block_store_writeback.EvictResult)
	logged := make(chan struct{})
	go func() {
		defer close(logged)
		logEvictionPasses(le, passes)
	}()
	defer func() {
		close(passes)
		<-logged
	}()

	// Count reads served from decoded-block caches and held by live values,
	// which never reach the local store, unless CacheReadsEnv turns that off.
	startCacheHits()
	cause := "start"
	for {
		// Run a pass while the store is past its budget.
		// Before the upload opens the backend no pass can run, so wait for
		// the next status change rather than the short wait: a restart
		// checks before the backend opens, and waiting evictShortWait
		// then left the disk filling for ten minutes after every start.
		// A policy wake sent before this status read is answered by
		// the status read.
		select {
		case <-p.policyWake:
		default:
		}
		status, changed := p.wb.GetStatus()
		var retry <-chan time.Time
		var resumeBytes int64
		if want := p.evictLatch.Bytes(status); want > 0 && p.remote.Load() != nil {
			passStartLog(le, cause, want)
			result, err := p.evict(ctx, want)
			passes <- result
			switch {
			case err != nil && ctx.Err() == nil && kvtx.IsBusy(err):
				le.WithError(err).WithField("evicted-bytes", result.EvictedBytes).Warn("eviction pass ended on a busy database, retrying")
				//gostyle:timer backoff
				changed, retry = nil, time.After(evictBusyWait)
			case err != nil:
				return err
			case result.EvictedBytes < want:
				// Wait for as many evictable bytes again as the pass left.
				status, changed = p.wb.GetStatus()
				resumeBytes = 2 * status.EvictableBytes
				//gostyle:timer backoff
				retry = time.After(evictShortWait)
			}
		}

		// Wait for the next status change or retry, turning and saving the
		// reads meanwhile.
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-changed:
				status, changed = p.wb.GetStatus()
				if status.EvictableBytes >= resumeBytes {
					waiting, cause = false, "status"
				}
			case <-retry:
				waiting, cause = false, "retry"
			case <-p.policyWake:
				waiting, cause = false, "wake"
			case <-save.C:
				err := p.reads.turn(ctx)
				switch {
				case err != nil && ctx.Err() == nil && kvtx.IsBusy(err):
					le.WithError(err).Warn("saving the block reads met a busy database, retrying at the next tick")
				case err != nil:
					return err
				}
			}
		}
	}
}

// passStartLog says that an eviction pass starts, why, and how many bytes it
// wants to drop. A pass the loop's first check, a policy wake or a retry
// starts logs at info, so a resume or a retry shows when it takes effect.
// A pass a status change starts logs at debug, since those follow every upload
// round while the store is past its budget, and logEvictionPasses sums them.
func passStartLog(le *logrus.Entry, cause string, want int64) {
	entry := le.WithFields(logrus.Fields{"cause": cause, "want-bytes": want})
	if cause == "status" {
		entry.Debug("eviction pass starting")
		return
	}
	entry.Info("eviction pass starting")
}

// logEvictionPasses sums nonzero pass results over one minute from the first
// result, then logs only the four totals. Closing passes flushes the remainder.
// Its caller joins it, so neither a timer nor a log write outlives the routine.
func logEvictionPasses(le *logrus.Entry, passes <-chan block_store_writeback.EvictResult) {
	// Keep the counts and deadline in this worker, independent of a blocked pass.
	var pending block_store_writeback.EvictResult
	var timer *time.Timer
	var ready <-chan time.Time
	flush := func() {
		// Disarm the interval before writing its totals.
		if timer != nil {
			timer.Stop()
			ready = nil
		}
		if pending == (block_store_writeback.EvictResult{}) {
			return
		}

		// Preserve inherited fields and add only the four counts.
		le.WithFields(logrus.Fields{
			"evicted":       pending.Evicted,
			"evicted-bytes": pending.EvictedBytes,
			"requeued":      pending.Requeued,
			"refused":       pending.Refused,
		}).Info("eviction pass")
		pending = block_store_writeback.EvictResult{}
	}
	defer flush()

	// Wait on results and the active deadline. An idle worker has no timer.
	for {
		select {
		case result, ok := <-passes:
			// Flush and stop when the routine has sent its last result.
			if !ok {
				return
			}

			// Empty passes neither produce a line nor start a deadline.
			if result == (block_store_writeback.EvictResult{}) {
				continue
			}

			// End an elapsed interval even when a result and timer are both ready.
			select {
			case <-ready:
				flush()
			default:
			}

			// Count work and start the first result's deadline.
			pending.Evicted += result.Evicted
			pending.EvictedBytes += result.EvictedBytes
			pending.Requeued += result.Requeued
			pending.Refused += result.Refused
			if ready == nil {
				timer = time.NewTimer(evictLogInterval)
				ready = timer.C
			}
		case <-ready:
			flush()
		}
	}
}

// evict drops up to maxBytes of uploaded local values that the backend holds,
// oldest queued first, keeping the blocks read within readKeepAge. A storage
// move holds passes off through the gate. Returns a zero result without a
// storage backend.
func (p *placementState) evict(ctx context.Context, maxBytes int64) (block_store_writeback.EvictResult, error) {
	// Wait for the saved reads, then wait out a storage move, so a move does
	// not wait behind the load.
	var result block_store_writeback.EvictResult
	if err := p.reads.awaitLoad(ctx); err != nil {
		return result, err
	}
	release, err := p.evictGate.Lock(ctx)
	if err != nil {
		return result, err
	}
	defer release()

	// Evict to the open backend, paced by the account's admit.
	remote := p.remote.Load()
	if remote == nil {
		return result, nil
	}
	admit := func(ctx context.Context, lastBytes int64) error {
		if p.evictAdmit == nil {
			return nil
		}
		if fn := p.evictAdmit.Load(); fn != nil {
			return (*fn)(ctx, lastBytes)
		}
		return nil
	}
	keep, err := p.reads.take(ctx)
	if err != nil {
		return result, err
	}

	// Each batch asks the backend whether it holds the blocks, and a block
	// the backend does not confirm is never dropped, with or without peer
	// fills that upload. The queue alone does not prove the backend holds a
	// block: an entry can stand for a block no upload backed, as one an older
	// build's fill queued, and a dropped block may be the only copy. With
	// peer fills uploading, a peer fill the backend does not yet hold keeps
	// its local value: it is refused until its upload queues it again. A pack
	// store with a local index that keeps its packs confirms from the index
	// alone, and a block the index cannot vouch for is kept, not probed.
	// Any other backend, or every backend under EvictConfirmEnv "remote",
	// answers through an existence probe per batch.
	return p.wb.Evict(ctx, remote.store, maxBytes, keep, admit)
}

// SetEvictAdmit paces the eviction passes of the account's placed block
// stores: each pass calls admit before each batch, as EvictAdmit describes. A
// nil admit lets passes run unpaced. Running passes see the change at their
// next batch.
func (a *ProviderAccount) SetEvictAdmit(admit block_store_writeback.EvictAdmit) {
	if admit == nil {
		a.evictAdmit.Store(nil)
		return
	}
	a.evictAdmit.Store(&admit)
}

// SetUploadAdmit sets the hook that paces the upload rounds of the account's
// placed block stores, as block_store_writeback.UploadAdmit describes; nil
// uploads each round at once. A round already admitted runs; the next one
// reads the new hook.
func (a *ProviderAccount) SetUploadAdmit(admit block_store_writeback.UploadAdmit) {
	if admit == nil {
		a.uploadAdmit.Store(nil)
		return
	}
	a.uploadAdmit.Store(&admit)
}
