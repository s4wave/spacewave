package provider_spacewave

import (
	"context"

	space_world "github.com/s4wave/spacewave/core/space/world"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
)

// openFrontProver builds the prover of the account Volume's settle front from
// the replay cursors of the account's Spaces, as space_world.OpenFrontProver
// describes. The Volume opens it at the start of each pass over its front.
func (a *ProviderAccount) openFrontProver(ctx context.Context) (block_gc.ProveFunc, error) {
	cursors := func(_ context.Context, id string) (kvtx.Store, error) {
		return kvtx_prefixer.NewPrefixer(a.objStore, localStatePrefix(id, space_world.ReplayCursorStoreID)), nil
	}
	return space_world.OpenFrontProver(ctx, a.le, a.sfs, a.soListCtr.GetValue(), cursors, a.vol.GetBlockExistsBatch)
}
