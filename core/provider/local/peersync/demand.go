package peersync

import (
	"maps"
	"slices"

	"github.com/s4wave/spacewave/net/peer"
)

// holder names who holds links to a set of peers: a Space by its object ID, or
// the account itself with an empty one.
type holder string

// demand records which peers the account wants links to, and for whom. It
// outlives each generation. Sync.bcast guards it.
type demand struct {
	// retained are the peers wanted until they are dropped by name.
	retained map[peer.ID]struct{}
	// held are the peers each holder wants.
	held map[holder]map[peer.ID]struct{}
	// wanted counts who wants each peer.
	wanted map[peer.ID]int
}

// newDemand returns a demand for no peers.
func newDemand() demand {
	return demand{
		retained: make(map[peer.ID]struct{}),
		held:     make(map[holder]map[peer.ID]struct{}),
		wanted:   make(map[peer.ID]int),
	}
}

// wants reports whether anybody wants a link to id.
func (d *demand) wants(id peer.ID) bool {
	return d.wanted[id] != 0
}

// peers returns every wanted peer.
func (d *demand) peers() []peer.ID {
	return slices.Collect(maps.Keys(d.wanted))
}

// retain wants a link to id until drop.
func (d *demand) retain(id peer.ID) {
	if _, ok := d.retained[id]; !ok {
		d.retained[id] = struct{}{}
		d.wanted[id]++
	}
}

// drop undoes retain.
func (d *demand) drop(id peer.ID) {
	if _, ok := d.retained[id]; ok {
		delete(d.retained, id)
		d.release(id)
	}
}

// hold makes ids the peers h wants and returns those it wanted before and no
// longer does.
func (d *demand) hold(h holder, ids []peer.ID) []peer.ID {
	// Add the new peers before dropping the old, so one in both stays wanted.
	next := make(map[peer.ID]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := next[id]; !ok {
			next[id] = struct{}{}
			d.wanted[id]++
		}
	}
	var dropped []peer.ID
	for id := range d.held[h] {
		d.release(id)
		if _, ok := next[id]; !ok {
			dropped = append(dropped, id)
		}
	}

	// Forget a holder that wants nothing.
	if len(next) == 0 {
		delete(d.held, h)
	} else {
		d.held[h] = next
	}
	return dropped
}

// dropMissing drops every non-empty holder absent from listed and returns the
// peers they wanted.
func (d *demand) dropMissing(listed map[string]struct{}) []peer.ID {
	var dropped []peer.ID
	for h := range d.held {
		if _, ok := listed[string(h)]; !ok && h != "" {
			dropped = append(dropped, d.hold(h, nil)...)
		}
	}
	return dropped
}

// release drops one want of id.
func (d *demand) release(id peer.ID) {
	if d.wanted[id]--; d.wanted[id] == 0 {
		delete(d.wanted, id)
	}
}
