package peersync

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
)

// errNotRunning is returned when no generation is current.
var errNotRunning = errors.New("P2P sync is not running")

// RetainPeer keeps a link to remote until DropPeer, on this generation and each
// later one. It returns an error when P2P sync does not run, and the next
// generation makes the link.
func (s *Sync) RetainPeer(ctx context.Context, remote peer.ID) error {
	// Record the demand, for later generations too.
	if remote == "" {
		return errors.New("remote P2P peer ID is required")
	}
	var g *Generation
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.demand.retain(remote)
		g = s.cur
		broadcast()
	})
	if g == nil {
		return errNotRunning
	}
	return s.link(ctx, g, remote)
}

// DropPeer undoes RetainPeer. The link stays while a Space or the account holds
// the peer.
func (s *Sync) DropPeer(remote peer.ID) {
	var refs []directive.Reference
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.demand.drop(remote)
		refs = s.takeUnwantedLocked([]peer.ID{remote})
		broadcast()
	})
	releaseRefs(refs)
}

// HoldObjectPeers makes peers the ones the Space soID keeps links to, until it
// leaves the object list. It fails as RetainPeer does.
func (s *Sync) HoldObjectPeers(ctx context.Context, soID string, peers []peer.ID) error {
	return s.hold(ctx, holder(soID), peers)
}

// HoldAccountPeers makes peers the ones the account itself keeps links to. It
// fails as RetainPeer does.
func (s *Sync) HoldAccountPeers(ctx context.Context, peers []peer.ID) error {
	return s.hold(ctx, "", peers)
}

// Peers returns every peer the account wants a link to.
func (s *Sync) Peers() []peer.ID {
	var peers []peer.ID
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		peers = s.demand.peers()
	})
	return peers
}

// hold makes peers the ones h wants links to.
func (s *Sync) hold(ctx context.Context, h holder, peers []peer.ID) error {
	// Record the demand and release the links nobody wants any more.
	var g *Generation
	var refs []directive.Reference
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		refs = s.takeUnwantedLocked(s.demand.hold(h, peers))
		g = s.cur
		broadcast()
	})
	releaseRefs(refs)
	if g == nil {
		return errNotRunning
	}

	// Link the new ones.
	for _, remote := range peers {
		if err := s.link(ctx, g, remote); err != nil {
			return err
		}
	}
	return nil
}

// dropMissingHolders drops the demand of each Space that left list. Its hosting
// stopped with its sync, so nothing else would.
func (s *Sync) dropMissingHolders(list *sobject.SharedObjectList) {
	listed := listedIDs(list)
	var refs []directive.Reference
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if dropped := s.demand.dropMissing(listed); len(dropped) != 0 {
			refs = s.takeUnwantedLocked(dropped)
			broadcast()
		}
	})
	releaseRefs(refs)
}

// linkWanted links g to every wanted peer.
func (s *Sync) linkWanted(ctx context.Context, g *Generation) error {
	for _, remote := range s.Peers() {
		if err := s.link(ctx, g, remote); err != nil {
			return err
		}
	}
	return nil
}

// link adds a link to remote to g, if g lacks one that is wanted. A generation
// that has not started yet links it when it starts.
func (s *Sync) link(ctx context.Context, g *Generation, remote peer.ID) error {
	// Skip a link g needs no longer or already has.
	var b bus.Bus
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.lacksLinkLocked(g, remote) {
			b = g.bus
		}
	})
	if b == nil {
		return nil
	}

	// Ask for the link outside the lock. The handler references its value, since
	// the bus closes a link nobody references after its hold time.
	handler := directive.NewTypedCallbackHandler[link.MountedLink](
		func(directive.TypedAttachedValue[link.MountedLink]) {},
		nil,
		nil,
		nil,
	)
	_, ref, err := b.AddDirective(ctx, link.NewEstablishLinkWithPeer(g.PeerID(), remote), handler)
	if err != nil {
		return err
	}

	// Keep it only if it is still wanted, since the demand may have ended
	// meanwhile.
	var kept bool
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if kept = s.lacksLinkLocked(g, remote); kept {
			g.links[remote] = ref
			broadcast()
		}
	})
	if !kept {
		ref.Release()
	}
	return nil
}

// lacksLinkLocked reports whether g needs a link to remote it does not have.
// The caller holds bcast.
func (s *Sync) lacksLinkLocked(g *Generation, remote peer.ID) bool {
	return g.phase.live() && g.links[remote] == nil && s.demand.wants(remote) && remote != g.PeerID()
}

// takeUnwantedLocked removes the current links to those of ids nobody wants and
// returns them to release outside the lock. The caller holds bcast.
func (s *Sync) takeUnwantedLocked(ids []peer.ID) []directive.Reference {
	var refs []directive.Reference
	for _, id := range ids {
		if s.cur == nil || s.demand.wants(id) || s.cur.links[id] == nil {
			continue
		}
		refs = append(refs, s.cur.links[id])
		delete(s.cur.links, id)
	}
	return refs
}

// releaseRefs releases refs.
func releaseRefs(refs []directive.Reference) {
	for _, ref := range refs {
		ref.Release()
	}
}

// listedIDs returns the object IDs in list.
func listedIDs(list *sobject.SharedObjectList) map[string]struct{} {
	ids := make(map[string]struct{}, len(list.GetSharedObjects()))
	for _, entry := range list.GetSharedObjects() {
		ids[entry.GetRef().GetProviderResourceRef().GetId()] = struct{}{}
	}
	return ids
}
