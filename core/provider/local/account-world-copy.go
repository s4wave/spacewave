package provider_local

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/s4wave/spacewave/db/world/refwalk"
)

// AccountWorldRoot is the named root that holds the account World copy: the
// root space_world.PublishedGraph gives for the newest state copied whole.
const AccountWorldRoot = "account-world"

// syncVerifyRefs is the process-wide switch SetSyncVerifyRefs sets.
var syncVerifyRefs atomic.Bool

// SetSyncVerifyRefs sets whether the account replica copy proves the refs of
// each block a peer serves from the block's bytes under the World's
// transform (worldRefsVerifier). A proved block lands with its list marked, so
// a Volume that frees stays Settled through a sync. Off, the copy writes a
// peer's refs as listed, and each such block holds the collector's flip until
// a verifier proves its list. A copy reads the switch when it starts. It
// returns the previous value.
func SetSyncVerifyRefs(verify bool) bool {
	return syncVerifyRefs.Swap(verify)
}

// copyVerify is a graph copy's Verify, as block.GraphCopyOptions describes.
type copyVerify = func(ctx context.Context, ref *block.BlockRef, data []byte, listed []*block.BlockRef) ([]*block.BlockRef, bool, error)

// worldRefsVerifier returns the copy's Verify for the World under head while
// SetSyncVerifyRefs is on, and nil while it is off or head's transform does not
// build. It proves a block's refs under the World's transform, adding a
// scanned hash only when store reports its block present
// (refwalk.VerifyRefs). A block under another transform, such as an object
// root under its own, does not decode under the World's, and a World under a
// transform config ref has no inline transform here, so their refs stay
// listed.
func (a *ProviderAccount) worldRefsVerifier(store block.StoreOps, head *bucket.ObjectRef) copyVerify {
	if !syncVerifyRefs.Load() {
		return nil
	}
	xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: a.le}, a.GetStepFactorySet(), head.GetTransformConf())
	if err != nil {
		a.le.WithError(err).Warn("copying the World without verifying its refs: its transform does not build")
		return nil
	}
	return func(ctx context.Context, _ *block.BlockRef, data []byte, listed []*block.BlockRef) ([]*block.BlockRef, bool, error) {
		return refwalk.VerifyRefs(ctx, xfrm, data, listed, store.GetBlockExistsBatch)
	}
}

// copyWorldGraph copies the World graph under root from src into store under a
// stage, then moves the account World root onto it. It skips each subtree the
// stage holds, as block.StageCopy describes. visited observes each block the
// copy reads. When set, missing accepts a block no source serves as a hole,
// which leaves its ancestors unproved and the root unmoved. When set, verify
// proves the refs of each block a source only listed (worldRefsVerifier).
//
// Unless mode is full, the copy leaves the chunks of linked files where they
// are: it counts as present a block a linked file on this Device serves, and
// one that a Device of this account answers linked, and writes neither.
//
// Invariant: the copy skips a block only when a linked file is its only copy
// on a Device that still holds it. A Volume copy is never skipped. Both sides
// read every Volume tier before the files: this Device's copy chain reads the
// files after its Volume tiers (linkedThen), and a peer answers linked only
// when its serve reads found no copy in its local Volume store and read the
// block from a file whose bytes it verified against the ref (the DEX
// responder). The copy asks for linked answers only from the unrevoked
// sessions of this account and the Space's writers and owners
// (linkedAnswerPeers), and a linked answer from any other peer fails that
// peer's request, so the copy writes another peer's data or leaves a hole,
// never a skip a reader could cause. A writer is trusted because it gains
// nothing by a false answer: it can already overwrite or delete the files,
// and the Device that links a folder is a writer that holds the chunks it
// answers for.
func copyWorldGraph(
	ctx context.Context,
	store, src block.StoreOps,
	root *block.BlockRef,
	visited func(*block.BlockRef, []byte),
	missing func(*block.BlockRef),
	verify copyVerify,
	mode linkedCopy,
) error {
	// Copy under a stage until the root holds the copy.
	c, err := block.OpenStageCopy(ctx, store, mode.recheck)
	if err != nil {
		return err
	}
	defer c.Release()

	// Leave linked chunks unwritten unless the copy is full, taking linked
	// answers only from the peers mode admits.
	opts := block.GraphCopyOptions{Visited: visited, CountLinked: !mode.full, Verify: verify}
	if mode.peers != nil {
		ctx = dex_solicit.WithLinkedAnswers(ctx, mode.peers)
	}

	// Accept a block no source serves as a hole.
	var holes int
	if missing != nil {
		opts.Missing = func(_ context.Context, ref *block.BlockRef) error {
			holes++
			missing(ref)
			return nil
		}
	}
	if err := c.Copy(ctx, src, root, opts); err != nil {
		return err
	}
	if err := c.Flush(ctx); err != nil {
		return err
	}

	// Hold the World under its root unless the copy left a hole.
	if holes != 0 {
		return nil
	}
	return holdAccountWorld(ctx, store, root)
}

// holdAccountWorld moves the account World root onto the copied World. The
// copy routine is the root's only writer, so it reads the root it moves from.
// A move that loses a race returns ErrRootMoved and the next copy tries again.
// A store that holds no roots frees nothing by liveness, so the copy needs
// no hold there.
func holdAccountWorld(ctx context.Context, store block.StoreOps, root *block.BlockRef) error {
	// Read what the root holds.
	held, err := store.GetRoot(ctx, AccountWorldRoot)
	if err != nil {
		return err
	}

	// Move it onto the copy.
	err = store.SetRoots(ctx, nil, []block.NamedRoot{{Name: AccountWorldRoot, Ref: root, Previous: held}})
	if errors.Is(err, block.ErrRootsUnheld) {
		return nil
	}
	return err
}
