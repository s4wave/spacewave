package sobject

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNotListedParticipant indicates that no listed object admits the peer as a
// reader.
var ErrNotListedParticipant = errors.New("peer is not a participant of a listed shared object")

// listedAnswerWait bounds how long AuthorizeListedParticipant waits for an
// object to mount. A transport asks about its peers one at a time, so without a
// bound one object that never mounts would keep every removed member's link.
const listedAnswerWait = 10 * time.Second

// MountListedObject mounts one listed object, as a provider account's
// MountSharedObject does.
type MountListedObject func(ctx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error)

// mountListedHost mounts the object ref identifies and returns its host, or a
// nil host when the object holds no state here. It calls released, when set,
// once the mount ends before its release.
func mountListedHost(ctx context.Context, mount MountListedObject, ref *SharedObjectRef, released func()) (*SOHost, func(), error) {
	// Mount the object and keep it only when it holds a host here.
	so, release, err := mount(ctx, ref, released)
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
// admits nobody, and neither does one that is still mounting after
// listedAnswerWait. It asks every object at once, so an object that is slow to
// mount delays a refusal but not an admission by another object.
func AuthorizeListedParticipant(ctx context.Context, list *SharedObjectList, mount MountListedObject, remote peer.ID) error {
	// Ask every listed object.
	entries := list.GetSharedObjects()
	askCtx, cancel := context.WithTimeout(ctx, listedAnswerWait)
	defer cancel()
	answers := make(chan error, len(entries))
	for _, entry := range entries {
		go func() {
			answers <- authorizeReader(askCtx, mount, entry.GetRef(), remote)
		}()
	}

	// Admit on the first admission, and refuse once every object refuses.
	for range entries {
		if err := <-answers; err == nil {
			return nil
		}
	}
	return refusal(ctx)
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
	host, release, err := mountListedHost(ctx, mount, ref, nil)
	if err != nil || host == nil {
		return refusal(ctx)
	}
	defer release()
	states, releaseStates, err := host.GetSOStateCtr(ctx, nil)
	if err != nil {
		return refusal(ctx)
	}
	defer releaseStates()

	// Read the role from the held state, which needs no copy.
	state, err := states.WaitValue(ctx, nil)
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

// errNoListedHost reports a listed object that holds no state here.
var errNoListedHost = errors.New("listed shared object holds no state here")

// WatchListedParticipants calls changed after each change that may alter what
// AuthorizeListedParticipant answers: a change of the list, or of a listed
// object's config. It also calls changed when it starts and each time it has
// mounted an object, since a config may have changed while nothing watched it.
// Changes that arrive during a call to changed share the next call.
//
// It holds each object mounted while the list stays the same, and mounts it
// again after its mount fails or ends and after a list change. An object that
// is slow to mount delays only its own watch. It returns once ctx has ended and
// every mount is released.
func WatchListedParticipants(ctx context.Context, lists ccontainer.Watchable[*SharedObjectList], mount MountListedObject, changed func()) error {
	// Collect the reports of every watch into one pending call.
	pending := make(chan struct{}, 1)
	report := func() {
		select {
		case pending <- struct{}{}:
		default:
		}
	}
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- watchListedObjects(ctx, lists, mount, report)
	}()

	// Call changed from this goroutine only.
	for {
		select {
		case err := <-watchErr:
			return err
		case <-pending:
			changed()
		}
	}
}

// watchListedObjects watches every object of the current list at once and calls
// report after each list, until ctx ends. It releases the mounts of one list
// before it watches the next.
func watchListedObjects(ctx context.Context, lists ccontainer.Watchable[*SharedObjectList], mount MountListedObject, report func()) error {
	for {
		// Watch each object of the current list.
		list := lists.GetValue()
		watchCtx, cancel := context.WithCancel(ctx)
		var watches sync.WaitGroup
		for _, entry := range list.GetSharedObjects() {
			watches.Go(func() {
				watchListedObject(watchCtx, mount, entry.GetRef(), report)
			})
		}
		report()

		// Watch again after a list change, which may drop an object's members.
		_, err := lists.WaitValueChange(ctx, list, nil)
		cancel()
		watches.Wait()
		if err != nil {
			return err
		}
	}
}

// watchListedObject follows the object ref names until ctx ends or the object
// turns out to hold no state here. It mounts the object again after its mount
// fails or ends, and waits longer after each failure in a row.
func watchListedObject(ctx context.Context, mount MountListedObject, ref *SharedObjectRef, report func()) {
	retry := (&backoff.Backoff{}).Construct()
	for {
		// Follow one mount. A mount that worked starts the waits over.
		err := followListedObject(ctx, mount, ref, func() {
			retry.Reset()
			report()
		})
		if err == errNoListedHost {
			return
		}

		// Wait before the next mount.
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry.NextBackOff()): //gostyle:timer backoff
		}
	}
}

// followListedObject mounts the object ref names and calls report once it reads
// the object's config and after each config change. It returns nil when the
// mount ends, and an error when the object does not mount.
func followListedObject(ctx context.Context, mount MountListedObject, ref *SharedObjectRef, report func()) error {
	// Mount the object, and stop following when the mount ends.
	ctx, ended := context.WithCancel(ctx)
	defer ended()
	host, release, err := mountListedHost(ctx, mount, ref, ended)
	if err != nil {
		return err
	}
	if host == nil {
		return errNoListedHost
	}
	defer release()

	// Read the object's state, and stop following when the state ends.
	states, releaseStates, err := host.GetSOStateCtr(ctx, ended)
	if err != nil {
		return err
	}
	defer releaseStates()

	// Report whatever changed before this watch read its first config.
	held := states.GetValue()
	report()
	watchConfig(ctx, states, held, report)
	return nil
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
