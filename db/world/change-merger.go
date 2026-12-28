package world

import (
	"maps"
	"slices"
)

// ChangeMerger accumulates the union of successive ChangeSets, at a cost of the
// ChangeSet added rather than of the union so far. Folding a run of small
// revisions thus costs one sort at its end instead of one per revision. It
// never modifies a ChangeSet it is given. The caller synchronizes access.
type ChangeMerger struct {
	// maxEntries bounds the keys and quads the union of two or more ChangeSets
	// lists.
	maxEntries int
	// overflow is the cause of a union past maxEntries.
	overflow UnknownCause
	// only is the union while a single ChangeSet, or an unknown one, decides
	// it, shared with the caller that added it. It is nil when none was added
	// and once two known ones were.
	only *ChangeSet
	// keys and quads hold the union of two or more known ChangeSets. keys is
	// nil until then.
	keys  map[string]struct{}
	quads []GraphQuad
}

// NewChangeMerger returns an empty ChangeMerger. The union becomes unknown,
// with the overflow cause, when adding a ChangeSet to it makes it list more than
// maxEntries keys and quads.
func NewChangeMerger(maxEntries int, overflow UnknownCause) ChangeMerger {
	return ChangeMerger{maxEntries: maxEntries, overflow: overflow}
}

// Empty reports whether no ChangeSet was added.
func (m *ChangeMerger) Empty() bool {
	return m.only == nil && m.keys == nil
}

// Unknown reports whether the union is unknown. Adding to it changes nothing.
func (m *ChangeMerger) Unknown() bool {
	return m.only != nil && m.only.Unknown
}

// Add joins changes to the union. The union is unknown once a ChangeSet is, with
// the first unknown one's cause. A nil ChangeSet adds nothing.
func (m *ChangeMerger) Add(changes *ChangeSet) {
	// Share a lone or an unknown ChangeSet, and keep an unknown union.
	if changes == nil || m.Unknown() {
		return
	}
	if changes.Unknown || m.Empty() {
		m.only, m.keys, m.quads = changes, nil, nil
		return
	}

	// Copy the first ChangeSet out before joining the second to it.
	if first := m.only; first != nil {
		m.keys = make(map[string]struct{}, len(first.Keys)+len(changes.Keys))
		m.only = nil
		m.join(first)
	}
	m.join(changes)
	if len(m.keys)+len(m.quads) > m.maxEntries {
		m.only, m.keys, m.quads = NewUnknownChangeSet(m.overflow), nil, nil
	}
}

// join adds the entries of a known ChangeSet to keys and quads.
func (m *ChangeMerger) join(changes *ChangeSet) {
	for _, key := range changes.Keys {
		m.keys[key] = struct{}{}
	}
	m.quads = append(m.quads, changes.Quads...)
}

// Changes returns the union, or nil when nothing was added. It returns a lone
// ChangeSet itself, and otherwise sorts the keys into a new one. A later Add
// leaves the returned ChangeSet as it is.
func (m *ChangeMerger) Changes() *ChangeSet {
	// Share a lone or an unknown ChangeSet.
	if m.keys == nil {
		return m.only
	}

	// List the joined keys in order.
	var keys []string
	if len(m.keys) != 0 {
		keys = slices.AppendSeq(make([]string, 0, len(m.keys)), maps.Keys(m.keys))
		slices.Sort(keys)
	}
	return &ChangeSet{Keys: keys, Quads: slices.Clip(m.quads)}
}
