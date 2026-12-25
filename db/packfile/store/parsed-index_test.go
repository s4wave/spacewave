package store

import (
	"bytes"
	"cmp"
	"math"
	"slices"
	"sort"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
)

// parsedEntryBytes is the approximate size of one parsed index entry: the
// entry, its key and the two pointers that order it.
const parsedEntryBytes = 128

// parsedIndex is the reference that tests compare tailIndex with: a blockIndex
// over parsed kvfile entries, one slice sorted by key and one by payload
// offset, with pointers to the same entries.
type parsedIndex struct {
	byOff []*kvfile.IndexEntry
	byKey []*kvfile.IndexEntry
}

// newParsedIndex orders entries, which are in key order, by key and by offset.
func newParsedIndex(entries []*kvfile.IndexEntry) *parsedIndex {
	byOff := slices.Clone(entries)
	slices.SortFunc(byOff, func(a, b *kvfile.IndexEntry) int {
		return cmp.Compare(a.GetOffset(), b.GetOffset())
	})
	byKey := slices.Clone(entries)
	slices.SortFunc(byKey, func(a, b *kvfile.IndexEntry) int {
		return bytes.Compare(a.GetKey(), b.GetKey())
	})
	return &parsedIndex{byOff: byOff, byKey: byKey}
}

// cost implements blockIndex.
func (p *parsedIndex) cost() int64 {
	return int64(len(p.byKey)) * parsedEntryBytes
}

// len implements blockIndex.
func (p *parsedIndex) len() int {
	return len(p.byKey)
}

// find implements blockIndex.
func (p *parsedIndex) find(key []byte) (blockExtent, bool) {
	i := sort.Search(len(p.byKey), func(i int) bool {
		return bytes.Compare(p.byKey[i].GetKey(), key) >= 0
	})
	if i < len(p.byKey) && bytes.Equal(p.byKey[i].GetKey(), key) {
		return entryExtent(p.byKey[i]), true
	}
	return blockExtent{}, false
}

// seekEnd implements blockIndex.
func (p *parsedIndex) seekEnd(start int64) int {
	return sort.Search(len(p.byOff), func(i int) bool {
		return entryExtent(p.byOff[i]).end > start
	})
}

// seekOffset implements blockIndex.
func (p *parsedIndex) seekOffset(off int64) int {
	return sort.Search(len(p.byOff), func(i int) bool {
		return entryExtent(p.byOff[i]).off >= off
	})
}

// atOffset implements blockIndex.
func (p *parsedIndex) atOffset(pos int) ([]byte, blockExtent) {
	return p.byOff[pos].GetKey(), entryExtent(p.byOff[pos])
}

// entryExtent returns the packfile byte interval of a validated index entry.
func entryExtent(entry *kvfile.IndexEntry) blockExtent {
	off := int64(entry.GetOffset())                                 //nolint:gosec // validateIndexEntries bounds offsets by the int64 pack size.
	return blockExtent{off: off, end: off + int64(entry.GetSize())} //nolint:gosec // validated entries have non-overflowing extents within the int64 pack size.
}

// parseIndexTail validates the tail against the manifest size and block count
// and returns its entries in key order.
func (e *PackReader) parseIndexTail(tail []byte) ([]*kvfile.IndexEntry, error) {
	// Reject a negative pack size before parsing cached index bytes.
	if e.size < 0 {
		return nil, errors.Errorf("negative pack size %d", e.size)
	}

	// Build the index reader and require the manifest entry count.
	reader, err := kvfile.BuildReaderWithIndexTail(tail, uint64(e.size))
	if err != nil {
		return nil, errors.Wrap(err, "build kvfile reader from index tail")
	}
	if reader.Size() != e.blockCount {
		return nil, errors.Errorf("index entry count %d != manifest block count %d", reader.Size(), e.blockCount)
	}

	// Ensure the index entry count fits the in-memory slice length.
	count := reader.Size()
	if count > uint64(math.MaxInt) {
		return nil, errors.Errorf("index entry count %d overflows int", count)
	}

	// Copy index entries out of the validated tail reader.
	entries := make([]*kvfile.IndexEntry, 0, count)
	err = reader.ScanPrefixEntries(nil, func(ie *kvfile.IndexEntry, _ int) error {
		entries = append(entries, ie.CloneVT())
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "scan index entries")
	}

	// Validate block keys and payload extents against the index-tail boundary.
	tailStart := uint64(e.size) - uint64(len(tail))
	if err := validateIndexEntries(entries, tailStart, e.blockCount); err != nil {
		return nil, err
	}
	return entries, nil
}

// validateIndexEntries checks key order, block references, and payload extents.
func validateIndexEntries(entries []*kvfile.IndexEntry, tailStart uint64, blockCount uint64) error {
	// Require one index entry for each block declared in the manifest.
	if uint64(len(entries)) != blockCount {
		return errors.Errorf("index entry count %d != manifest block count %d", len(entries), blockCount)
	}

	// Validate every index key and block payload extent.
	chk := newIndexChecker(tailStart, blockCount)
	for i, entry := range entries {
		// Require an index record.
		if entry == nil {
			return errors.Errorf("nil index entry at %d", i)
		}
		if err := chk.check(i, entry.GetKey(), entry.GetOffset(), entry.GetSize()); err != nil {
			return err
		}
	}
	return nil
}

// _ is a type assertion
var _ blockIndex = (*parsedIndex)(nil)
