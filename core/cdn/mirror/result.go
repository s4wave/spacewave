package cdn_mirror

import "github.com/s4wave/spacewave/core/sobject"

// Result describes a mirror.
type Result struct {
	// Blocks counts the blocks uploaded.
	Blocks int64
	// Bytes counts the uploaded blocks' bytes.
	Bytes int64
	// Packs counts the packs committed.
	Packs int
	// Checkpoint is the checkpoint posted, or nil when the Space's checkpoint
	// already referenced the tree.
	Checkpoint *sobject.SOCheckpointInner
}
