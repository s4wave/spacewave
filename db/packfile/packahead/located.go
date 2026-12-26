package packahead

import (
	"slices"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile/packahead/packtable"
)

// tailOf returns the table key of key, which has at least
// block.BlockDigestTailLen bytes.
func tailOf(key []byte) packtable.Key {
	return packtable.Key(key[len(key)-block.BlockDigestTailLen:])
}

// at returns the location of the size bytes at off in p.
func (p *pack) at(off, size int64) packtable.Location {
	return packtable.Location{Pack: p.slot, Offset: uint32(off), Size: uint32(size)} //nolint:gosec // Open bounds a pack to packtable.MaxPackBytes.
}

// holdsSynced implements I1: admit only locations synced at lookup. A failed
// pack must verify its batches before its bytes are eligible again.
// The caller holds the log lock.
func (p *pack) holdsSynced(loc packtable.Location) bool {
	return p.state == packFinal || (p.err == nil && loc.End() <= p.synced)
}

// appendEntries appends the table entries of p's index to entries.
func (p *pack) appendEntries(entries []packtable.Entry, index []*kvfile.IndexEntry) ([]packtable.Entry, error) {
	entries = slices.Grow(entries, len(index))
	for _, e := range index {
		// Reject a value the table's fields cannot address.
		off, size := e.GetOffset(), e.GetSize()
		if off >= packtable.MaxPackBytes || size >= packtable.MaxPackBytes {
			return nil, errors.Errorf("pack %s holds %d bytes at %d, past the table's bound of %d", seqText(p.seq), size, off, packtable.MaxPackBytes)
		}
		entries = append(entries, packtable.Entry{Key: tailOf(e.GetKey()), Location: p.at(int64(off), int64(size))})
	}
	return entries, nil
}
