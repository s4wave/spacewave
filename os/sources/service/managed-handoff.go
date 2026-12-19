package os_sources_service

import (
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/world"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// managedHandoff tracks one Space-scoped system-sources staging and handoff
// assembly run in memory with broadcast change notification and promotion guards.
type managedHandoff struct {
	// handoffID is the unique ULID identifying this handoff run.
	handoffID string
	// workspaceKey is the parent Space os/workspace object key.
	workspaceKey string
	// childSpace holds the mounted disposable child sub-Space handle.
	childSpace *IsolatedSourceSpace
	// promoteAllowed lists the pre-authorized parent Space promotion target keys.
	promoteAllowed map[string]struct{}

	// bcast guards mutable run state and notifies WatchHandoff subscribers.
	bcast broadcast.Broadcast
	// latest holds the most recent immutable HandoffSnapshot.
	latest *HandoffSnapshot
	// manifest holds the verified HandoffManifest once assembled.
	manifest *os_sources.HandoffManifest
	// fileOwners holds the sorted verified file ownership table once assembled.
	fileOwners []*FileOwnershipSummary
	// promoted records parent Space keys already promoted from this handoff.
	promoted map[string]struct{}
}

// snapshot returns a cloned copy of the latest HandoffSnapshot.
func (h *managedHandoff) snapshot() *HandoffSnapshot {
	var snap *HandoffSnapshot
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = h.latest.CloneVT()
	})
	return snap
}

// publish stores snap (plus optional manifest and fileOwners) and wakes all
// WatchHandoff subscribers atomically inside one HoldLock.
func (h *managedHandoff) publish(
	snap *HandoffSnapshot,
	manifest *os_sources.HandoffManifest,
	owners []*FileOwnershipSummary,
) {
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		h.latest = snap.CloneVT()
		if manifest != nil {
			h.manifest = manifest
		}
		if owners != nil {
			h.fileOwners = owners
		}
		broadcast()
	})
}

// recordPromoted marks targetKey as promoted and returns the sorted list of all
// promoted parent Space target keys.
func (h *managedHandoff) recordPromoted(targetKey string) []string {
	var out []string
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Record targetKey in the promoted set and rebuild the sorted slice.
		if h.promoted == nil {
			h.promoted = make(map[string]struct{})
		}
		h.promoted[targetKey] = struct{}{}
		out = make([]string, 0, len(h.promoted))
		for k := range h.promoted {
			out = append(out, k)
		}
		slices.Sort(out)

		// Update latest snapshot and notify WatchHandoff subscribers.
		if h.latest != nil {
			h.latest = h.latest.CloneVT()
			h.latest.PromotedTargets = slices.Clone(out)
		}
		broadcast()
	})
	return out
}

// manifestAndOwners returns the verified HandoffManifest and cloned file owners.
func (h *managedHandoff) manifestAndOwners() (*os_sources.HandoffManifest, []*FileOwnershipSummary) {
	var m *os_sources.HandoffManifest
	var owners []*FileOwnershipSummary
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		m = h.manifest
		owners = make([]*FileOwnershipSummary, 0, len(h.fileOwners))
		for _, fo := range h.fileOwners {
			owners = append(owners, fo.CloneVT())
		}
	})
	return m, owners
}

// childWorldState returns the mounted child Space WorldState under lock, or nil if released.
func (h *managedHandoff) childWorldState() world.WorldState {
	var ws world.WorldState
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if h.childSpace != nil {
			ws = h.childSpace.WorldState
		}
	})
	return ws
}

// releaseChildSpace detaches and releases the mounted disposable child Space
// handle at most once, keeping the terminal snapshot inspectable in memory.
func (h *managedHandoff) releaseChildSpace() {
	var rel func()
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if h.childSpace != nil {
			rel = h.childSpace.Release
			h.childSpace = nil
		}
	})
	if rel != nil {
		rel()
	}
}
