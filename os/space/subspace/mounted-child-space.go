package os_space_subspace

import (
	"context"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// MountedChildSpace holds a newly created and mounted disposable child Space.
type MountedChildSpace struct {
	// ChildSpaceID is the newly generated SharedObject ULID of the child Space.
	ChildSpaceID string
	// EngineID is the mounted WorldEngine identifier for the child Space.
	EngineID string
	// Engine is the mounted isolated WorldEngine.
	Engine world.Engine
	// WorldState wraps Engine for read/write World operations.
	WorldState world.WorldState
	// DefaultSender is the mounted SharedObject peer ID used when callers omit Sender.
	DefaultSender peer.ID
	// RunCtx is the service-owned lifecycle context bound to the Space mount.
	RunCtx context.Context
	// Release unmounts the child Space and cancels RunCtx idempotently.
	Release func()
}

// CreateChildSpace creates a new isolated Space via the parent Space's
// ProviderAccount and mounts it via space.ExMountSpaceSoBody under a
// service-owned lifecycle context.
func CreateChildSpace(
	ctx context.Context,
	b bus.Bus,
	parentEngineID string,
	spaceName string,
	lifecycleCtx context.Context,
) (*MountedChildSpace, error) {
	// Parse parentEngineID to locate the owning ProviderAccount.
	if b == nil {
		return nil, errors.Wrap(ErrUnavailable, "controller bus is required")
	}
	parentRef, ok := space.SharedObjectRefFromEngineId(strings.TrimSpace(parentEngineID))
	if !ok {
		return nil, errors.Wrapf(ErrUnavailable, "invalid parent space engine id %q", parentEngineID)
	}
	provID := parentRef.GetProviderResourceRef().GetProviderId()
	accID := parentRef.GetProviderResourceRef().GetProviderAccountId()

	// Resolve the ProviderAccount and its SharedObject creation feature.
	provAcc, accRef, err := provider.ExAccessProviderAccount(ctx, b, provID, accID, false, nil)
	if err != nil {
		return nil, errors.Wrapf(ErrUnavailable, "access provider account %s/%s: %v", provID, accID, err)
	}
	if provAcc == nil {
		if accRef != nil {
			accRef.Release()
		}
		return nil, errors.Wrapf(ErrUnavailable, "provider account %s/%s not found", provID, accID)
	}
	defer accRef.Release()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		return nil, errors.Wrapf(ErrUnavailable, "resolve shared object feature: %v", err)
	}

	// Create a fresh disposable Space SharedObject under the parent's account.
	childSpaceID := ulid.NewULID()
	meta, err := space.NewSharedObjectMeta(spaceName)
	if err != nil {
		return nil, errors.Wrap(ErrUnavailable, err.Error())
	}
	childRef, err := soFeature.CreateSharedObject(ctx, childSpaceID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		return nil, errors.Wrapf(ErrUnavailable, "create child sub-space: %v", err)
	}

	// Mount the new child Space on a long-lived lifecycle context.
	if lifecycleCtx == nil {
		lifecycleCtx = context.WithoutCancel(ctx)
	}
	runCtx, runCancel := context.WithCancel(lifecycleCtx)
	mounted, mountRef, err := space.ExMountSpaceSoBody(runCtx, b, childRef, false, nil)
	if err != nil {
		runCancel()
		return nil, errors.Wrapf(ErrUnavailable, "mount child sub-space %s: %v", childSpaceID, err)
	}
	body := mounted.GetSharedObjectBody()
	if body == nil || body.GetWorldEngine() == nil {
		mountRef.Release()
		runCancel()
		return nil, errors.Wrapf(ErrUnavailable, "mounted child sub-space %s has no world engine", childSpaceID)
	}

	// Compose the MountedChildSpace handle with an idempotent teardown closure.
	var defaultSender peer.ID
	if body.GetSharedObject() != nil {
		defaultSender = body.GetSharedObject().GetPeerID()
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			mountRef.Release()
			runCancel()
		})
	}
	return &MountedChildSpace{
		ChildSpaceID:  childSpaceID,
		EngineID:      body.GetWorldEngineID(),
		Engine:        body.GetWorldEngine(),
		WorldState:    world.NewEngineWorldState(body.GetWorldEngine(), true),
		DefaultSender: defaultSender,
		RunCtx:        runCtx,
		Release:       release,
	}, nil
}

// FormatChildSpaceName formats id under prefix into a Spacewave-valid Space
// name (1-64 characters, lowercase ASCII letters/digits/dashes, no trailing
// dash), falling back to fallback when id carries no valid characters.
func FormatChildSpaceName(prefix, id, fallback string) string {
	// Keep only ASCII letters, digits, and single dashes under prefix.
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('-')
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if b.Len() >= 60 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}

	// Trim trailing dashes and fall back when no identifier characters survived.
	name := strings.TrimRight(b.String(), "-")
	if name == "" || name == prefix {
		return fallback
	}
	return name
}
