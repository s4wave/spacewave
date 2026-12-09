package s4db

import (
	"encoding/binary"

	"github.com/pkg/errors"
)

// manifest is one version of the file's structure: its runs and its chunk
// table, with the key count and the open value chunks. The writer derives the
// next version from the previous one and a record. Every process derives the
// same versions from the same records.
type manifest struct {
	// version increases with each record that changes the structure.
	version uint64
	// runs holds every run in lookupOrder: level 0 newest first, then each
	// lower level in key order. Clones share it, so a change replaces the
	// slice rather than writing into it.
	runs []runMeta
	// levels caches runs split into one contiguous slice per non-empty level
	// so lookupRuns and runLayers avoid repeating sort.Search on every lookup.
	// Rebuilt whenever runs changes; clones share it alongside runs.
	levels [][]runMeta
	// table is the chunk table.
	table *chunkTable
	// mchunks are the chunks holding this version's encoding, which the
	// next version makes pending. Clones share mchunks, as runs.
	mchunks []uint64
	// count is the number of keys.
	count int64
	// hot and cold are the open value chunks, zero before the first value.
	hot, cold uint64
}

// newManifest returns the manifest of an empty file: the header chunk and
// nothing else.
func newManifest() *manifest {
	return &manifest{version: 1, table: newChunkTable()}
}

// clone returns a copy the caller may change. It shares the run list and
// the table's pages, so it copies nothing that grows with the file.
func (m *manifest) clone() *manifest {
	c := *m
	c.table = m.table.clone()
	return &c
}

// encode returns the manifest as one checksummed record.
func (m *manifest) encode() []byte {
	// Write the fields.
	b := make([]byte, 0, 64+len(m.runs)*64+int(m.table.end())*chunkEntrySize) // #nosec G115 -- a chunk count.
	b = binary.AppendUvarint(b, m.version)
	b = binary.AppendVarint(b, m.count)
	b = binary.AppendUvarint(b, m.hot)
	b = binary.AppendUvarint(b, m.cold)
	b = appendRunList(b, m.runs)
	b = m.table.encode(b)

	// Seal the record.
	return binary.LittleEndian.AppendUint32(b, checksum(b))
}

// decodeManifest reads a manifest record.
func decodeManifest(b []byte) (*manifest, error) {
	// Check the checksum.
	if len(b) < 4 || checksum(b[:len(b)-4]) != binary.LittleEndian.Uint32(b[len(b)-4:]) {
		return nil, errors.Wrap(ErrCorrupt, "manifest checksum mismatch")
	}

	// Decode the fields.
	d := decoder{b: b[:len(b)-4]}
	m := &manifest{version: d.uvarint(), count: d.varint(), hot: d.uvarint(), cold: d.uvarint()}
	m.runs = d.runList()
	m.indexLevels()
	m.table = decodeChunkTable(&d)

	// Refuse a truncated record.
	if d.err != nil {
		return nil, errors.Wrap(ErrCorrupt, "manifest truncated")
	}

	// Find the chunks holding this encoding.
	for c, e := range m.table.all() {
		if e.kind == chunkManifest {
			m.mchunks = append(m.mchunks, c)
		}
	}
	return m, nil
}

// indexLevels splits m.runs into one contiguous slice per non-empty level.
func (m *manifest) indexLevels() {
	m.levels = splitRunLevels(m.runs)
}

// levelSlices returns m.runs split by contiguous level, using the cached
// partition unless a caller modified m.runs directly.
func (m *manifest) levelSlices() [][]runMeta {
	if len(m.runs) == 0 {
		return nil
	}
	if len(m.levels) != 0 {
		return m.levels
	}
	return splitRunLevels(m.runs)
}

// splitRunLevels groups runs (already ordered by level) into one slice per
// contiguous level.
func splitRunLevels(runs []runMeta) [][]runMeta {
	// Walk runs once and cut at each level change.
	if len(runs) == 0 {
		return nil
	}
	out := make([][]runMeta, 0, 8)
	for start := 0; start < len(runs); {
		lvl := runs[start].level
		end := start + 1
		for end < len(runs) && runs[end].level == lvl {
			end++
		}
		out = append(out, runs[start:end])
		start = end
	}
	return out
}
