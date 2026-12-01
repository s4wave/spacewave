package provider_local

import (
	"context"

	space_world "github.com/s4wave/spacewave/core/space/world"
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
	return space_world.OpenFrontProver(ctx, a.le, a.GetStepFactorySet(), a.GetSharedObjectList(), cursors, a.vol.GetBlockExistsBatch)
}
