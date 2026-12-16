package space_world

import (
	"context"
	"sync/atomic"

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
// replay cursors of the Spaces in list, as NewFrontProver describes. It opens
// each Space's local state store ReplayCursorStoreID with cursors and proves
// under the World transform each saved cursor names. It returns nil when no
// cursor names a transform that builds.
func OpenFrontProver(
	ctx context.Context,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	list *sobject.SharedObjectList,
	cursors func(ctx context.Context, id string) (kvtx.Store, error),
) (block_gc.ProveFunc, error) {
	// Read each Space's World transform from its saved cursor.
	var confs []*block_transform.Config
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
		confs = append(confs, cursor.World().GetTransformConf())
		for _, earlier := range cursor.World().GetEarlierTransformConfs() {
			confs = append(confs, earlier.GetConf())
		}
	}
	return NewFrontProver(le, sfs, confs)
}

// NewFrontProver builds a prover of a Volume's settle front, as
// block_gc.ProveFunc describes, from the inline World transforms confs, such
// as the ones the Spaces' saved replay cursors name. It builds one transformer
// per distinct config that authenticates, and proves a block when one of them
// decodes it, as refscan.Prove describes: it returns the scanned hashes
// outside the stored list, and the rebuild adds each as a child. Only an authenticating
// transform proves a list, since bytes under another key or transform could
// otherwise decode and read as a message that names no child. It skips an
// empty config and one that does not build or authenticate, and returns nil
// when none is left.
//
// The prover covers the blocks a Space's current World transform encodes,
// such as its World's nodes. A block under another transform, such as an
// object root under its own or a block of an older key epoch, does not
// decode under it and stays on the front, as does a World under a transform
// config ref, which has no inline transform here.
func NewFrontProver(
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	confs []*block_transform.Config,
) (block_gc.ProveFunc, error) {
	// Build one authenticating transformer per distinct World transform.
	seen := make(map[string]struct{})
	var xfrms []*block_transform.Transformer
	for _, conf := range confs {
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
			le.WithError(err).Warn("front proof skips a World transform that does not build")
			continue
		}
		if !refscan.Authenticates(xfrm) {
			le.Warn("front proof skips a World transform that does not authenticate")
			continue
		}
		xfrms = append(xfrms, xfrm)
	}
	if len(xfrms) == 0 {
		return nil, nil
	}

	// Prove with the first transform that decodes the block, trying the last
	// matching transform first to avoid repeated failed decryptions on
	// multi-Space Volumes. Reuse one scratch copy across transforms since a
	// transformer may decode in place.
	var lastHit atomic.Int32
	return func(_ context.Context, _ *block.BlockRef, data []byte, listed []*block.BlockRef, hasList bool) ([]*block.BlockRef, bool, error) {
		// Allocate one scratch buffer and try the last matching transform first.
		buf := make([]byte, len(data))
		hint := int(lastHit.Load())
		if hint >= 0 && hint < len(xfrms) {
			copy(buf, data)
			if hits, opaque, err := refscan.Read(xfrms[hint], buf); err == nil {
				outside, cause := refscan.Prove(xfrms[hint], hits, opaque, listed, hasList)
				return refscan.HitRefs(outside), cause == "", nil
			}
		}

		// Try the remaining authenticating transforms, reusing buf across attempts.
		for i, xfrm := range xfrms {
			if i == hint {
				continue
			}
			copy(buf, data)
			hits, opaque, err := refscan.Read(xfrm, buf)
			if err != nil {
				continue
			}
			lastHit.Store(int32(i))
			outside, cause := refscan.Prove(xfrm, hits, opaque, listed, hasList)
			return refscan.HitRefs(outside), cause == "", nil
		}
		return nil, false, nil
	}, nil
}
