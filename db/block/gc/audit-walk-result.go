package block_gc

import (
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// WalkResult is what a streaming audit walk found.
type WalkResult struct {
	// Counts is what the whole run counted, across restarts.
	Counts *WalkCounts
	// Adoption is the Volume's adoption when the walk ended. Outside Adopted
	// its counts are not in force, and every listed block is Declined.
	Adoption Adoption
	// Started is when the run began.
	Started time.Time
	// Resumes counts the times a process took up the run from scratch.
	Resumes uint32
	// Restarted reports that this process found the run in scratch older
	// than a day, or in a progress record it cannot read, and began it again.
	Restarted bool
	// LongestView is this process's longest view of the Volume in each
	// phase.
	LongestView map[WalkPhase]time.Duration
	// UndercountSample lists up to sampleSize of the undercounted blocks
	// this process found.
	UndercountSample []*block.BlockRef
	// UnconfirmedSample lists up to sampleSize of the unconfirmed
	// candidates this process found.
	UnconfirmedSample []UnconfirmedHole
	// ListedAbsentSample lists up to sampleSize of the listed blocks
	// without bytes this process found.
	ListedAbsentSample []*block.BlockRef
	// BlocksRead counts the stored blocks this process read and verified
	// under WalkOptions.ReadBytes.
	BlocksRead uint64
	// BytesRead counts the bytes of the blocks BlocksRead counts.
	BytesRead uint64
	// Unreadable counts the stored blocks this process could not read or
	// whose bytes did not match their ref under WalkOptions.ReadBytes.
	Unreadable uint64
	// UnreadableSample lists up to sampleSize of them.
	UnreadableSample []*block.BlockRef
	// Behind is set when the walk ended with ErrWalkBehind. Counts then hold
	// what the run completed before the slice that stayed behind.
	Behind *WalkBehind
}
