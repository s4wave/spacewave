//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"slices"
	"sync"

	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// MountResolver opens the roots and mounts of the sandboxes one Forge Worker
// runs for its Space, whether a kept Sandbox object or a Forge task starts them.
type MountResolver struct {
	// le logs each opened release.
	le *logrus.Entry
	// ws is the Space's World.
	ws world.WorldState
	// peerID is the Worker's peer, which authors the writes of writable mounts.
	peerID peer.ID
	// cacheRoot is the host directory holding this Worker's cache mounts, or
	// empty to refuse them. It is set before the first resolution.
	cacheRoot string

	// mtx guards spaceID and imageSigners.
	mtx sync.Mutex
	// spaceID is the Space shared object ID owning this Worker.
	spaceID string
	// imageSigners are the peers whose signed releases this Device runs for the
	// Space.
	imageSigners []peer.ID
}

// NewMountResolver constructs a resolver over the World ws. It refuses cache
// mounts and releases until SetSpaceID, SetCacheRoot and SetImageSigners allow
// them.
func NewMountResolver(le *logrus.Entry, ws world.WorldState, peerID peer.ID) *MountResolver {
	return &MountResolver{le: le, ws: ws, peerID: peerID}
}

// SetSpaceID sets the Space shared object ID that owns the Worker.
func (r *MountResolver) SetSpaceID(spaceID string) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.spaceID = spaceID
}

// currentSpaceID returns the bound Space shared object ID.
func (r *MountResolver) currentSpaceID() string {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.spaceID
}

// SetImageSigners replaces the peers whose signed releases may be a sandbox's
// root. They come from this Device's own policy, never from the Space, whose
// writers could name themselves. A running sandbox keeps the root it opened.
func (r *MountResolver) SetImageSigners(signers []peer.ID) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.imageSigners = slices.Clone(signers)
}

// currentImageSigners returns the approved signers. The caller must not change
// the slice.
func (r *MountResolver) currentImageSigners() []peer.ID {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	return r.imageSigners
}

// _ is a type assertion.
var _ forge_sandbox.MountResolver = (*MountResolver)(nil)
