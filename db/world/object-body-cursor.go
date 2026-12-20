package world

import (
	"bytes"
	"context"
	"errors"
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
	// heldBytes tracks current retained body bytes across entries.
	heldBytes int64
	// seqno is the World seqno of the cursor's current verified snapshot.
	seqno uint64
	// entries holds verified read-only body entries keyed by object key.
	entries map[string]*ObjectBody
	// order tracks insertion order of keys in entries for FIFO eviction.
	order []string
}

// NewObjectBodyCursor returns a subscriber-private cursor bound to engine with
// a hard byte budget for retained verified bodies. Pass maxBytes <= 0 for the
// default 4 MiB budget.
func NewObjectBodyCursor(engine Engine, maxBytes int64) *ObjectBodyCursor {
	if maxBytes <= 0 {
		maxBytes = defaultObjectBodyCursorMaxBytes
	}
	return &ObjectBodyCursor{
		engine:   engine,
		maxBytes: maxBytes,
		entries:  make(map[string]*ObjectBody),
	}
}

// Reset discards every retained body and resets the cursor's verified seqno.
// Call Reset on reconnect, scope replacement, or suspected storage corruption.
func (c *ObjectBodyCursor) Reset() {
	clear(c.entries)
	c.order = c.order[:0]
	c.heldBytes = 0
	c.seqno = 0
}

// HeldBytes returns the body bytes currently retained by this cursor.
func (c *ObjectBodyCursor) HeldBytes() int64 {
	return c.heldBytes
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
			c.seqno = seqno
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
	c.seqno = seqno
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

	// Build known versions for keys currently held in this subscriber's snapshot.
	known := c.knownVersions(keys)
	page, consumed, seqno, err := GetObjectBodiesBatchPageConditional(ctx, ws, keys, known, byteBudget)
	if err != nil {
		return nil, 0, 0, err
	}

	// Materialize unchanged entries from verified state and enforce byteBudget
	// on the materialized page so callers observe identical paging semantics.
	out := make([]*ObjectBody, 0, len(page))
	encodedSize := 0
	for i, entry := range page {
		mat := c.materializeEntry(entry)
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
	c.seqno = seqno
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
		c.seqno = txSeqno
		seqno = txSeqno
		return cb(txSeqno, out)
	})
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
	c.seqno = seqno
	for _, body := range bodies {
		c.recordVerified(body)
	}
	return bodies, seqno, nil
}

// collectStatePages reads every conditional page of keys at one World seqno.
func (c *ObjectBodyCursor) collectStatePages(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, uint64, error) {
	// Prepare per-key known versions and output accumulator.
	known := c.knownVersions(keys)
	out := make([]*ObjectBody, 0, len(keys))
	var worldSeqno uint64

	// Stream conditional pages and require every page to match the first seqno.
	for start := 0; start < len(keys); {
		page, consumed, seqno, err := GetObjectBodiesBatchPageConditional(
			ctx,
			ws,
			keys[start:],
			known[start:],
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
		for _, entry := range page {
			out = append(out, c.materializeEntry(entry))
		}
		if consumed == 0 {
			break
		}
		start += int(consumed)
	}
	return out, worldSeqno, nil
}

// knownVersions builds a per-key version slice from verified cursor entries.
func (c *ObjectBodyCursor) knownVersions(keys []string) []ObjectBodyVersion {
	// Return nil immediately when the cursor holds no verified entries.
	if len(c.entries) == 0 {
		return nil
	}

	// Populate verified (Rev, ModSeqno) entries aligned with keys.
	known := make([]ObjectBodyVersion, len(keys))
	anyKnown := false
	for i, key := range keys {
		cached := c.entries[key]
		if cached != nil && cached.Exists && cached.MissingRoot == nil &&
			cached.WithheldSize == 0 && cached.Rev != 0 && cached.ModSeqno != 0 {
			known[i] = ObjectBodyVersion{Rev: cached.Rev, ModSeqno: cached.ModSeqno}
			anyKnown = true
		}
	}
	if !anyKnown {
		return nil
	}
	return known
}

// materializeEntry turns a conditional batch entry into a full caller-owned
// ObjectBody and updates the cursor's retained state.
func (c *ObjectBodyCursor) materializeEntry(entry *ObjectBody) *ObjectBody {
	// Rebuild an unchanged entry from the cursor's verified copy.
	if entry.Unchanged {
		cached := c.entries[entry.ObjectKey]
		if cached != nil && cached.Exists && cached.Rev == entry.Rev && cached.ModSeqno == entry.ModSeqno {
			return &ObjectBody{
				ObjectKey: entry.ObjectKey,
				Body:      bytes.Clone(cached.Body),
				Rev:       entry.Rev,
				ModSeqno:  entry.ModSeqno,
				Exists:    true,
			}
		}
	}

	// Record a freshly fetched entry in the cursor.
	c.recordVerified(entry)
	return entry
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

	// Retain a defensive copy for existing bodies within budget, or an absent
	// marker for deleted objects.
	bodyBytes := int64(len(body.Body))
	if bodyBytes > c.maxBytes {
		c.deleteEntry(body.ObjectKey)
		return
	}
	stored := cloneObjectBody(body)
	if prev, ok := c.entries[body.ObjectKey]; ok {
		c.heldBytes -= int64(len(prev.Body))
		c.entries[body.ObjectKey] = stored
		c.heldBytes += bodyBytes
	} else {
		c.entries[body.ObjectKey] = stored
		c.order = append(c.order, body.ObjectKey)
		c.heldBytes += bodyBytes
	}

	// Evict oldest retained entries until heldBytes fits maxBytes.
	for c.heldBytes > c.maxBytes && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		if oldest == body.ObjectKey && len(c.entries) == 1 {
			break
		}
		if prev, ok := c.entries[oldest]; ok {
			c.heldBytes -= int64(len(prev.Body))
			delete(c.entries, oldest)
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
}

// deleteEntry removes key from entries and updates heldBytes.
func (c *ObjectBodyCursor) deleteEntry(key string) {
	if prev, ok := c.entries[key]; ok {
		c.heldBytes -= int64(len(prev.Body))
		delete(c.entries, key)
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
