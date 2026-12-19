package provider_transfer

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_engine "github.com/s4wave/spacewave/core/space/world/engine"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/sirupsen/logrus"
)

// TransferSource provides read access to a provider account for transfer.
type TransferSource interface {
	// GetOrigin returns the origin identifying the source account, with no
	// head.
	GetOrigin() *TransferOrigin
	// LeavesSharedObjects reports whether deleting a shared Space from the
	// source removes only this account from it, leaving its other members
	// their Space.
	LeavesSharedObjects() bool
	// GetSharedObjectList returns the list of shared objects on the source.
	GetSharedObjectList(ctx context.Context) (*sobject.SharedObjectList, error)
	// ReplaySharedObject returns the World of a Space after its last
	// operation. Replay writes the blocks it creates to the Space's block
	// store and holds them until release, so the transfer copies the graphs
	// under the World's roots before release.
	ReplaySharedObject(ctx context.Context, le *logrus.Entry, ref *sobject.SharedObjectRef) (*space_world.InnerState, func(), error)
	// GetBlockStore returns the block store ops for a shared object's block store.
	GetBlockStore(ctx context.Context, ref *sobject.SharedObjectRef) (block.StoreOps, func(), error)
}

// CleanupSource deletes moved Spaces from the source account in Merge and
// Migrate. This is separate from TransferSource to keep the read interface
// minimal.
type CleanupSource interface {
	// DeleteSharedObject deletes a shared object from the source account.
	DeleteSharedObject(ctx context.Context, soID string) error
}

// SharedOpsSource is a CleanupSource whose delete of a shared Space takes the
// account's copy of it, which may hold the only copy of operations the
// account wrote there. Cleanup deletes such a copy only once the target's
// copy holds them, and keeps the Space on a source without it.
type SharedOpsSource interface {
	// SharedHead returns the position of the latest operation the source
	// account wrote in the shared Space soID that its stored copy holds, nil
	// when it wrote none.
	SharedHead(ctx context.Context, soID string) (*sobject.SOOperationPosition, error)
	// SendSharedObject asks the source to send its operations on the shared
	// Space soID to the other members now. It reports whether a sync ran to
	// ask.
	SendSharedObject(soID string) bool
}

// waitOperation waits until provider's copy of the Space at ref holds the
// operation at pos: the operation itself, or a checkpoint that covers its
// author's chain through it. Operations are admitted parent first, so a copy
// that holds it holds every earlier one of its author. It watches the mounted
// Space's state and returns ctx's error when ctx ends first.
//
// A checkpoint covers by nonce only, so a different operation of the same
// author at the same nonce, such as one signed after restoring an older
// volume, counts as held.
func waitOperation(ctx context.Context, provider sobject.SharedObjectProvider, ref *sobject.SharedObjectRef, pos *sobject.SOOperationPosition) error {
	// Mount the Space and watch its state.
	so, relSO, err := provider.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return errors.Wrap(err, "mount shared object")
	}
	defer relSO()
	snapCtr, relSnap, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return err
	}
	defer relSnap()

	// Wait for a state that holds the operation.
	_, err = snapCtr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		return set.Get(pos.GetOpHash()) != nil || set.Covers(pos.GetPeerId(), pos.GetNonce()), nil
	}, nil)
	return err
}

// FencedSource is a CleanupSource whose account can refuse new Spaces while
// a run that deletes it lists and moves them. A source without it creates
// Spaces only where the run's delete keeps them.
type FencedSource interface {
	// FenceSharedObjects refuses creates and joins of shared objects on the
	// source account until release runs. When it returns, a list read sees
	// every Space the account holds until release. On error no fence is held.
	FenceSharedObjects(ctx context.Context) (release func(), err error)
}

// replaySharedObject mounts the Space of ref on provider and replays its World.
func replaySharedObject(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	sfs *block_transform.StepFactorySet,
	provider sobject.SharedObjectProvider,
	ref *sobject.SharedObjectRef,
) (*space_world.InnerState, func(), error) {
	// Mount the shared object until release.
	so, relSO, err := provider.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "mount shared object")
	}
	held := false
	defer func() {
		if !held {
			relSO()
		}
	}()

	// Read the current snapshot.
	snapCtr, relSnap, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer relSnap()
	snap, err := snapCtr.WaitValue(ctx, nil)
	if err != nil {
		return nil, nil, err
	}

	// Replay its World, held with the mount until release.
	state, releaseWorld, err := space_world.ReplayWorld(ctx, le, b, sfs, so, space.SpaceEngineId(ref), space_world_engine.OpTypes, snap)
	if err != nil {
		return nil, nil, err
	}
	held = true
	return state, func() {
		releaseWorld()
		relSO()
	}, nil
}
