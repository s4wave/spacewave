package provider_spacewave

import (
	"sync"

	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
)

// probeViews tracks the catalog sequence of each upload dedup view in use, so
// a fence answer can report a sequence no probe of this device reads behind.
//
// A view taken at published sequence S reads every catalog change through S,
// trash marks included, because applyManifestDelta publishes the lower
// store's snapshot before it advances published. floor is therefore a
// sequence that every view in use, and every view taken later, reads at or
// past.
type probeViews struct {
	// mtx guards published and held.
	mtx sync.Mutex
	// published is the pulled catalog sequence the lower store's snapshot
	// has reached, zero before the first pull.
	published uint64
	// held counts the views in use by the published sequence each was taken
	// at.
	held map[uint64]int
}

// advance records that the lower store's snapshot reached catalog sequence
// seq. The caller publishes the snapshot first.
func (p *probeViews) advance(seq uint64) {
	p.mtx.Lock()
	p.published = max(p.published, seq)
	p.mtx.Unlock()
}

// acquire returns the current dedup view of lower, which leaves out trash
// packs, and a release the caller calls once it no longer probes the view.
func (p *probeViews) acquire(lower *packfile_store.PackfileStore) (*packfile_store.ManifestSnapshot, func()) {
	// Register the published sequence, then read a snapshot at or past it.
	p.mtx.Lock()
	seq := p.published
	if p.held == nil {
		p.held = make(map[uint64]int)
	}
	p.held[seq]++
	p.mtx.Unlock()
	view := lower.SnapshotManifest().WithoutTrash()

	// Release the registration once.
	var once sync.Once
	return view, func() {
		once.Do(func() { p.release(seq) })
	}
}

// release drops one view registered at seq.
func (p *probeViews) release(seq uint64) {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	if p.held[seq]--; p.held[seq] == 0 {
		delete(p.held, seq)
	}
}

// floor returns the lowest catalog sequence a view in use reads, or the
// published sequence when none is in use. Zero means unknown.
func (p *probeViews) floor() uint64 {
	// Lower the published sequence to the oldest view in use.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	floor := p.published
	for seq := range p.held {
		floor = min(floor, seq)
	}
	return floor
}

// probeSequence returns the catalog sequence every upload dedup probe of the
// controller reads at or past, from now on. Zero means unknown.
func (s *syncController) probeSequence() uint64 {
	return s.probes.floor()
}
