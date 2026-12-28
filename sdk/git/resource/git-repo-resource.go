package resource_git

import (
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
)

// GitRepoResource implements GitRepoResourceService for a git/repo object.
// Each RPC call re-opens the repo via AccessWorldObjectRepo for read-only access.
type GitRepoResource struct {
	ws     world.WorldState
	objKey string
	snap   *RepoSnapshot
	mux    srpc.Mux
}
