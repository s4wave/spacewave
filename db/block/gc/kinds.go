package block_gc

import "bytes"

// kindStatus classifies each liveness record kind byte so live and retired
// bytes live in one table and a duplicate byte fails to compile.
type kindStatus uint8

const (
	// kindStatusUnused marks a byte not assigned to any liveness record kind.
	kindStatusUnused kindStatus = iota
	// kindStatusLive marks a byte actively read or written by the current format.
	kindStatusLive
	// kindStatusRetiredGraph marks a byte written by the format 3-6 reference
	// graph and deleted by the background obsolete-kind sweep.
	kindStatusRetiredGraph
	// kindStatusRetiredFormat9 marks a byte written by store format 9 or older
	// that format 10 retired and deletes in the background.
	kindStatusRetiredFormat9
	// kindStatusRetiredFormat10 marks a byte written by store format 10 that
	// format 11 retired.
	kindStatusRetiredFormat10
)

// kindTable is the single registry of every live and retired liveness kind
// byte. Go rejects duplicate indices in an array literal at compile time, so a
// new kind given a live or retired byte cannot compile.
var kindTable = [256]kindStatus{
	// Live kinds (format 12).
	kindChildren:      kindStatusLive,
	kindCount:         kindStatusLive,
	kindRoot:          kindStatusLive,
	kindUpLog:         kindStatusLive,
	kindDownLog:       kindStatusLive,
	kindQueue:         kindStatusLive,
	kindProof:         kindStatusLive,
	kindState:         kindStatusLive,
	kindLogHeads:      kindStatusLive,
	kindLease:         kindStatusLive,
	kindLeaseRoot:     kindStatusLive,
	kindHole:          kindStatusLive,
	kindParked:        kindStatusLive,
	kindReleased:      kindStatusLive,
	kindFront:         kindStatusLive,
	kindUnmarked:      kindStatusLive,
	kindUnmarkedCount: kindStatusLive,
	kindAdoptBorn:     kindStatusLive,
	kindAdoptRoot:     kindStatusLive,
	kindReleasePage:   kindStatusLive,
	kindRevivePage:    kindStatusLive,
	kindRewritten:     kindStatusLive,
	kindPopMark:       kindStatusLive,
	kindAddRev:        kindStatusLive,
	kindHolesClear:    kindStatusLive,
	kindOrphansClear:  kindStatusLive,

	// Live kinds (format 13, written only on stamped stores).
	kindHeld:      kindStatusLive,
	kindPending:   kindStatusLive,
	kindForeign:   kindStatusLive,
	kindPeer:      kindStatusLive,
	kindHoleNamer: kindStatusLive,

	// Retired by the format 3-6 reference graph (including format9PopMark 'p').
	'a':            kindStatusRetiredGraph,
	'f':            kindStatusRetiredGraph,
	'g':            kindStatusRetiredGraph,
	'h':            kindStatusRetiredGraph,
	'i':            kindStatusRetiredGraph,
	'l':            kindStatusRetiredGraph,
	'm':            kindStatusRetiredGraph,
	'n':            kindStatusRetiredGraph,
	format9PopMark: kindStatusRetiredGraph,
	'r':            kindStatusRetiredGraph,
	's':            kindStatusRetiredGraph,
	'w':            kindStatusRetiredGraph,
	'y':            kindStatusRetiredGraph,

	// Retired by store format 10 from format 9 and older.
	'J': kindStatusRetiredFormat9,
	'C': kindStatusRetiredFormat9,
	'F': kindStatusRetiredFormat9,
	'L': kindStatusRetiredFormat9,
	'N': kindStatusRetiredFormat9,
	'M': kindStatusRetiredFormat9,
	'U': kindStatusRetiredFormat9,
	'V': kindStatusRetiredFormat9,
	'W': kindStatusRetiredFormat9,
	'K': kindStatusRetiredFormat9,
	'Z': kindStatusRetiredFormat9,

	// Retired by store format 11 from format 10.
	format10Lease: kindStatusRetiredFormat10,
}

// kindsWithState returns every byte in kindTable whose entry equals want, in
// ascending byte order.
func kindsWithState(want kindStatus) []byte {
	var out []byte
	for b, st := range kindTable {
		if st == want {
			out = append(out, byte(b))
		}
	}
	return out
}

// LiveKinds are the record kinds the current store format reads or writes,
// derived from kindTable. No obsolete-kind sweep may delete any byte in this
// set.
var LiveKinds = kindsWithState(kindStatusLive)

// LegacyGraphKinds are the record kinds of the format 3-6 reference graph
// under the liveness prefix that format 7 and later do not read, derived from
// kindTable.
var LegacyGraphKinds = kindsWithState(kindStatusRetiredGraph)

// Format9Kinds are the record kinds store format 9 or older wrote that format
// 10 neither writes nor reads, derived from kindTable.
var Format9Kinds = kindsWithState(kindStatusRetiredFormat9)

// DroppedListKinds are the record kinds a Volume that dropped its child lists
// may delete while it runs: the child lists, the counts, the free queue and the
// up and down logs. Only a collector or an adoption reads them to decide a
// block's life, and MarkListsDropped turns both off for good, so no reader of
// a dropped Volume ends a block's life from them. A missing list there means
// only that the block's refs are unknown. MarkListsDropped leaves the Volume
// unadopted and Land writes none of the counts, queue or logs while it is, so
// on a Volume never adopted the sweep deletes only child lists. One adopted
// before the drop may also hold counts, queue entries and logs, which nothing
// reads while unadopted. A recount that clears ListsDropped must rebuild every
// list and reset every adoption record, as an adoption does, first.
var DroppedListKinds = []byte{kindChildren, kindCount, kindQueue, kindUpLog, kindDownLog}

// Format13OnlyKinds are the record kinds written only on format 13 stores,
// which a copy to format 12 omits.
var Format13OnlyKinds = []byte{kindHeld, kindPending, kindForeign, kindPeer, kindHoleNamer}

// DowngradeRecordValue rewrites a format 13 child list (listMarkHeld ->
// listMark) or recovered hole (holeRecovered -> plain hole) for a format 12
// copy. Other keys are returned unchanged.
func DowngradeRecordValue(livenessPrefix, key, value []byte) []byte {
	if !bytes.HasPrefix(key, livenessPrefix) || len(key) <= len(livenessPrefix) {
		return value
	}
	switch key[len(livenessPrefix)] {
	case kindChildren:
		if listHasHeldMark(value) {
			return markList(listKeys(value))
		}
	case kindHole:
		if bytes.Equal(value, holeRecovered) {
			return nil
		}
	}
	return value
}
