package space_world

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
)

// The replay payloads root holds the payloads the Space's operations
// reference, so a device replays them without the device that wrote them,
// such as the target of a migration, which has no peer to fetch them from.
//
// Invariants, which the Volume's collector relies on to free no payload a
// replay may still read:
//
//   1. Hold appends every payload root it reads of an operation before it
//     records the order, so every resolved operation of stateHold has all its
//     payloads held, and an unresolved one the roots read without its type.
//   2. An operation is unresolved when its type does not resolve yet, such as
//     a plugin's before the plugin registers, or it does not prepare, such as
//     before its key arrives. Hold leaves it out of stateHold.ops, so the
//     next     Hold reads it again, and marks stateHold unresolved. While
//     stateHold is     unresolved or nil, resetPayloads drops nothing: a
//     payload held before a     restart may belong to an operation whose type
//     is not known yet. So the     payloads root does not shrink while any
//     operation is unresolved, and     Hold logs when one stays unresolved.
//   3. The payloads root also holds the payloads of every position above the
//     installed checkpoint and of every pending admission from its hold on:
//     Apply and the writers append them, and resetPayloads keeps them. It
//     reads the pending admissions under rootMtx at its move, since an
//     admission between its plan and the move appends no root the set already
//     holds, and keeps every held root they reference. It never appends a
//     pending admission's payload: an admission is pending before
//     keepAdmitted keeps its blocks, so the set would name a payload no store
//     holds (PayloadHold.tla). A write that ends with an unknown outcome is
//     no longer pending, but its operation may be durable before any Hold sees
//     it, even on the next adapter. So the payloads of every write the settle
//     set has not resolved are kept too, whichever adapter sent it.
//   4. Only resetPayloads drops a payload, and only one no operation of
//     stateHold, no position and no pending admission references, once every
//     operation of stateHold resolved and the World of its checkpoint is
//     held: the base root holds it, or Install just kept the positions up to
//     it,     whose Worlds the histories hold until the trim moves the base
//     onto it.     An operation leaves the state only when a checkpoint
//     covers it, so that     World holds its effect.
//   5. Only resetPayloads, on the driver goroutine, removes a root from the
//     payload set, and every other change appends. So the roots the set held
//     when resetPayloads read them stay its first roots until it moves it.
//   6. After any mount, the payload hold contains every root the registered
//     handlers report for every operation above the checkpoint. Saved roots
//     are reused only when that is proven: each saved outcome records the
//     PayloadRefsVersion of the transaction rules and of the handler of every
//     operation type of its transaction (PayloadHandlers), and loadCursor
//     keeps its roots as known only when the first equals
//     world_block_tx.PayloadRefsVersion and every other the version
//     OpTypes.Lookup reports. Only Lookup's types may reference payload roots
//     (LookupOn rejects a payload operation from the bus), so every other
//     type's version is zero and needs no bus lookup. When unsure, Hold
//     resolves the operation again, and replay adopts its saved position only
//     with the payloads Hold resolved, so the next cursor records them too.
//   7. No payload stops replay. A payload no source serves, such as one the
//     store lost and wrote off, stays in the set, and the set is moved with
//     it like any other: Hold appends it without requiring it held (see
//     Hold), and resetPayloads flushes only the payloads the set does not
//     hold yet and holds one its flush found no source for all the same. A
//     payload the set holds needs no flush: the swap that added it stored
//     its kept tree, and its reference keeps whatever the store has of it.
//     A refusal or a stop here would leave the Space read only on this
//     replica for good, since every retry asks for the same lost block, while
//     a replay that reads the payload asks the peers for it on its own.
//   8. The set's blocks declare the payloads the store lacks held by peers
//     (rootSet.peerHeld), so such a payload leaves the collector's settle
//     front unchanged and the Volume flips without it. A payload this device
//     writes is stored before its operation is, even when the set names it
//     already for another device's operation: the append of its admission
//     stores one that only memory has, a stage stored any other, and
//     holdAdmitted requires it held, or a Volume that frees refuses the move.
//     So an absent payload is another device's, and the collector
//     frees below it only blocks a replay fetches from the peers again. Hold
//     names an order's payloads before the driver applies it, so a World
//     block that later names the same payload finds it held by peers; one
//     that names it first lands it pending, which holds the flip as before.
//     Land takes a batch's namings in entry order, so within one batch too
//     the first naming decides. This relies on no block this device owes
//     sharing its reference with an absent payload of another device's
//     (AbsentPolicy.tla).
//
// Cost: Hold decodes each operation once, when an order first holds it, and
// appends only the payloads it has not held, as one delta block of the root's
// chain. Each Hold walks the order and the last order once through maps,
// encoding no ref it encoded before. resetPayloads does its work outside
// rootMtx: it encodes the positions' payloads and, on a drop, each held root
// once, and builds the block of the roots it keeps. It takes rootMtx once
// before the flush for one map lookup per position's payload, and its flush
// reads and pins only the payloads the set does not hold yet, usually none,
// since Hold appends them first. Under rootMtx at the move it encodes, on a
// drop, the pending admissions' payloads and the roots appended since it read
// the set, then makes one root move.

// payloadState is what the payload hold knows of the last order Hold saw.
type payloadState struct {
	// world is the World of the order's checkpoint.
	world *block.BlockRef
	// ops are the payloads of each resolved operation of the order, by hash.
	ops map[string]opHold
	// keys counts, for each payload key, the resolved operations that
	// reference it.
	keys map[block.RefKey]int
	// unresolved is set when an operation of the order did not resolve.
	unresolved bool
	// unresolvedSince is when the run of orders with an unresolved operation
	// began, zero while none is unresolved.
	unresolvedSince time.Time
	// loggedAt is when Hold last logged the run, zero before it logged it.
	loggedAt time.Time
}

// unresolvedLogAfter is how long an operation stays unresolved before Hold
// logs that the payloads root cannot shrink, and how often it logs again.
const unresolvedLogAfter = 10 * time.Minute

// opHold is the payloads one operation references.
type opHold struct {
	// refs are the payload roots.
	refs []*block.BlockRef
	// keys holds the key of each root in refs.
	keys []block.RefKey
	// handlers identifies the handlers that reported refs.
	handlers *PayloadHandlers
}

// newOpHold returns the hold of refs, which handlers reported, encoding each
// key once.
func newOpHold(refs []*block.BlockRef, handlers *PayloadHandlers) opHold {
	keys := make([]block.RefKey, len(refs))
	for i, ref := range refs {
		keys[i] = ref.Key()
	}
	return opHold{refs: refs, keys: keys, handlers: handlers}
}

// Hold holds the payloads of every operation of ev above its checkpoint,
// decoding each operation the last order did not hold. The driver calls it
// before it installs or applies anything of ev. An operation that does not
// resolve or prepare is left unresolved for the next Hold, so apply reaches
// the operations before it and reports its failure there.
func (a *Adapter) Hold(ctx context.Context, ev *sobject.OrderEvent) error {
	// Wait for the claim. A transient replay holds nothing.
	if err := a.waitOpened(ctx); err != nil {
		return err
	}
	if a.opts.transient {
		return nil
	}

	// Note the key epoch this device's writes are sealed under.
	if err := a.noteKeyEpoch(ctx, ev.Snapshot); err != nil {
		return err
	}

	// Decode the checkpoint's World.
	base := &InnerState{}
	if err := base.UnmarshalVT(ev.Checkpoint.GetStateData()); err != nil {
		return errors.Wrap(err, "checkpoint World state")
	}
	next := &payloadState{
		world: base.GetHeadRef().GetRootRef(),
		ops:   make(map[string]opHold, len(ev.Order)),
	}

	// Read the payloads of the operations the last order did not hold.
	// The first Hold of a run takes them from the saved cursor where
	// their handlers report the same roots (invariant 6), so a remount
	// resolves only what the cursor lacks.
	prev := a.stateHold
	var saved map[string]opHold
	if prev == nil {
		prev = &payloadState{keys: make(map[block.RefKey]int)}
		saved = a.replay.savedPayloads()
	}
	self := a.so.GetPeerID().String()
	var extra, foreign []*block.BlockRef
	var added []string
	unresolved := 0
	for _, h := range ev.Order {
		key := string(h)
		if op, ok := prev.ops[key]; ok {
			next.ops[key] = op
			continue
		}
		op, known := saved[key]
		var err error
		if !known {
			op, known, err = a.resolveOpHold(ctx, ev.Snapshot, ev.Set, h)
		}
		if err != nil && ctx.Err() != nil {
			return context.Cause(ctx)
		}
		extra = append(extra, op.refs...)
		if ev.Set.Get(h).GetPeerId() != self {
			foreign = append(foreign, op.refs...)
		}
		if err != nil || !known {
			unresolved++
			continue
		}
		next.ops[key] = op
		added = append(added, key)
	}

	// Hold them, then record the order, counting the keys of the
	// operations it added and dropped. The hold does not require its
	// blocks held: the payloads are the order's, mostly written by other
	// devices, so no repeat here could store their trees, and a refusal
	// would stop replay on this replica alone, which replay never does.
	// It is one of the non-strict holds invariant 2 of block_gc's
	// requireTree describes. A payload of another device's operation that a
	// local admission held already needs that hold flushed.
	if len(extra) != 0 {
		if err := a.addPayloads(ctx, extra, false); err != nil {
			return err
		}
		if err := a.flushPayloads(ctx, foreign); err != nil {
			return err
		}
	}
	next.keys = prev.keys
	for _, key := range added {
		for _, k := range next.ops[key].keys {
			next.keys[k]++
		}
	}
	for key, op := range prev.ops {
		if _, ok := next.ops[key]; ok {
			continue
		}
		for _, k := range op.keys {
			if next.keys[k]--; next.keys[k] <= 0 {
				delete(next.keys, k)
			}
		}
	}
	if unresolved != 0 {
		a.noteUnresolved(prev, next, unresolved)
	}
	a.stateHold = next
	return nil
}

// resolveOpHold reads the payloads of operation h of set from snap, as
// opPayloads does, with the handlers that report them. known is false when
// the operation's type, or its handler's version, does not resolve yet, and
// the hold then has only the roots read without them. known is also false at
// a body this build cannot read, which may reference payloads, so the Space
// keeps every payload it holds. err is a failure to read snap.
func (a *Adapter) resolveOpHold(ctx context.Context, snap sobject.SharedObjectStateSnapshot, set *sobject.SOOperationSet, h []byte) (opHold, bool, error) {
	// An operation that runs no transaction references no payloads.
	tx, _, err := replayedTx(ctx, snap, set, h)
	if errors.Is(err, ErrUnreadableOp) {
		return opHold{}, false, nil
	}
	if err != nil || tx == nil {
		return opHold{handlers: newPayloadHandlers(nil)}, err == nil, err
	}

	// Read the roots the transaction references and the handlers that
	// report them.
	refs, err := tx.PayloadRefs(ctx, a.lookupOp)
	if err != nil {
		return opHold{refs: refs}, false, nil
	}
	handlers, err := a.payloadHandlers(ctx, tx)
	if err != nil {
		return opHold{refs: refs}, false, nil
	}
	return newOpHold(refs, handlers), true, nil
}

// txPayloads returns the payload roots of tx, the transaction of the
// operation h, and the handlers that reported them: those Hold read for h,
// or, for an operation Hold did not resolve or a transient replay, those read
// from tx. Hold reads every operation of the order before the driver applies
// it, so a replay resolves each operation's type once to run it and not again
// for its payloads. The driver goroutine calls it.
func (a *Adapter) txPayloads(ctx context.Context, h []byte, tx *world_block_tx.Tx) ([]*block.BlockRef, *PayloadHandlers, error) {
	// Take what Hold read for the operation.
	if a.stateHold != nil {
		if op, ok := a.stateHold.ops[string(h)]; ok {
			return op.refs, op.handlers, nil
		}
	}

	// Otherwise read the roots and handlers from tx.
	refs, err := tx.PayloadRefs(ctx, a.lookupOp)
	if err != nil {
		return nil, nil, err
	}
	handlers, err := a.payloadHandlers(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	return refs, handlers, nil
}

// payloadHandlers returns the handlers of the operation types of tx, each
// once and sorted by type, with the version under which each reports payload
// roots (payloadVersion).
func (a *Adapter) payloadHandlers(ctx context.Context, tx *world_block_tx.Tx) (*PayloadHandlers, error) {
	// Collect the operation types.
	var types []string
	txOpTypes(tx, func(opTypeID string) {
		types = append(types, opTypeID)
	})
	slices.Sort(types)
	types = slices.Compact(types)

	// Record each with its version.
	handlers := make([]*PayloadHandler, len(types))
	for i, opTypeID := range types {
		version, err := a.payloadVersion(ctx, opTypeID)
		if err != nil {
			return nil, err
		}
		handlers[i] = &PayloadHandler{OpTypeId: opTypeID, Version: version}
	}
	return newPayloadHandlers(handlers), nil
}

// newPayloadHandlers returns the handlers that report an operation's payload
// roots: the operation type handlers given, sorted by type, and the
// transaction rules under their current version.
func newPayloadHandlers(handlers []*PayloadHandler) *PayloadHandlers {
	return &PayloadHandlers{Handlers: handlers, TxVersion: world_block_tx.PayloadRefsVersion}
}

// handlersCurrent reports whether the transaction rules and every handler h
// records report payload roots under their current versions, so the payloads
// h covers are what the operation references. An h without the transaction
// version, such as one a cursor saved before it was recorded, is unknown and
// reports false.
func (a *Adapter) handlersCurrent(ctx context.Context, h *PayloadHandlers) bool {
	if h.GetTxVersion() != world_block_tx.PayloadRefsVersion {
		return false
	}
	for _, handler := range h.GetHandlers() {
		version, err := a.payloadVersion(ctx, handler.GetOpTypeId())
		if err != nil || version != handler.GetVersion() {
			return false
		}
	}
	return true
}

// payloadVersion returns OpTypes.payloadVersion for opTypeID, cached for the
// Adapter's life, since a type's handler in Lookup does not change while the
// process runs.
func (a *Adapter) payloadVersion(ctx context.Context, opTypeID string) (uint32, error) {
	// Return the cached version.
	a.payloadVersionsMtx.Lock()
	version, ok := a.payloadVersions[opTypeID]
	a.payloadVersionsMtx.Unlock()
	if ok {
		return version, nil
	}

	// Resolve and cache it.
	version, err := a.opts.OpTypes.payloadVersion(ctx, opTypeID)
	if err != nil {
		return 0, err
	}
	a.payloadVersionsMtx.Lock()
	a.payloadVersions[opTypeID] = version
	a.payloadVersionsMtx.Unlock()
	return version, nil
}

// txOpTypes calls fn with the type of each operation tx applies, in a batch
// too, without decoding any operation.
func txOpTypes(tx *world_block_tx.Tx, fn func(opTypeID string)) {
	switch tx.GetTxType() {
	case world_block_tx.TxType_TxType_APPLY_WORLD_OP:
		fn(tx.GetTxApplyWorldOp().GetOperationTypeId())
	case world_block_tx.TxType_TxType_APPLY_OBJECT_OP:
		fn(tx.GetTxApplyObjectOp().GetOperationTypeId())
	case world_block_tx.TxType_TxType_BATCH:
		for _, btx := range tx.GetTxBatch().GetTxs() {
			txOpTypes(btx, fn)
		}
	}
}

// noteUnresolved marks next unresolved, with n operations unresolved, and
// logs once the run that began in prev has lasted unresolvedLogAfter, then at
// most once each unresolvedLogAfter. The line references no operation, key or
// config.
func (a *Adapter) noteUnresolved(prev, next *payloadState, n int) {
	// Carry the run's start and last line from prev.
	now := time.Now()
	next.unresolved, next.unresolvedSince, next.loggedAt = true, prev.unresolvedSince, prev.loggedAt
	if next.unresolvedSince.IsZero() {
		next.unresolvedSince = now
	}

	// Log once the run and the time since the last line are long enough.
	if now.Sub(next.unresolvedSince) < unresolvedLogAfter || (!next.loggedAt.IsZero() && now.Sub(next.loggedAt) < unresolvedLogAfter) {
		return
	}
	next.loggedAt = now
	a.le.WithField("unresolved-ops", n).
		WithField("unresolved-for", now.Sub(next.unresolvedSince).Round(time.Second).String()).
		Warn("operations stay unresolved, so their Space keeps every payload it holds")
}

// resetPayloads holds the payloads of the operations of the last order Hold
// saw and of the positions above the checkpoint, and keeps those the set holds
// for the pending admissions, dropping the others once every operation of that
// order resolved and its checkpoint World is held: the base root holds it, or
// kept reports that Install just kept the positions up to the replay base and
// the replay base is that World. Without a drop it appends the positions'
// payloads it does not hold yet. A pending admission appends its own payloads
// once its blocks are kept (invariant 3). The driver goroutine calls it.
func (a *Adapter) resetPayloads(ctx context.Context, kept bool) error {
	// Key the positions' payloads outside the lock.
	positions := a.replay.payloads()
	posKeys := newOpHold(positions, nil).keys

	// Read the base, the held payloads and the payloads the set does not
	// hold yet, which alone the flush needs.
	unlock, err := a.lockRootMtx(ctx)
	if err != nil {
		return err
	}
	base, snap, loads := a.held[RootReplayBase], a.payloads.roots, a.rootLoads
	var reach []*block.BlockRef
	for i, ref := range positions {
		if _, ok := a.payloads.keys[posKeys[i]]; !ok {
			reach = append(reach, ref)
		}
	}
	unlock()

	// Plan the drop once the order resolved and its World is held.
	st := a.stateHold
	var drop *payloadDrop
	if st != nil && !st.unresolved &&
		(refEqual(base, st.world) || (kept && refEqual(a.replay.base.GetHeadRef().GetRootRef(), st.world))) {
		if drop, err = planPayloadDrop(&a.payloads, snap, st.keys, posKeys); err != nil {
			return err
		}
	}
	if drop != nil && a.resetPlanned != nil {
		a.resetPlanned()
	}

	// Flush the payloads the set did not hold and take the lock, holding a
	// payload no source served all the same (invariant 7). Then find the
	// payloads not held yet.
	release, _, _, err := a.lockRootsServed(ctx, reach)
	if err != nil {
		return err
	}
	defer release()
	h := &a.payloads
	if err := a.settleHeld(ctx, h, positions); err != nil {
		return err
	}
	if a.rootLoads != loads {
		// The plan read a set a dropped move never stored. Keep every root
		// now, and let a later reset drop them.
		drop = nil
	}
	var missing []*block.BlockRef
	for i, ref := range positions {
		if _, ok := h.keys[posKeys[i]]; !ok {
			missing = append(missing, ref)
		}
	}

	// Append them, or move onto the planned set with them and every held
	// root a pending admission references, read under the lock (invariant 3).
	if drop == nil {
		return a.appendRoots(ctx, h, missing, false)
	}
	admitted := slices.DeleteFunc(a.pendingPayloads(), func(ref *block.BlockRef) bool { return !h.holds(ref) })
	return a.movePayloadDrop(ctx, drop, len(snap), slices.Concat(missing, admitted))
}

// pendingPayloads returns the payloads of the pending admissions and of the
// writes the settle set has not resolved. It reads both under one bcast hold,
// since decide moves a write from the first to the second under it. The driver
// goroutine calls it.
func (a *Adapter) pendingPayloads() []*block.BlockRef {
	var payloads []*block.BlockRef
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		payloads = a.settles.unresolvedPayloads()
		for _, adm := range a.pending {
			payloads = append(payloads, adm.payloads...)
		}
	})
	return payloads
}

// payloadDrop is the payload set resetPayloads moves onto: the held roots it
// keeps, encoded as one block.
type payloadDrop struct {
	// roots are the kept roots, in held order.
	roots []*block.BlockRef
	// keys are the keys of roots.
	keys map[block.RefKey]struct{}
	// entry is the HeldRoots block referencing roots, nil when it keeps
	// none.
	entry *block.PutBatchEntry
}

// planPayloadDrop returns the roots of held, the roots of h, that keys or
// posKeys contain, with the block that holds them, or nil when it keeps every
// root. It runs outside rootMtx, so it reads only h's name.
func planPayloadDrop(h *rootSet, held []*block.BlockRef, keys map[block.RefKey]int, posKeys []block.RefKey) (*payloadDrop, error) {
	// Key the positions' payloads beside the order's.
	pos := make(map[block.RefKey]struct{}, len(posKeys))
	for _, k := range posKeys {
		pos[k] = struct{}{}
	}

	// Keep the held roots either key set contains.
	d := &payloadDrop{keys: make(map[block.RefKey]struct{}, len(keys)+len(pos))}
	for _, ref := range held {
		k := ref.Key()
		_, atPos := pos[k]
		if keys[k] == 0 && !atPos {
			continue
		}
		d.roots = append(d.roots, ref)
		d.keys[k] = struct{}{}
	}
	if len(d.roots) == len(held) {
		return nil, nil
	}

	// Encode the block that holds them.
	if len(d.roots) != 0 {
		var err error
		if d.entry, err = h.entry(&HeldRoots{Roots: d.roots}, d.roots); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// movePayloadDrop moves the payloads root onto the roots of d, followed by
// the roots appended since the set held n roots and missing, as at most two
// blocks. The caller holds rootMtx.
func (a *Adapter) movePayloadDrop(ctx context.Context, d *payloadDrop, n int, missing []*block.BlockRef) error {
	// Take the roots appended since the plan read the set (invariant 5).
	h := &a.payloads
	if len(h.roots) < n {
		return errors.Errorf("payload set shrank from %d to %d roots outside resetPayloads", n, len(h.roots))
	}
	extra := dedupRefs(slices.Concat(h.roots[n:], missing))
	keys := d.keys
	extra = slices.DeleteFunc(extra, func(ref *block.BlockRef) bool {
		k := ref.Key()
		if _, ok := keys[k]; ok {
			return true
		}
		keys[k] = struct{}{}
		return false
	})

	// Record the kept block, then the appended roots with the block as
	// their Prev.
	var entries []*block.PutBatchEntry
	var top *block.BlockRef
	links := 0
	if d.entry != nil {
		entries, top, links = append(entries, d.entry), d.entry.Ref, 1
	}
	if len(extra) != 0 {
		refs := slices.Clone(extra)
		if top != nil {
			refs = append(refs, top)
		}
		entry, err := h.entry(&HeldRoots{Roots: extra, Prev: top}, refs)
		if err != nil {
			return err
		}
		entries, top = append(entries, entry), entry.Ref
		links++
	}

	// Move the root, then record the roots it holds.
	if err := a.moveRootsLocked(ctx, entries, block.NamedRoot{Name: h.name, Ref: top}); err != nil {
		return err
	}
	h.roots, h.keys, h.links = slices.Concat(d.roots, extra), keys, links
	return nil
}
