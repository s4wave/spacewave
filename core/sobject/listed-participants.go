package sobject

import (
	"context"
	"sync"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNotListedParticipant indicates that no listed object admits the peer as a
// reader.
var ErrNotListedParticipant = errors.New("peer is not a participant of a listed shared object")

// MountListedObject mounts one listed object, as a provider account's
// MountSharedObject does.
type MountListedObject func(ctx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error)

// mountListedHost mounts the object ref identifies and returns its host, or a
// nil host when the object holds no state here.
func mountListedHost(ctx context.Context, mount MountListedObject, ref *SharedObjectRef) (*SOHost, func(), error) {
	// Mount the object and keep it only when it holds a host here.
	so, release, err := mount(ctx, ref, nil)
	if err != nil {
		return nil, nil, err
	}
	holder, ok := so.(interface{ GetSOHost() *SOHost })
	if !ok {
		release()
		return nil, nil, nil
	}
	return holder.GetSOHost(), release, nil
}

// AuthorizeListedParticipant admits remote when the current config of an object
// in list admits remote with a role that reads state. It asks each object's
// host rather than a copy of its participants. An object that fails to mount
// admits nobody.
func AuthorizeListedParticipant(ctx context.Context, list *SharedObjectList, mount MountListedObject, remote peer.ID) error {
	for _, entry := range list.GetSharedObjects() {
		if err := authorizeReader(ctx, mount, entry.GetRef(), remote); err == nil || ctx.Err() != nil {
			return err
		}
	}
	return ErrNotListedParticipant
}

// AuthorizeListedReader admits remote when the listed object sharedObjectID
// admits it with a role that reads state, as AuthorizeListedParticipant asks
// of every listed object. An object the list lacks admits nobody.
func AuthorizeListedReader(ctx context.Context, list *SharedObjectList, mount MountListedObject, sharedObjectID string, remote peer.ID) error {
	return authorizeListedRole(ctx, list, mount, sharedObjectID, remote, CanReadState)
}

// AuthorizeListedWriter admits remote when the listed object sharedObjectID
// admits it with a role that writes ops (writer or owner). An object the list
// lacks admits nobody.
func AuthorizeListedWriter(ctx context.Context, list *SharedObjectList, mount MountListedObject, sharedObjectID string, remote peer.ID) error {
	return authorizeListedRole(ctx, list, mount, sharedObjectID, remote, CanWriteOps)
}

// authorizeListedRole admits remote when the listed object sharedObjectID
// admits it with a role satisfying allow.
func authorizeListedRole(
	ctx context.Context,
	list *SharedObjectList,
	mount MountListedObject,
	sharedObjectID string,
	remote peer.ID,
	allow func(SOParticipantRole) bool,
) error {
	for _, entry := range list.GetSharedObjects() {
		if ref := entry.GetRef(); ref.GetProviderResourceRef().GetId() == sharedObjectID {
			return authorizeRole(ctx, mount, ref, remote, allow)
		}
	}
	return ErrNotListedParticipant
}

// authorizeReader admits remote when the current config of the object ref
// names gives it a role that reads state. It returns ctx's error when ctx
// ends, and ErrNotListedParticipant for any other refusal.
func authorizeReader(ctx context.Context, mount MountListedObject, ref *SharedObjectRef, remote peer.ID) error {
	return authorizeRole(ctx, mount, ref, remote, CanReadState)
}

// authorizeRole admits remote when the current config of the object ref names
// gives it a role satisfying allow. It returns ctx's error when ctx ends, and
// ErrNotListedParticipant for any other refusal.
func authorizeRole(
	ctx context.Context,
	mount MountListedObject,
	ref *SharedObjectRef,
	remote peer.ID,
	allow func(SOParticipantRole) bool,
) error {
	// Ask the object's host, not a copy of its participants.
	host, release, err := mountListedHost(ctx, mount, ref)
	if err != nil || host == nil {
		return refusal(ctx)
	}
	state, err := host.GetHostState(ctx)
	release()
	if err != nil || !allow(state.GetConfig().GetParticipantRole(remote.String())) {
		return refusal(ctx)
	}
	return nil
}

// refusal returns ctx's error once ctx ends, so a cancelled check is not
// mistaken for a refusal, and ErrNotListedParticipant otherwise.
func refusal(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrNotListedParticipant
}

// WatchListedParticipants calls changed after each change that may alter what
// AuthorizeListedParticipant answers: a change of the list, or of a listed
// object's config. It also calls changed each time it starts to watch a list,
// since a config may have changed while the objects mounted. It holds each
// listed object mounted until the list changes or ctx ends, and returns when
// ctx ends.
func WatchListedParticipants(ctx context.Context, lists ccontainer.Watchable[*SharedObjectList], mount MountListedObject, changed func()) error {
	for {
		// Watch the config of each object the current list contains.
		list := lists.GetValue()
		watchCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		for _, entry := range list.GetSharedObjects() {
			host, release, err := mountListedHost(watchCtx, mount, entry.GetRef())
			if err != nil || host == nil {
				continue
			}
			states, releaseStates, err := host.GetSOStateCtr(watchCtx, nil)
			if err != nil {
				release()
				continue
			}
			held := states.GetValue()
			wg.Go(func() {
				defer release()
				defer releaseStates()
				watchConfig(watchCtx, states, held, changed)
			})
		}

		// Report whatever changed before the watches read their first states.
		changed()

		// Restart on a list change, which may drop an object's members.
		_, err := lists.WaitValueChange(ctx, list, nil)
		cancel()
		wg.Wait()
		if err != nil {
			return err
		}
		changed()
	}
}

// watchConfig calls changed after each change of the config in states since
// held, until ctx ends. A state change that keeps the config, such as a new
// operation, is not reported.
func watchConfig(ctx context.Context, states ccontainer.Watchable[*SOState], held *SOState, changed func()) {
	for {
		next, err := states.WaitValueChange(ctx, held, nil)
		if err != nil {
			return
		}
		if !next.GetConfig().EqualVT(held.GetConfig()) {
			changed()
		}
		held = next
	}
}
