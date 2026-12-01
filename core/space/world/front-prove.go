package space_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
)

// OpenFrontProver builds the prover of a Volume's settle front from the
// replay cursors of the Spaces in list, as block_gc.ProveFunc describes. It
// opens each Space's local state store ReplayCursorStoreID with cursors,
// builds one transformer per distinct inline World transform the saved
// cursors name, and proves a block when one of them decodes it, as
// refscan.Verify describes, adding a scanned hash only when held reports its
// block present. It returns nil when no cursor names a transform that builds.
//
// The prover covers the blocks a Space's current World transform encodes,
// such as its World's nodes. A block under another transform, such as an
// object root under its own or a block of an older key epoch, does not
// decode under it and stays on the front, as does a World under a transform
// config ref, which has no inline transform here.
func OpenFrontProver(
	ctx context.Context,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	list *sobject.SharedObjectList,
	cursors func(ctx context.Context, id string) (kvtx.Store, error),
	held func(ctx context.Context, refs []*block.BlockRef) ([]bool, error),
) (block_gc.ProveFunc, error) {
	// Build one transformer per distinct World transform.
	seen := make(map[string]struct{})
	var xfrms []*block_transform.Transformer
	for _, entry := range list.GetSharedObjects() {
		id := entry.GetRef().GetProviderResourceRef().GetId()
		store, err := cursors(ctx, id)
		if err != nil {
			return nil, err
		}
		cursor, err := ReadReplayCursor(ctx, store)
		if err != nil {
			le.WithError(err).WithField("space-id", id).Warn("front proof skips a Space whose replay cursor does not read")
			continue
		}
		conf := cursor.World().GetTransformConf()
		if conf.GetEmpty() {
			continue
		}
		key, err := conf.MarshalVT()
		if err != nil {
			return nil, err
		}
		if _, ok := seen[string(key)]; ok {
			continue
		}
		seen[string(key)] = struct{}{}
		xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: le}, sfs, conf)
		if err != nil {
			le.WithError(err).WithField("space-id", id).Warn("front proof skips a Space whose World transform does not build")
			continue
		}
		xfrms = append(xfrms, xfrm)
	}
	if len(xfrms) == 0 {
		return nil, nil
	}

	// Prove with the first transform that decodes the block.
	return func(ctx context.Context, _ *block.BlockRef, data []byte, listed []*block.BlockRef) ([]*block.BlockRef, bool, error) {
		for _, xfrm := range xfrms {
			refs, ok, err := refscan.Verify(ctx, xfrm, data, listed, held)
			if err != nil || ok {
				return refs, ok, err
			}
		}
		return nil, false, nil
	}, nil
}
