package provider_local

import (
	"context"

	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
)

// openFrontProver builds the prover of the account Volume's settle front from
// the replay cursors of the account's Spaces, as space_world.OpenFrontProver
// describes. The Volume opens it at the start of each pass over its front.
func (a *ProviderAccount) openFrontProver(ctx context.Context) (block_gc.ProveFunc, error) {
	// Read each Space's cursor from the account object store.
	objStore, release, err := a.buildSoObjectStore(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cursors := func(_ context.Context, id string) (kvtx.Store, error) {
		return object.NewPrefixer(objStore, localStatePrefix(id, space_world.ReplayCursorStoreID)), nil
	}
	return space_world.OpenFrontProver(ctx, a.le, a.GetStepFactorySet(), a.GetSharedObjectList(), cursors)
}

// openFrontWalker builds the Stage 2 bounded online graph walker of the
// account Volume's Spaces, proving non-AEAD blocks (such as unencrypted gzip
// manifests/blobs and plain-proto root blocks) and demoting typed held-only
// edges on format 13 stores.
func (a *ProviderAccount) openFrontWalker(ctx context.Context) (block_gc.FrontWalkFunc, error) {
	// Read each Space's replay cursor from the account object store.
	objStore, release, err := a.buildSoObjectStore(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	cursors := func(_ context.Context, id string) (kvtx.Store, error) {
		return object.NewPrefixer(objStore, localStatePrefix(id, space_world.ReplayCursorStoreID)), nil
	}

	// Wire named-root lookups to each Space's bucket in the account Volume.
	providerID := a.t.p.info.GetProviderId()
	accountID := a.t.accountInfo.GetProviderAccountId()
	getRoot := func(ctx context.Context, spaceID, name string) (*block.BlockRef, error) {
		return a.vol.GetBucketRoot(ctx, BlockStoreBucketID(providerID, accountID, spaceID), name)
	}
	return rootwalk.OpenFrontWalker(
		ctx, a.le, a.vol, a.vol, a.GetSharedObjectList(),
		space_world_optypes.LookupBlockType, cursors, getRoot, AccountWorldRoot,
	)
}
