//go:build !js

package refrepair

import (
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/world/refwalk"
)

// Result counts what one ref repair found and wrote.
type Result struct {
	// Spaces is the number of Spaces walked.
	Spaces int
	// LegacySpansReleased counts obsolete roots released, or planned on a dry run.
	LegacySpansReleased uint64
	// Blocks is the number of distinct blocks walked.
	Blocks uint64
	// Absent is the number of referenced blocks no read resolves.
	Absent uint64
	// LacksListing reports that the run requested a lacks listing.
	LacksListing bool
	// LacksListed counts distinct refs written to the lacks listing.
	LacksListed uint64
	// PeerRead is the number of walked blocks the volume lacks that the
	// peer read resolved, whose lists the rebuild writes without bytes.
	PeerRead uint64
	// PeerListing reports that the run requested a peer listing.
	PeerListing bool
	// PeerListed counts distinct refs served by the peer and listed.
	PeerListed uint64
	// PayloadBlobs is the number of payload roots read as blobs, which the
	// walker typed by a guess it could confirm.
	PayloadBlobs uint64
	// NotBlob is the number of payload roots the guess could not confirm as
	// blobs, so the walk verified nothing for them.
	NotBlob uint64
	// NotBlobSample holds up to refRepairSample of them.
	NotBlobSample []*block.BlockRef
	// Undecodable is the number of blocks that failed to decode as their type.
	// A block whose type holds no refs is only checked for presence.
	Undecodable uint64
	// Lacking is the number of walked blocks stored without a child list.
	Lacking uint64
	// Edges is the number of children those lists reference.
	Edges uint64
	// Rebuild is what the list rebuild verified and wrote, or on a dry run
	// would write, empty on a volume whose old generation had left Open.
	Rebuild block_gc.ListRebuildResult
	// Front counts the blocks the rebuild's front holds by why the walk
	// verified nothing for them, as measureFront describes.
	Front map[string]Front
	// FrontListed reports that the run finished writing a front listing.
	FrontListed bool
	// Roots is the number of named roots and RootListed the number of
	// listed blocks they reach, both set only when the run asked for the
	// front's roots, which Rooted reports.
	Roots int
	// RootListed is the number of listed blocks the named roots reach.
	RootListed uint64
	// Rooted reports that the run walked the stored lists from the named roots.
	Rooted bool
	// Verified reports that the volume's old generation had left Open before
	// the run, so it rebuilt nothing.
	Verified bool
	// Untyped counts the refs whose type the walk cannot identify, by reason,
	// with a sample of each. Their edges are recorded, but the blocks below
	// them are not walked, so their lists stay unverified until their type is
	// known.
	Untyped map[string]refwalk.Untyped
	// PluginStores counts object-store keys by plugin-volume/<instance>/<plugin>/ prefix.
	// The prefix groups stores whose boundaries are not encoded in their keys.
	PluginStores map[string]uint64
	// Untracked counts the stored blocks without a child list.
	Untracked uint64
	// UntrackedBytes is the total stored bytes of those blocks.
	UntrackedBytes uint64
	// UntrackedSample holds up to refRepairSample of them in key order.
	UntrackedSample []StoredBlock
	// Scan counts what a walk that scans found.
	Scan ScanResult
}
