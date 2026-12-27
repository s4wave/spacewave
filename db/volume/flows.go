package volume

import (
	"slices"
	"strings"
)

// PutFlow counts the blocks one write path stored that the volume did not
// hold, its puts of blocks the volume held, the puts it refused, and the
// copied entries it dropped, since the volume opened.
type PutFlow struct {
	// Path identifies the write path, such as "fill".
	Path string
	// Blocks is the number of blocks the path stored.
	Blocks uint64
	// Bytes is their total length.
	Bytes uint64
	// Existing is the number of puts of blocks the volume held already.
	Existing uint64
	// Refused is the number of puts refused with block.ErrRefsUnknown for a
	// new block written without its references.
	Refused uint64
	// Dropped is the number of copied entries, whose references the writer
	// did not read from content, that a cache fill dropped rather than store
	// as the child list of a block the volume does not list.
	Dropped uint64
	// DroppedHoles is the number of copied entries a cache fill dropped that
	// put a hole the audit recorded, which only content refills.
	DroppedHoles uint64
}

// FlowReporter is implemented by a volume that counts the data it writes.
type FlowReporter interface {
	// GetFlows returns the data the volume wrote since it opened.
	GetFlows() *VolumeFlows
}

// FlowSnapshots returns the flows of every volume RegisterHealth registered
// that counts them, sorted by volume ID.
func FlowSnapshots() []*VolumeFlows {
	// Copy the registered reporters, so no snapshot runs under the lock.
	var reporters []FlowReporter
	for _, w := range healthSources.watchers() {
		if r, ok := w.(FlowReporter); ok {
			reporters = append(reporters, r)
		}
	}

	// Snapshot each reporter and sort the flows.
	out := make([]*VolumeFlows, 0, len(reporters))
	for _, r := range reporters {
		out = append(out, r.GetFlows())
	}
	slices.SortFunc(out, func(a, b *VolumeFlows) int {
		return strings.Compare(a.VolumeID, b.VolumeID)
	})
	return out
}
