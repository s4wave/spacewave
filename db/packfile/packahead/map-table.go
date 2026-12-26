package packahead

import (
	"sync"

	"github.com/s4wave/spacewave/db/packfile/packahead/packtable"
)

// mapRead marks a value read since its write in the size of a mapLocation.
const mapRead = 1 << 31

// mapLocation is a packtable.Location in 12 bytes, as the map kept it before
// packtable.Table, so selecting the map restores its memory too.
type mapLocation struct {
	// pack is the pack's number.
	pack uint32
	// off is the value's offset.
	off uint32
	// size is the value's size, below the mapRead bit.
	size uint32
}

// newMapLocation returns loc as the map keeps it.
func newMapLocation(loc packtable.Location) mapLocation {
	m := mapLocation{pack: loc.Pack, off: loc.Offset, size: loc.Size}
	if loc.Read {
		m.size |= mapRead
	}
	return m
}

// location returns the location m keeps.
func (m mapLocation) location() packtable.Location {
	return packtable.Location{Pack: m.pack, Offset: m.off, Size: m.size &^ mapRead, Read: m.size&mapRead != 0}
}

// mapTable locates values with a Go map. TableEnv selects it.
type mapTable struct {
	// mtx serializes Load calls.
	mtx sync.Mutex
	// locations holds each value's location by key.
	locations map[packtable.Key]mapLocation
}

// Get returns the location of k's value, and whether the table has one.
func (t *mapTable) Get(k packtable.Key) (packtable.Location, bool) {
	loc, ok := t.locations[k]
	return loc.location(), ok
}

// Put locates k's value at loc, replacing any earlier location.
func (t *mapTable) Put(k packtable.Key, loc packtable.Location) {
	t.locations[k] = newMapLocation(loc)
}

// Delete forgets k's value and reports whether the table located it.
func (t *mapTable) Delete(k packtable.Key) bool {
	_, ok := t.locations[k]
	delete(t.locations, k)
	return ok
}

// Len returns how many values the table locates.
func (t *mapTable) Len() int {
	return len(t.locations)
}

// Load locates every entry. Where the table already locates a key, the higher
// pack stays.
func (t *mapTable) Load(entries []packtable.Entry) {
	t.mtx.Lock()
	defer t.mtx.Unlock()
	for _, e := range entries {
		if loc, ok := t.locations[e.Key]; !ok || loc.pack <= e.Location.Pack {
			t.locations[e.Key] = newMapLocation(e.Location)
		}
	}
}

// _ is a type assertion
var _ locationTable = (*mapTable)(nil)
