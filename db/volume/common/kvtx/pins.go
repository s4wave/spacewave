package kvtx

import (
	"context"
	"strings"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/volume"
)

// pinRootPrefix prefixes the reader pins of the Volume's bucket with the empty
// ID. A pin's name is the prefix, this process's ID, a slash and the pinned
// block's key, so each process holds its own pin of a block under its own
// lease.
const pinRootPrefix = "pin:"

// stageRootPrefix prefixes the stages of the Volume's bucket with the empty
// ID. A stage holds each block it holds under the stage's name, a slash and
// the block's key.
const stageRootPrefix = "stage:"

// rootPin counts the in-process readers of one pinned root. A root whose last
// reader leaves keeps its pin at count zero, in the Volume's idle pins, until
// a changing direct transaction carries the release, and a new reader
// meanwhile reuses it.
type rootPin struct {
	// ref is the pinned block.
	ref *block.BlockRef
	// count is the number of unreleased pins.
	count int
	// settled is non-nil while the pin is being written or released, and
	// closes when that write finishes.
	settled chan struct{}
}

// pinRootName returns the name of this process's pin of ref.
func (v *Volume) pinRootName(ref *block.BlockRef) string {
	return refRootName(pinRootPrefix+v.procID, ref)
}

// refRootName returns the name owner, a slash and ref's block key: its hash
// type byte and digest, as the liveness records encode it. Every name it
// builds carries a process ID that no later process reuses, and no reader
// decodes the ref back out of one, so the name skips the base58 encoding of
// MarshalString, whose cost grows with the square of the digest's length, and
// costs one allocation.
func refRootName(owner string, ref *block.BlockRef) string {
	// Write the owner, the slash and the key into one allocation.
	var key [1 + 64]byte
	var name strings.Builder
	name.Grow(len(owner) + 1 + 1 + len(ref.GetHash().GetHash()))
	name.WriteString(owner)
	name.WriteByte('/')
	name.Write(block_gc.AppendBlockKey(key[:0], ref))
	return name.String()
}

// PinBucketRoot holds ref under a leased root of this process until the
// returned release, so the collector keeps the graph under it after the named
// root that reached it moves. A process that dies releases its pins when their
// lease lapses.
func (v *Volume) PinBucketRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	_, release, err := v.pinRoot(ctx, ref, false)
	return release, err
}

// pinRoot reserves an in-process reader of ref and returns the pin's root
// name. The first reader writes the pin. A prepared pin's root is written by
// the publication transaction that publishes ref instead. rootPinMu guards only
// the counts: pin writes run outside it, so pinning a pinned root never waits
// for another root's transaction.
func (v *Volume) pinRoot(ctx context.Context, ref *block.BlockRef, prepared bool) (string, func(), error) {
	name := v.pinRootName(ref)
	for {
		// Refuse new pins after the Volume closes.
		unlock, err := v.rootPinMu.Lock(ctx)
		if err != nil {
			return "", nil, err
		}
		if v.rootPinsClosed {
			unlock()
			return "", nil, volume.ErrVolumeClosed
		}

		// Wait out a pin write in flight, then observe its result.
		pin := v.rootPins[name]
		if pin != nil && pin.settled != nil {
			settled := pin.settled
			unlock()
			select {
			case <-ctx.Done():
				return "", nil, context.Cause(ctx)
			case <-settled:
			}
			continue
		}
		release := sync.OnceFunc(func() { v.unpinRoot(name) })

		// A pinned root only gains a reader, and an idle one is idle no more.
		if pin != nil {
			if pin.count == 0 {
				delete(v.idlePins, name)
			}
			pin.count++
			unlock()
			return name, release, nil
		}

		// The publication transaction writes a prepared root's pin.
		if prepared {
			v.rootPins[name] = &rootPin{ref: ref, count: 1}
			unlock()
			return name, release, nil
		}

		// Write the pin. Concurrent pins of this root wait for it.
		pin = &rootPin{ref: ref, count: 1, settled: make(chan struct{})}
		v.rootPins[name] = pin
		unlock()
		err = v.withProcessLease(ctx, func(p *physicalTx, lease string) error {
			_, err := v.land(ctx, p, "", nil, []block.NamedRoot{{Name: name, Ref: ref, Lease: lease}})
			return err
		})
		v.settleRootPin(name, pin, err != nil)
		if err != nil {
			return "", nil, err
		}
		return name, release, nil
	}
}

// unpinRoot releases one reader. The last release leaves the pin idle for the
// next changing direct transaction to release, so it costs no write barrier
// of its own.
func (v *Volume) unpinRoot(name string) {
	unlock, _ := v.rootPinMu.Lock(context.Background())
	defer unlock()
	if pin := v.rootPins[name]; !v.rootPinsClosed && pin != nil && pin.count != 0 {
		pin.count--
		v.noteIdle(name, pin)
	}
}

// settleRootPin finishes a pin write and wakes pins waiting on it. A failed
// write or a completed release forgets the pin. A pin whose readers all left
// meanwhile, or whose release failed, is idle.
func (v *Volume) settleRootPin(name string, pin *rootPin, forget bool) {
	// Forget a failed or released pin, then wake its waiters.
	unlock, _ := v.rootPinMu.Lock(context.Background())
	defer unlock()
	if forget && v.rootPins[name] == pin {
		delete(v.rootPins, name)
	}
	close(pin.settled)
	pin.settled = nil
	if !forget && v.rootPins[name] == pin {
		v.noteIdle(name, pin)
	}
}

// noteIdle adds a pin with no reader and no write in flight to the idle pins,
// under rootPinMu.
func (v *Volume) noteIdle(name string, pin *rootPin) {
	if pin.count == 0 && pin.settled == nil {
		v.idlePins[name] = pin
	}
}

// stageReleaseRoots bounds the roots of released stages one changing direct
// transaction releases, and the released stages it looks at. The next
// transaction, or the Volume's idle drain, releases the rest, so an unrelated
// writer pays at most this many root moves for a stage another released.
const stageReleaseRoots = 1024

// stageSlice is the part of one released stage's roots a transaction releases.
type stageSlice struct {
	// stage is the stage's name.
	stage string
	// after is the name of the last root the slice releases, where the next
	// slice resumes, or the cursor it started at when it releases none.
	after string
	// roots is how many roots the slice releases.
	roots int
	// done is set when the slice reached the end of the stage's roots, so
	// the stage has none left once the transaction commits.
	done bool
}

// deferredEdits are the deferred edits one direct transaction carries.
type deferredEdits struct {
	// unpins are the released pins whose releases the transaction carries,
	// keyed by root name.
	unpins map[string]*rootPin
	// stages are the slices of the released stages whose roots the
	// transaction releases, oldest stage first.
	stages []stageSlice
	// proofs are the block keys of the pending proofs the transaction
	// carries.
	proofs []string
}

// applyDeferred writes into p the releases of the idle reader pins, up to
// stageReleaseRoots roots of the released stages, oldest stage first, and up
// to rootProofRide pending root proofs, reading only those, not every pin and
// stage of the process. A proof whose root is gone is dropped. The caller
// settles the returned edits once the transaction ends, also on error.
func (v *Volume) applyDeferred(ctx context.Context, p *physicalTx) (deferredEdits, error) {
	// Reserve each idle pin.
	var edits deferredEdits
	var releases []block.NamedRoot
	unlock, err := v.rootPinMu.Lock(ctx)
	if err != nil {
		return edits, err
	}
	if len(v.idlePins) != 0 {
		edits.unpins = make(map[string]*rootPin, len(v.idlePins))
	}
	for name, pin := range v.idlePins {
		pin.settled = make(chan struct{})
		edits.unpins[name] = pin
		releases = append(releases, block.NamedRoot{Name: name, Previous: pin.ref})
	}
	clear(v.idlePins)
	unlock()

	// Release each released pin the collector has not released for a lapsed
	// lease, then the roots of the oldest released stages.
	releases, err = heldRoots(ctx, p, releases)
	if err != nil {
		return edits, err
	}
	stageRoots, err := v.takeStageRoots(ctx, p, &edits)
	if err != nil {
		return edits, err
	}
	releases = append(releases, stageRoots...)
	if len(releases) != 0 {
		if _, err := v.land(ctx, p, "", nil, releases); err != nil {
			return edits, err
		}
	}

	// Write the proofs of at most rootProofRide pending roots still stored.
	edits.proofs, err = v.carryRootProofs(ctx, p, rootProofRide)
	return edits, err
}

// takeStageRoots lists up to stageReleaseRoots roots of the oldest released
// stages in p, from each stage's cursor, and records in edits the slice taken
// of each stage, before its list, so a failed list still hands the stage back.
// The stages it takes leave the queue until settleDeferred.
func (v *Volume) takeStageRoots(ctx context.Context, p *physicalTx, edits *deferredEdits) ([]block.NamedRoot, error) {
	var releases []block.NamedRoot
	for len(releases) < stageReleaseRoots && len(edits.stages) < stageReleaseRoots {
		// Take the oldest released stage from the queue.
		stage, after, ok, err := v.popReleasedStage(ctx)
		if err != nil || !ok {
			return releases, err
		}
		edits.stages = append(edits.stages, stageSlice{stage: stage, after: after})
		slice := &edits.stages[len(edits.stages)-1]

		// List its next roots, within what the transaction has left.
		roots, done, err := listStageRootsAfter(ctx, p, stage, after, stageReleaseRoots-len(releases))
		if err != nil {
			return releases, err
		}
		slice.done, slice.roots = done, len(roots)
		if len(roots) != 0 {
			slice.after = roots[len(roots)-1].Name
		}
		releases = append(releases, roots...)
	}
	return releases, nil
}

// popReleasedStage removes the oldest released stage from the queue and
// returns it with the name of the last root a committed slice released, empty
// before the first. ok is false when no released stage waits.
func (v *Volume) popReleasedStage(ctx context.Context) (stage, after string, ok bool, err error) {
	// Take the lock the queue is guarded by.
	unlock, err := v.rootPinMu.Lock(ctx)
	if err != nil {
		return "", "", false, err
	}
	defer unlock()

	// Skip a stage Close forgot, and take the first one the Volume still holds.
	for len(v.releasedStages) != 0 {
		stage, v.releasedStages = v.releasedStages[0], v.releasedStages[1:]
		if st := v.stages[stage]; st != nil {
			return stage, st.drained, true, nil
		}
	}
	return "", "", false, nil
}

// settleDeferred finishes a transaction's deferred edits. A committed
// transaction forgets its released pins and pending proofs, the stages it
// released to their end, and moves the cursor of a stage it released part of.
// Otherwise the pins are idle and the stages go back to the queue's front, in
// their order and at their old cursors, and the next changing transaction
// carries them with the proofs. A stage left over wakes the idle drain.
func (v *Volume) settleDeferred(edits deferredEdits, committed bool) {
	// Settle the released pins, forgetting them only after a commit, and
	// forget the proofs a committed transaction wrote.
	for name, pin := range edits.unpins {
		v.settleRootPin(name, pin, committed)
	}
	if committed {
		v.forgetRootProofs(edits.proofs)
	}

	// Forget the stages a committed transaction released to their end, and
	// hand the others back, ahead of the stages released since. A slice that
	// found no root has nothing to release, so it is done whatever the commit.
	if len(edits.stages) == 0 {
		return
	}
	unlock, _ := v.rootPinMu.Lock(context.Background())
	defer unlock()
	var back []string
	for _, slice := range edits.stages {
		st := v.stages[slice.stage]
		switch {
		case slice.done && (committed || slice.roots == 0):
			delete(v.stages, slice.stage)
		case st == nil:
			// Close forgot the stage.
		default:
			if committed {
				st.drained = slice.after
			}
			back = append(back, slice.stage)
		}
	}
	v.releasedStages = append(back, v.releasedStages...)
	if len(v.releasedStages) != 0 {
		v.wakeStageDrain()
	}
}

// closeRootPins stops new reader pins and stages, then releases every pin and
// stage root of this process in one transaction.
func (v *Volume) closeRootPins() error {
	// Stop new pins and stages.
	ctx := context.Background()
	unlock, _ := v.rootPinMu.Lock(ctx)
	v.rootPinsClosed = true

	// Take every pin and stage this process holds.
	var releases []block.NamedRoot
	for name, pin := range v.rootPins {
		releases = append(releases, block.NamedRoot{Name: name, Previous: pin.ref})
	}
	stages := make([]string, 0, len(v.stages))
	for stage := range v.stages {
		stages = append(stages, stage)
	}

	// Forget them all.
	clear(v.rootPins)
	clear(v.idlePins)
	clear(v.stages)
	v.releasedStages = nil
	unlock()
	if (len(releases) == 0 && len(stages) == 0) || !v.HoldsRoots() {
		return nil
	}

	// Release them together. A pin a crash of an earlier write left unwritten
	// releases nothing.
	return v.withDirectAtomic(ctx, func(p *physicalTx) error {
		// Gather the stages' roots.
		for _, stage := range stages {
			stageRoots, err := listStageRoots(ctx, p, stage)
			if err != nil {
				return err
			}
			releases = append(releases, stageRoots...)
		}

		// Release the roots still held.
		held, err := heldRoots(ctx, p, releases)
		if err != nil {
			return err
		}
		_, err = v.land(ctx, p, "", nil, held)
		return err
	})
}

// heldRoots returns the releases of roots of the bucket with the empty ID
// that still hold their Previous in p, leaving out those the collector
// released for a lapsed lease, or that a crash left unwritten.
func heldRoots(ctx context.Context, p *physicalTx, releases []block.NamedRoot) ([]block.NamedRoot, error) {
	held := releases[:0]
	for _, root := range releases {
		ref, err := heldRoot(ctx, p, "", root.Name)
		if err != nil {
			return nil, err
		}
		if !ref.GetEmpty() && ref.EqualsRef(root.Previous) {
			held = append(held, root)
		}
	}
	return held, nil
}
