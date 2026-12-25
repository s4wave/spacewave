package keyedview

import (
	"maps"
	"slices"

	"github.com/cespare/xxhash/v2"
)

// Builder builds the successive Views of one keyed view, digesting only the
// records that are not the same value as in the last build. A view read from
// decoded records it keeps, as most World views are, changes few of them per
// revision, so a large view's next version encodes only the changed records, and
// sorts its keys only when a key came or went.
// Records must be immutable once built, as shared results are.
type Builder struct {
	// records holds the last build's records by key.
	records map[string]Record
	// digests holds the last build's digests by key.
	digests map[string]uint64
	// keys holds the last build's keys in order.
	keys []string
}

// Build digests records of scope into a View, reusing the last build's digest
// of each record that is the same value. The records' dynamic types must be
// comparable, such as message pointers.
func (b *Builder) Build(scope string, records map[string]Record) (*View, error) {
	// Digest each record not built last time, noting whether each key was.
	sameKeys := len(records) == len(b.keys)
	view := &View{scope: scope, digests: make(map[string]uint64, len(records))}
	for key, record := range records {
		last, held := b.records[key]
		if held && last == record {
			view.digests[key] = b.digests[key]
			continue
		}
		sameKeys = sameKeys && held
		data, err := record.MarshalVT()
		if err != nil {
			return nil, err
		}
		view.digests[key] = xxhash.Sum64(data)
	}

	// Name the view in key order, keeping the order of an unchanged key set.
	if !sameKeys {
		b.keys = slices.Sorted(maps.Keys(view.digests))
	}
	b.records, b.digests = records, view.digests
	view.name(b.keys)
	return view, nil
}
