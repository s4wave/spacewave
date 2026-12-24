package world

import (
	"bytes"
	"context"
	"errors"
	"sync"
)

// defaultObjectBodyCursorMaxBytes bounds the verified body bytes one
// ObjectBodyCursor retains in memory so small devices stay within budget.
const defaultObjectBodyCursorMaxBytes int64 = 4 << 20

// ObjectBodyCursor maintains a subscriber-private verified snapshot of object
// bodies for one authorized Engine and access scope. It never shares cached
// state across subscribers or scopes, always falls back to full authorized
// reads on write transactions, gaps, unavailable history, missing roots, or
// scope changes, and bounds its retained bytes strictly.
type ObjectBodyCursor struct {
	// engine is the subscriber's authorized Engine capability.
	engine Engine
	// maxBytes bounds total retained body bytes in entries.
	maxBytes int64
	// pool optionally enforces an aggregate byte ceiling across cursors.
	pool *ObjectBodyCursorPool
	// mtx guards all mutable fields below. Never held across storage I/O.
	mtx sync.Mutex
	// heldBytes tracks current retained body bytes across entries.
	heldBytes int64
	// seqno is the World seqno of the cursor's current verified snapshot.
	seqno uint64
	// entries holds verified read-only body entries keyed by object key.
	entries map[string]*ObjectBody
	// order tracks insertion order of keys in entries for FIFO eviction.
	order []string
	// closed reports that Close released and unregistered this cursor.
	closed bool
}

// NewObjectBodyCursor returns a subscriber-private cursor bound to engine with
// a hard byte budget for retained verified bodies. Pass maxBytes <= 0 for the
// default 4 MiB budget.
func NewObjectBodyCursor(engine Engine, maxBytes int64) *ObjectBodyCursor {
	return NewObjectBodyCursorWithPool(engine, maxBytes, nil)
}

// NewObjectBodyCursorWithPool returns a subscriber-private cursor bound to
// engine and registered in pool for aggregate memory bounding across
// subscribers. Call Close when the subscriber mount ends.
func NewObjectBodyCursorWithPool(engine Engine, maxBytes int64, pool *ObjectBodyCursorPool) *ObjectBodyCursor {
	// Clamp maxBytes to positive defaults and the aggregate pool cap.
	if maxBytes <= 0 {
		maxBytes = defaultObjectBodyCursorMaxBytes
	}
	if pool != nil {
		maxBytes = min(maxBytes, pool.maxBytes.Load())
	}

	// Construct the cursor and register it in pool when provided.
	c := &ObjectBodyCursor{
		engine:   engine,
		maxBytes: maxBytes,
		pool:     pool,
		entries:  make(map[string]*ObjectBody),
	}
	if pool != nil {
		pool.register(c)
	}
	return c
}

// Reset discards every retained body and resets the cursor's verified seqno.
// Call Reset on reconnect, scope replacement, permission error, or suspected
// storage corruption.
func (c *ObjectBodyCursor) Reset() {
	// Clear retained entries under c.mtx.
	if c == nil {
		return
	}
	c.mtx.Lock()
	freed := c.heldBytes
	clear(c.entries)
	c.order = c.order[:0]
	c.heldBytes = 0
	c.seqno = 0
	c.mtx.Unlock()

	// Return released bytes and record the reset on the aggregate pool.
	if c.pool != nil {
		if freed > 0 {
			c.pool.held.Add(-freed)
		}
		c.pool.resets.Add(1)
	}
}

// Close releases every retained body and unregisters c from its aggregate pool.
func (c *ObjectBodyCursor) Close() {
	// Skip closing when no cursor was allocated.
	if c == nil {
		return
	}

	// Mark closed once so pool unregister runs at most once.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return
	}
	c.closed = true

	// Clear retained entries and capture freed bytes before releasing c.mtx.
	freed := c.heldBytes
	clear(c.entries)
	c.order = nil
	c.heldBytes = 0
	c.seqno = 0
	c.mtx.Unlock()

	// Release pool bytes and unregister the closed cursor.
	if c.pool != nil {
		if freed > 0 {
			c.pool.held.Add(-freed)
		}
		c.pool.resets.Add(1)
		c.pool.unregister(c)
	}
}

// InvalidateKeys evicts retained entries for keys reported by a change stream.
func (c *ObjectBodyCursor) InvalidateKeys(keys []string) {
	// Drop any retained entries matching keys and release their bytes.
	if c == nil || len(keys) == 0 {
		return
	}
	var freed int64
	var dropped uint64
	c.mtx.Lock()
	for _, key := range keys {
		if prev, ok := c.entries[key]; ok {
			n := int64(len(prev.Body))
			c.heldBytes -= n
			freed += n
			dropped++
			delete(c.entries, key)
		}
	}
	c.mtx.Unlock()
	if c.pool != nil {
		if freed > 0 {
			c.pool.held.Add(-freed)
		}
		if dropped > 0 {
			c.pool.invalidations.Add(dropped)
		}
	}
}

// HeldBytes returns the body bytes currently retained by this cursor.
func (c *ObjectBodyCursor) HeldBytes() int64 {
	// Read heldBytes under c.mtx, returning zero for nil cursors.
	if c == nil {
		return 0
	}
	c.mtx.Lock()
	n := c.heldBytes
	c.mtx.Unlock()
	return n
}

// ReadFull always performs a full authorized body batch read from ws without
// skipping any body. On a read-only ws, verified entries refresh the cursor.
// Write states bypass the cursor completely so staged writes stay isolated.
func (c *ObjectBodyCursor) ReadFull(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, error) {
	// Always perform a full authorized read directly against ws.
	bodies, err := GetObjectBodiesBatch(ctx, ws, keys)
	if err != nil {
		return nil, err
	}
	if ws.GetReadOnly() {
		if seqno, serr := ws.GetSeqno(ctx); serr == nil {
			c.setSeqno(seqno)
		}
		for _, body := range bodies {
			c.recordVerified(body)
		}
	}
	return bodies, nil
}

// ReadState reads all object bodies for keys from ws at one World seqno,
// skipping unchanged root block fetches on read-only snapshots when ws
// supports ConditionalObjectBodyBatcher. Write states always perform full
// reads to preserve staged writes.
func (c *ObjectBodyCursor) ReadState(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, error) {
	// Never skip on empty input or write transactions with staged mutations.
	if len(keys) == 0 {
		return nil, nil
	}
	if !ws.GetReadOnly() {
		return GetObjectBodiesBatch(ctx, ws, keys)
	}

	// Collect pages at one consistent World seqno, restarting on revision drift.
	var bodies []*ObjectBody
	var seqno uint64
	for retry := 0; ; retry++ {
		var err error
		bodies, seqno, err = c.collectStatePages(ctx, ws, keys)
		if err == nil {
			break
		}
		var revisionErr *ObjectBodiesBatchRevisionError
		if !errors.As(err, &revisionErr) {
			return nil, err
		}
		revisionErr.Retries = retry
		if retry == MaxObjectBodiesBatchRevisionRetries {
			return nil, revisionErr
		}
	}

	// Read each withheld body alone, as GetObjectBodiesBatch does.
	for i, body := range bodies {
		if body.WithheldSize == 0 {
			continue
		}
		whole, err := readObjectBodyEntry(ctx, ws, body.ObjectKey)
		if err != nil {
			return nil, err
		}
		bodies[i] = whole
		c.recordVerified(whole)
	}
	c.setSeqno(seqno)
	return bodies, nil
}

// ReadStatePage reads one budgeted page of object bodies from ws, preserving
// page budgets, withheld sizes, missing roots, deletions, ordered duplicates,
// and keep callbacks while skipping unchanged root block fetches on read-only
// snapshots.
func (c *ObjectBodyCursor) ReadStatePage(
	ctx context.Context,
	ws WorldState,
	keys []string,
	byteBudget int,
) ([]*ObjectBody, uint32, uint64, error) {
	// Write states or empty inputs bypass conditional reuse completely.
	if len(keys) == 0 {
		return nil, 0, 0, nil
	}
	if !ws.GetReadOnly() {
		return ws.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
	}
	if c.pool != nil {
		c.pool.requests.Add(1)
	}

	// Snapshot known versions and pin immutable cached entries unlocked for I/O.
	known, pinned := c.snapshotKnown(keys)
	page, consumed, seqno, err := GetObjectBodiesBatchPageConditional(ctx, ws, keys, known, byteBudget)
	if err != nil {
		return nil, 0, 0, err
	}

	// Materialize unchanged entries from pinned state and enforce byteBudget
	// on the materialized page so callers observe identical paging semantics.
	out := make([]*ObjectBody, 0, len(page))
	encodedSize := 0
	for i, entry := range page {
		var pin *ObjectBody
		if i < len(pinned) {
			pin = pinned[i]
		}
		mat, err := c.materializeEntry(ctx, ws, entry, pin)
		if err != nil {
			return nil, 0, 0, err
		}
		entrySize := objectBodyEncodedSize(mat)
		if entrySize > byteBudget {
			mat.WithheldSize, mat.Body, mat.keep = uint64(len(mat.Body)), nil, nil
			entrySize = objectBodyEncodedSize(mat)
		}
		if len(out) > 0 && encodedSize+entrySize > byteBudget {
			return out, uint32(i), seqno, nil
		}
		out = append(out, mat)
		encodedSize += entrySize
	}
	c.setSeqno(seqno)
	return out, consumed, seqno, nil
}

// Watch delivers the initial authorized snapshot for keys and then follows the
// Engine's WatchInterestedChanges stream, fetching only changed keys on each
// update and falling back to a fresh full authorized snapshot on gaps,
// unavailable history (Unknown), or missing roots. Ordered duplicates,
// deletions, missing roots, withheld bodies, and keep callbacks are preserved.
func (c *ObjectBodyCursor) Watch(
	ctx context.Context,
	keys []string,
	cb func(seqno uint64, bodies []*ObjectBody) error,
) error {
	// Capture the initial authorized snapshot in one read transaction.
	if c.engine == nil {
		return errors.New("object body cursor requires an Engine")
	}
	unique := uniqueKeysInOrder(keys)
	bodies, seqno, err := c.readFullSnapshot(ctx, keys)
	if err != nil {
		return err
	}
	if err := cb(seqno, bodies); err != nil {
		return err
	}
	if len(unique) == 0 {
		return nil
	}

	// Subscribe to named key changes using a WatchSlot so no commits drop.
	interest, err := NewNamedInterest(unique, nil)
	if err != nil {
		return err
	}
	keySet := make(map[string]struct{}, len(unique))
	for _, k := range unique {
		keySet[k] = struct{}{}
	}
	slot := new(WatchSlot)
	defer slot.Close()
	watchCtx := WithWatchSlot(ctx, slot)

	// Apply incremental updates on each matching commit and fall back on Unknown.
	return WatchInterestedChanges(watchCtx, c.engine, seqno, interest, func(changeSeqno uint64, changes *ChangeSet) error {
		// Fall back to a fresh full authorized snapshot on any gap or Unknown.
		if changes == nil || changes.Unknown {
			c.Reset()
			fullBodies, fullSeqno, err := c.readFullSnapshot(ctx, keys)
			if err != nil {
				return err
			}
			seqno = fullSeqno
			return cb(fullSeqno, fullBodies)
		}

		// Open one fresh authorized read transaction to verify scope and read deltas.
		tx, err := c.engine.NewTransaction(ctx, false)
		if err != nil {
			return err
		}
		defer tx.Discard()
		txSeqno, err := tx.GetSeqno(ctx)
		if err != nil {
			return err
		}

		// When newer commits landed before tx opened, fall back to conditional
		// read on tx so no later commit is missed while still skipping unchanged bodies.
		if txSeqno != changeSeqno {
			condBodies, err := c.ReadState(ctx, tx, keys)
			if err != nil {
				return err
			}
			seqno = txSeqno
			return cb(txSeqno, condBodies)
		}

		// Fetch only keys changed in this commit, plus any evicted or missing-root keys.
		toFetch := c.selectIncrementalKeys(unique, keySet, changes.Keys)
		var fetched map[string]*ObjectBody
		if len(toFetch) > 0 {
			delta, err := GetObjectBodiesBatch(ctx, tx, toFetch)
			if err != nil {
				return err
			}
			fetched = make(map[string]*ObjectBody, len(delta))
			for _, body := range delta {
				fetched[body.ObjectKey] = body
				c.recordVerified(body)
			}
		}

		// Materialize the ordered response slice preserving duplicates and keep callbacks.
		out := c.assembleOrdered(keys, fetched)
		c.setSeqno(txSeqno)
		seqno = txSeqno
		return cb(txSeqno, out)
	})
}

// setSeqno updates the cursor's latest observed seqno under c.mtx.
func (c *ObjectBodyCursor) setSeqno(seqno uint64) {
	c.mtx.Lock()
	if !c.closed && seqno > c.seqno {
		c.seqno = seqno
	}
	c.mtx.Unlock()
}

// readFullSnapshot opens one authorized read transaction and loads every key
// in full, refreshing the cursor's retained verified entries.
func (c *ObjectBodyCursor) readFullSnapshot(ctx context.Context, keys []string) ([]*ObjectBody, uint64, error) {
	// Open one authorized read transaction and read its World seqno.
	tx, err := c.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Discard()
	seqno, err := tx.GetSeqno(ctx)
	if err != nil {
		return nil, 0, err
	}

	// Read every requested body in full and refresh the cursor's snapshot.
	bodies, err := GetObjectBodiesBatch(ctx, tx, keys)
	if err != nil {
		return nil, 0, err
	}
	c.setSeqno(seqno)
	for _, body := range bodies {
		c.recordVerified(body)
	}
	return bodies, seqno, nil
}

// collectStatePages reads every conditional page of keys at one World seqno.
func (c *ObjectBodyCursor) collectStatePages(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, uint64, error) {
	// Snapshot known versions and pin immutable entries before I/O.
	if c.pool != nil {
		c.pool.requests.Add(1)
	}
	known, pinned := c.snapshotKnown(keys)
	out := make([]*ObjectBody, 0, len(keys))
	var worldSeqno uint64

	// Stream conditional pages and require every page to match the first seqno.
	for start := 0; start < len(keys); {
		var knownSlice []ObjectBodyVersion
		if len(known) > start {
			knownSlice = known[start:]
		}
		page, consumed, seqno, err := GetObjectBodiesBatchPageConditional(
			ctx,
			ws,
			keys[start:],
			knownSlice,
			ObjectBodiesBatchByteBudget,
		)
		if err != nil {
			return nil, 0, err
		}
		if start == 0 {
			worldSeqno = seqno
		} else if seqno != worldSeqno {
			return nil, 0, &ObjectBodiesBatchRevisionError{Expected: worldSeqno, Got: seqno}
		}
		for i, entry := range page {
			var pin *ObjectBody
			if start+i < len(pinned) {
				pin = pinned[start+i]
			}
			mat, err := c.materializeEntry(ctx, ws, entry, pin)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, mat)
		}
		if consumed == 0 {
			break
		}
		start += int(consumed)
	}
	return out, worldSeqno, nil
}

// snapshotKnown builds aligned version and pinned-entry slices under c.mtx so
// concurrent eviction or Reset cannot corrupt an in-flight conditional read.
func (c *ObjectBodyCursor) snapshotKnown(keys []string) ([]ObjectBodyVersion, []*ObjectBody) {
	// Return early when no verified entries are retained.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.closed || len(c.entries) == 0 {
		return nil, nil
	}

	// Populate verified (Rev, ModSeqno, RootHash) and pin immutable entries.
	known := make([]ObjectBodyVersion, len(keys))
	pinned := make([]*ObjectBody, len(keys))
	anyKnown := false
	for i, key := range keys {
		cached := c.entries[key]
		if cached != nil && cached.Exists && cached.MissingRoot == nil &&
			cached.WithheldSize == 0 && cached.Rev != 0 && cached.ModSeqno != 0 && cached.rootHash != 0 {
			known[i] = ObjectBodyVersion{
				Rev:      cached.Rev,
				ModSeqno: cached.ModSeqno,
				RootHash: cached.rootHash,
			}
			pinned[i] = cached
			anyKnown = true
		}
	}
	if !anyKnown {
		return nil, nil
	}
	return known, pinned
}

// materializeEntry turns a conditional batch entry into a full caller-owned
// ObjectBody and updates the cursor's retained state.
func (c *ObjectBodyCursor) materializeEntry(
	ctx context.Context,
	ws WorldState,
	entry *ObjectBody,
	pin *ObjectBody,
) (*ObjectBody, error) {
	// Rebuild an unchanged entry from the pinned verified copy.
	if entry.Unchanged {
		if pin != nil && pin.Exists && pin.Rev == entry.Rev &&
			pin.ModSeqno == entry.ModSeqno && pin.rootHash == entry.rootHash {
			if c.pool != nil {
				c.pool.unchangedSkips.Add(1)
				c.pool.unchangedSkipBytes.Add(uint64(len(pin.Body)))
			}
			return &ObjectBody{
				ObjectKey: entry.ObjectKey,
				Body:      bytes.Clone(pin.Body),
				Rev:       entry.Rev,
				ModSeqno:  entry.ModSeqno,
				Exists:    true,
				rootHash:  entry.rootHash,
			}, nil
		}

		// Defensive fallback if pinned entry did not match: perform a full read.
		fresh, err := readObjectBodyEntry(ctx, ws, entry.ObjectKey)
		if err != nil {
			return nil, err
		}
		if c.pool != nil {
			c.pool.fullFetches.Add(1)
		}
		c.recordVerified(fresh)
		return fresh, nil
	}

	// Record a freshly fetched entry in the cursor.
	if c.pool != nil {
		c.pool.fullFetches.Add(1)
	}
	c.recordVerified(entry)
	return entry, nil
}

// selectIncrementalKeys chooses the distinct keys that must be fetched on an
// incremental change: keys named in changedKeys that are in keySet, plus any
// key not currently retained cleanly in the cursor.
func (c *ObjectBodyCursor) selectIncrementalKeys(
	unique []string,
	keySet map[string]struct{},
	changedKeys []string,
) []string {
	// Mark keys explicitly reported by the change stream.
	need := make(map[string]struct{}, len(changedKeys))
	for _, k := range changedKeys {
		if _, wanted := keySet[k]; wanted {
			need[k] = struct{}{}
		}
	}

	// Preserve request order and include any uncached or missing-root key.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	out := make([]string, 0, len(need))
	for _, k := range unique {
		if _, dirty := need[k]; dirty {
			out = append(out, k)
			continue
		}
		cached := c.entries[k]
		if cached == nil || cached.MissingRoot != nil || cached.WithheldSize != 0 {
			out = append(out, k)
		}
	}
	return out
}

// assembleOrdered builds the full ordered ObjectBody slice matching keys from
// freshly fetched entries and retained verified cursor entries, preserving
// ordered duplicates and keep callbacks.
func (c *ObjectBodyCursor) assembleOrdered(keys []string, fetched map[string]*ObjectBody) []*ObjectBody {
	// Scatter freshly fetched and retained entries into requested key order.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	out := make([]*ObjectBody, len(keys))
	usedKeep := make(map[string]struct{}, len(fetched))
	for i, key := range keys {
		if fresh, ok := fetched[key]; ok {
			if _, used := usedKeep[key]; !used {
				usedKeep[key] = struct{}{}
				out[i] = fresh
				continue
			}
			out[i] = cloneObjectBody(fresh)
			continue
		}
		if cached := c.entries[key]; cached != nil {
			out[i] = cloneObjectBody(cached)
			continue
		}
		out[i] = &ObjectBody{ObjectKey: key}
	}
	return out
}

// evictOldest drops the oldest retained entry from c, returning freed bytes.
// Called by ObjectBodyCursorPool under pool.mtx (lock order pool.mtx -> c.mtx).
func (c *ObjectBodyCursor) evictOldest() int64 {
	// Drop the oldest live entry under c.mtx and return freed bytes to pool.
	c.mtx.Lock()
	var freed int64
	for len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		if prev, ok := c.entries[oldest]; ok {
			freed = int64(len(prev.Body))
			c.heldBytes -= freed
			delete(c.entries, oldest)
			break
		}
	}
	c.mtx.Unlock()
	if freed > 0 && c.pool != nil {
		c.pool.held.Add(-freed)
		c.pool.evictions.Add(1)
	}
	return freed
}

// recordVerified updates the cursor's bounded map for one verified ObjectBody.
// Bodies larger than maxBytes are not retained so budget is never exceeded.
func (c *ObjectBodyCursor) recordVerified(body *ObjectBody) {
	// Ignore nil entries and drop missing-root or withheld entries so the next
	// refresh retries them.
	if body == nil {
		return
	}
	if body.MissingRoot != nil || body.WithheldSize != 0 {
		c.deleteEntry(body.ObjectKey)
		return
	}

	// Refuse entries larger than this cursor's cap or the pool's, trimming pool headroom
	// outside c.mtx when needed to keep lock ordering strictly pool -> cursor.
	bodyBytes := int64(len(body.Body))
	if bodyBytes > c.maxBytes || (c.pool != nil && bodyBytes > c.pool.maxBytes.Load()) {
		c.deleteEntry(body.ObjectKey)
		return
	}
	if c.pool != nil && c.pool.held.Load()+bodyBytes > c.pool.maxBytes.Load() {
		c.pool.evictOthers(bodyBytes, c)
	}

	// Insert a defensive copy and enforce both per-cursor and pool budgets.
	stored := cloneObjectBody(body)
	var delta int64
	var evicted uint64
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return
	}
	if prev, ok := c.entries[body.ObjectKey]; ok {
		prevLen := int64(len(prev.Body))
		c.heldBytes -= prevLen
		delta -= prevLen
		c.entries[body.ObjectKey] = stored
		c.heldBytes += bodyBytes
		delta += bodyBytes
	} else {
		c.entries[body.ObjectKey] = stored
		c.order = append(c.order, body.ObjectKey)
		c.heldBytes += bodyBytes
		delta += bodyBytes
	}

	// Evict oldest retained entries until both per-cursor and pool caps hold.
	for len(c.order) > 0 && (c.heldBytes > c.maxBytes || (c.pool != nil && c.pool.held.Load()+delta > c.pool.maxBytes.Load())) {
		oldest := c.order[0]
		c.order = c.order[1:]
		if oldest == body.ObjectKey && len(c.entries) == 1 {
			if c.pool != nil && c.pool.held.Load()+delta > c.pool.maxBytes.Load() {
				c.heldBytes -= bodyBytes
				delta -= bodyBytes
				delete(c.entries, oldest)
				evicted++
			}
			break
		}
		if prev, ok := c.entries[oldest]; ok {
			prevLen := int64(len(prev.Body))
			c.heldBytes -= prevLen
			delta -= prevLen
			delete(c.entries, oldest)
			evicted++
		}
	}

	// Compact the FIFO order slice when tombstones accumulate.
	if len(c.order) > 2*len(c.entries)+64 {
		compacted := make([]string, 0, len(c.entries))
		seen := make(map[string]struct{}, len(c.entries))
		for _, k := range c.order {
			if _, live := c.entries[k]; !live {
				continue
			}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			compacted = append(compacted, k)
		}
		c.order = compacted
	}
	c.mtx.Unlock()
	if c.pool != nil {
		if delta != 0 {
			c.pool.held.Add(delta)
		}
		if evicted > 0 {
			c.pool.evictions.Add(evicted)
		}
	}
}

// deleteEntry removes key from entries and updates heldBytes and pool.
func (c *ObjectBodyCursor) deleteEntry(key string) {
	// Remove key under c.mtx and return freed bytes to the aggregate pool.
	c.mtx.Lock()
	var freed int64
	if prev, ok := c.entries[key]; ok {
		freed = int64(len(prev.Body))
		c.heldBytes -= freed
		delete(c.entries, key)
	}
	c.mtx.Unlock()
	if freed > 0 && c.pool != nil {
		c.pool.held.Add(-freed)
	}
}

// cloneObjectBody returns an independent copy of body without its one-shot keep.
func cloneObjectBody(body *ObjectBody) *ObjectBody {
	if body == nil {
		return nil
	}
	return &ObjectBody{
		ObjectKey:    body.ObjectKey,
		Body:         bytes.Clone(body.Body),
		Rev:          body.Rev,
		ModSeqno:     body.ModSeqno,
		Exists:       body.Exists,
		WithheldSize: body.WithheldSize,
		MissingRoot:  body.MissingRoot.Clone(),
		rootHash:     body.rootHash,
	}
}

// uniqueKeysInOrder returns distinct keys in their first-seen order.
func uniqueKeysInOrder(keys []string) []string {
	// Deduplicate keys while preserving their first-seen order.
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}
