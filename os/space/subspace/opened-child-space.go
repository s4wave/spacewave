package os_space_subspace

import (
	"context"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
)

// OpenedChildSpace holds an existing disposable child Space mounted for readback.
type OpenedChildSpace struct {
	// ChildSpaceID is the trimmed SharedObject ID of the opened child Space.
	ChildSpaceID string
	// ParentSpaceID is the parent Space SharedObject ID resolved from parentEngineID.
	ParentSpaceID string
	// Engine is the mounted child Space WorldEngine.
	Engine world.Engine
	// WorldState wraps Engine for World readback.
	WorldState world.WorldState
	// Release unmounts the child Space idempotently.
	Release func()
}

// OpenChildSpace mounts an existing disposable child Space by SharedObject ID,
// rejecting any attempt to open the parent Space itself.
func OpenChildSpace(
	ctx context.Context,
	b bus.Bus,
	parentEngineID string,
	childSpaceID string,
) (*OpenedChildSpace, error) {
	// Validate bus, childSpaceID, and parentEngineID while refusing parent Space targets.
	if b == nil {
		return nil, errors.Wrap(ErrUnavailable, "controller bus is required")
	}
	cleanID := strings.TrimSpace(childSpaceID)
	if cleanID == "" {
		return nil, errors.Wrap(ErrNotFound, "child_space_id is required")
	}
	parentRef, ok := space.SharedObjectRefFromEngineId(strings.TrimSpace(parentEngineID))
	if !ok {
		return nil, errors.Wrapf(ErrUnavailable, "invalid parent space engine id %q", parentEngineID)
	}
	if cleanID == parentRef.GetBlockStoreId() || cleanID == parentRef.GetProviderResourceRef().GetId() {
		return nil, errors.Wrapf(ErrAccessDenied, "child_space_id %q cannot target parent space", cleanID)
	}

	// Mount the referenced child Space within the parent's provider account.
	provID := parentRef.GetProviderResourceRef().GetProviderId()
	accID := parentRef.GetProviderResourceRef().GetProviderAccountId()
	childRef := sobject.NewSharedObjectRef(provID, accID, cleanID, cleanID)
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, b, childRef, false, nil)
	if err != nil {
		return nil, errors.Wrapf(ErrNotFound, "mount child space %s: %v", cleanID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		return nil, errors.Wrapf(ErrNotFound, "child space %s has no world engine", cleanID)
	}

	// Return the mounted handle with an idempotent release callback.
	var once sync.Once
	return &OpenedChildSpace{
		ChildSpaceID:  cleanID,
		ParentSpaceID: parentRef.GetProviderResourceRef().GetId(),
		Engine:        body.GetWorldEngine(),
		WorldState:    world.NewEngineWorldState(body.GetWorldEngine(), true),
		Release:       func() { once.Do(mountRef.Release) },
	}, nil
}
