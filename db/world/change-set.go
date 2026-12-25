package world

import (
	"maps"
	"slices"
)

// ChangeSet describes the World changes between two sequence numbers.
type ChangeSet struct {
	// Unknown means the changes could not be determined.
	// Every ReadSet is touched by an unknown ChangeSet.
	Unknown bool
	// Cause names the path that could not determine the changes. It is set
	// exactly when Unknown is.
	Cause UnknownCause
	// Keys are the object keys that were set, deleted, renamed, or revised.
	// A rename lists both the old and the new key. A revision that only
	// follows a set or deleted quad referencing the object is reported
	// through Quads alone.
	Keys []string
	// Quads are the graph quads that were set or deleted, each field spelled
	// as the graph stores it.
	Quads []GraphQuad
}

// UnknownCause names the path that made a ChangeSet unknown. Every path that
// cannot say what changed names its own cause, so a consumer that counts or
// logs unknown changes can tell them apart.
type UnknownCause string

const (
	// UnknownBulkChange is one transaction that touched more keys and quads
	// than the change log records.
	UnknownBulkChange UnknownCause = "bulk-change"
	// UnknownUnspellableQuad is one transaction that touched a quad the
	// change log cannot spell as the graph stores it.
	UnknownUnspellableQuad UnknownCause = "unspellable-quad"
	// UnknownMergeLimit is a union of several revisions' changes that lists
	// more keys and quads than its bound, built by a consumer outside the
	// World's own change watch, such as a view cache that fell behind.
	UnknownMergeLimit UnknownCause = "merge-limit"
	// UnknownWatcherLag is a watcher of the World's change watch whose
	// untaken changes grew past the watch's bound before it took them.
	UnknownWatcherLag UnknownCause = "watcher-lag"
	// UnknownWatchBehind is a change watch that fell more revisions behind
	// than its ring of published heads holds.
	UnknownWatchBehind UnknownCause = "watch-behind"
	// UnknownNoticeGap is a published head missing from the watch's ring, or
	// one whose predecessor is not the head before it.
	UnknownNoticeGap UnknownCause = "notice-gap"
	// UnknownNoSummary is a head installed without a record of its changes,
	// such as one an Authority reported or SetRootRef installed, for which
	// no pending commit's record matched.
	UnknownNoSummary UnknownCause = "no-summary"
	// UnknownCatchUpGap is a watcher starting at a revision the watch's ring
	// no longer holds.
	UnknownCatchUpGap UnknownCause = "catch-up-gap"
	// UnknownReplacedWorld is an engine replaced by a World with a lower
	// revision.
	UnknownReplacedWorld UnknownCause = "replaced-world"
	// UnknownNoFeed is a World without a change feed, which reports each
	// revision as unknown.
	UnknownNoFeed UnknownCause = "no-feed"
	// UnknownTreeCompare is a comparison of two World roots that failed or
	// listed more than its bound.
	UnknownTreeCompare UnknownCause = "tree-compare"
	// UnknownRemote is an unknown change a remote World reported, whose cause
	// the wire does not carry.
	UnknownRemote UnknownCause = "remote"
)

// NewUnknownChangeSet returns a ChangeSet whose changes are unknown for cause.
func NewUnknownChangeSet(cause UnknownCause) *ChangeSet {
	return &ChangeSet{Unknown: true, Cause: cause}
}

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

// MergeChangeSets returns the union of two ChangeSets without modifying
// either, sharing b when a is nil. The union is unknown when either is, with
// the first unknown one's cause, or when it lists more than maxEntries keys
// and quads, with the caller's overflow cause. A caller folding a run of
// ChangeSets uses a ChangeMerger.
func MergeChangeSets(a, b *ChangeSet, maxEntries int, overflow UnknownCause) *ChangeSet {
	m := NewChangeMerger(maxEntries, overflow)
	m.Add(a)
	m.Add(b)
	return m.Changes()
}
