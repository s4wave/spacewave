package provider_spacewave

import (
	"context"

	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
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
	return space_world.OpenFrontProver(ctx, a.le, a.sfs, a.soListCtr.GetValue(), cursors)
}

// openFrontWalker builds the Stage 2 bounded online graph walker of the
// account Volume's Spaces, proving non-AEAD blocks and demoting typed
// held-only edges on format 13 stores.
func (a *ProviderAccount) openFrontWalker(ctx context.Context) (block_gc.FrontWalkFunc, error) {
	// Resolve each Space's replay cursor and bucket roots on the account Volume.
	cursors := func(_ context.Context, id string) (kvtx.Store, error) {
		return kvtx_prefixer.NewPrefixer(a.objStore, localStatePrefix(id, space_world.ReplayCursorStoreID)), nil
	}
	getRoot := func(ctx context.Context, spaceID, name string) (*block.BlockRef, error) {
		return a.vol.GetBucketRoot(ctx, BlockStoreBucketID(a.accountID, SobjectBlockStoreID(spaceID)), name)
	}
	return rootwalk.OpenFrontWalker(
		ctx, a.le, a.vol, a.vol, a.soListCtr.GetValue(),
		space_world_optypes.LookupBlockType, cursors, getRoot, "",
	)
}
