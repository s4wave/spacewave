package provider_spacewave

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
)

// leasedHolds records the stages and pins a Space's handles hold in the local
// cache bucket, so a storage fence answer lists them beside the named roots.
// The Volume keeps every stage and pin under its own bucket, shared by every
// Space, so only the Space's handles know which ones are the Space's.
//
// Invariant: a stage is recorded here from the moment OpenStage returns, and
// a pin from before it takes effect, until its release starts. A writer holds
// each block it stored and references again without a put under a named root,
// a stage or a pin, so a listing of all three names every block a later root
// of the writer can land on without a new upload probe.
//
// The listing reads the pins and stages as of one moment, but each stage's
// blocks and the named roots after it at later moments, so a block can move
// during it from a holder not yet read to one already read. Such a move ends
// in a named root move or a stage's release of roots, which count on releases
// before the old holder lets go: a listing the count did not change across
// missed no block.
type leasedHolds struct {
	// releases counts the named root moves and stage root releases through
	// the Space's handles, each counted before it takes effect.
	releases atomic.Uint64

	// mtx guards the fields, and is held across a listing so no stage or pin
	// opens or ends while it runs.
	mtx sync.Mutex
	// next numbers the recorded stages.
	next uint64
	// stages are the open stages by number.
	stages map[uint64]block.StoreOps
	// pins count the open pins of each root by its key.
	pins map[string]*leasedPin
}

// leasedPin is one pinned root and its count of open pins.
type leasedPin struct {
	// ref is the pinned root.
	ref *block.BlockRef
	// n counts the open pins.
	n int
}

// newLeasedHolds returns an empty record.
func newLeasedHolds() *leasedHolds {
	return &leasedHolds{stages: make(map[uint64]block.StoreOps), pins: make(map[string]*leasedPin)}
}

// addStage records an open stage and returns the release that ends the
// record and then calls release.
func (h *leasedHolds) addStage(stage block.StoreOps, release func()) func() {
	// Record the stage.
	h.mtx.Lock()
	h.next++
	id := h.next
	h.stages[id] = stage
	h.mtx.Unlock()

	// End the record before the stage releases its blocks.
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mtx.Lock()
			delete(h.stages, id)
			h.mtx.Unlock()
			release()
		})
	}
}

// pin records a pin of ref, then calls take to pin it, and returns the
// release that ends the record and then calls take's release. The record
// comes first so no listing misses a pin that has taken effect; a listing
// between the record and the pin only lists ref early. A failed take ends the
// record and returns its error.
func (h *leasedHolds) pin(ref *block.BlockRef, take func() (func(), error)) (func(), error) {
	// Count the pin before it takes effect.
	key := ref.MarshalString()
	h.mtx.Lock()
	pin := h.pins[key]
	if pin == nil {
		pin = &leasedPin{ref: ref}
		h.pins[key] = pin
	}
	pin.n++
	h.mtx.Unlock()

	// Take it, uncounting it on failure.
	release, err := take()
	if err != nil {
		h.unpin(key, pin)
		return nil, err
	}

	// Uncount it before the pin releases its root.
	var once sync.Once
	return func() {
		once.Do(func() {
			h.unpin(key, pin)
			release()
		})
	}, nil
}

// unpin uncounts one pin of the root at key.
func (h *leasedHolds) unpin(key string, pin *leasedPin) {
	h.mtx.Lock()
	if pin.n--; pin.n == 0 {
		delete(h.pins, key)
	}
	h.mtx.Unlock()
}

// noteRelease counts a named root move or stage root release about to take
// effect.
func (h *leasedHolds) noteRelease() {
	h.releases.Add(1)
}

// list calls fn with each pinned root and each block an open stage holds. It
// reads each stage's in-memory record under mtx. A stage whose holds cannot
// be read returns its error, such as block.ErrHeldUnknown.
func (h *leasedHolds) list(ctx context.Context, fn func(*block.BlockRef) error) error {
	// List the pins and stages as of one moment.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	for _, pin := range h.pins {
		if err := fn(pin.ref); err != nil {
			return err
		}
	}
	for _, stage := range h.stages {
		roots, err := block.StageRoots(ctx, stage)
		if err != nil {
			return err
		}
		for _, ref := range roots {
			if err := fn(ref); err != nil {
				return err
			}
		}
	}
	return nil
}
