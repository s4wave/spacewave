package world

import "slices"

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

// MergeChangeSets returns the union of two ChangeSets without modifying
// either, sharing b when a is nil. The union is unknown when either is, with
// the first unknown one's cause, or when it lists more than maxEntries keys
// and quads, with the caller's overflow cause.
func MergeChangeSets(a, b *ChangeSet, maxEntries int, overflow UnknownCause) *ChangeSet {
	// Share a lone ChangeSet and keep unknown sets unknown.
	if a == nil {
		return b
	}
	if a.Unknown {
		return a
	}
	if b.Unknown {
		return b
	}

	// Join the keys without duplicates, and the quads.
	keys := slices.Concat(a.Keys, b.Keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	quads := slices.Concat(a.Quads, b.Quads)
	if len(keys)+len(quads) > maxEntries {
		return NewUnknownChangeSet(overflow)
	}
	return &ChangeSet{Keys: keys, Quads: quads}
}
