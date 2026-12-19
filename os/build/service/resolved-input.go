package os_build_service

import (
	"testing/fstest"

	"github.com/s4wave/spacewave/db/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
)

// ResolvedInput records one verified, pinned Space World source object ready
// for read-only materialization into an isolated disposable run sub-Space.
type ResolvedInput struct {
	// Name is the unique sandbox mount input identifier.
	Name string
	// SourceKey is the validated parent Space World object key.
	SourceKey string
	// Kind is sourceKindUnixFS, sourceKindGitRepo, sourceKindGitWorktree, or sourceKindOverrides.
	Kind string
	// Pin is the verified canonical commit SHA, BlockRef string, or fragment digest.
	Pin string
	// RootRef holds the verified parent UnixFS root BlockRef when Kind is sourceKindUnixFS.
	RootRef *block.BlockRef
	// WorkdirRef holds the worktree's UnixFS workdir ref when Kind is sourceKindGitWorktree.
	WorkdirRef *unixfs_world.UnixfsRef
	// OverrideFS holds synthesized sorted workspace override files when Kind is sourceKindOverrides.
	OverrideFS fstest.MapFS
}
