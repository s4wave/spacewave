package resource_git

import (
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
)

// GitWorktreeResource implements GitWorktreeResourceService for a git/worktree object.
type GitWorktreeResource struct {
	ws     world.WorldState
	engine world.Engine
	objKey string
	snap   *WorktreeSnapshot
	mux    srpc.Mux
}
