package sobject

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNotListedParticipant indicates that no listed object admits the peer as a
// reader.
var ErrNotListedParticipant = errors.New("peer is not a participant of a listed shared object")

// listedAnswerWait bounds how long AwaitParticipant waits for an object to
// mount, so that an object that never mounts holds no peer's new link for long.
const listedAnswerWait = 10 * time.Second

// listedRemountWait bounds how long an object whose mount ended answers from the
// last config read. It covers an ordinary restart. After it the object admits
// nobody until a mount reads it, so that an object that never mounts again
// cannot keep a removed participant admitted.
const listedRemountWait = time.Minute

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

// ListedParticipants answers which peers the shared objects of a list admit. It
// watches each listed object and is the only reader of their configs, so every
// answer follows from what it read.
//
// A mounted object answers from its live state. An object that is mounting again
// answers from the last config read for up to listedRemountWait, so a restart
// closes no participant's link. An object admits nobody before its first read,
// and after a failed mount or that bound until the next read. An answer never
// waits. AwaitParticipant lets a new admission
// wait for the first reads.
//
// Run Watch while answers are needed. ListedParticipants.tla checks the rules.
type ListedParticipants struct {
	// lists holds the current list.
	lists ccontainer.Watchable[*SharedObjectList]
	// mount mounts a listed object.
	mount MountListedObject
	// pending holds the one report that Watch has yet to deliver.
	pending chan struct{}
	// objects holds what the watches read of each listed object, keyed by its
	// encoded reference. Guarded by bcast.
	objects map[string]*listedObject
	// bcast guards objects and the fields of every listedObject, and wakes the
	// waits of AwaitParticipant when an answer may have changed.
	bcast broadcast.Broadcast
}

// listedObject is what the watch of one listed object has read.
type listedObject struct {
	// states holds the object's live state while it is mounted, or nil.
	states ccontainer.Watchable[*SOState]
	// config is the last config read, or nil before the first read, after a
	// failed mount and once it expired. It is shared with the state and never
	// changed.
	config *SharedObjectConfig
	// expires is when config stops answering while no mount is live.
	expires time.Time
	// settled reports whether a mount has read the object or failed, or config
	// expired.
	settled bool
}

// getConfig returns the config the object answers from, or nil.
func (o *listedObject) getConfig() *SharedObjectConfig {
	if o.states != nil {
		if state := o.states.GetValue(); state != nil {
			return state.GetConfig()
		}
	}
	return o.config
}

// NewListedParticipants constructs the answers for the objects in lists.
func NewListedParticipants(lists ccontainer.Watchable[*SharedObjectList], mount MountListedObject) *ListedParticipants {
	return &ListedParticipants{lists: lists, mount: mount, pending: make(chan struct{}, 1)}
}

// AuthorizeParticipant admits remote when the config of a listed object admits
// it with a role that reads state.
func (l *ListedParticipants) AuthorizeParticipant(ctx context.Context, remote peer.ID) error {
	return l.authorize(ctx, "", remote, CanReadState)
}

// AuthorizeReader admits remote when the listed object sharedObjectID admits it
// with a role that reads state. An object the list lacks admits nobody.
func (l *ListedParticipants) AuthorizeReader(ctx context.Context, sharedObjectID string, remote peer.ID) error {
	if sharedObjectID == "" {
		return ErrNotListedParticipant
	}
	return l.authorize(ctx, sharedObjectID, remote, CanReadState)
}

// AuthorizeWriter admits remote when the listed object sharedObjectID admits it
// with a role that writes ops (writer or owner). An object the list lacks
// admits nobody.
func (l *ListedParticipants) AuthorizeWriter(ctx context.Context, sharedObjectID string, remote peer.ID) error {
	if sharedObjectID == "" {
		return ErrNotListedParticipant
	}
	return l.authorize(ctx, sharedObjectID, remote, CanWriteOps)
}

// AwaitParticipant waits until the listed object sharedObjectID, or any listed
// object when it is empty, admits remote as a reader, or until each of those
// objects was read or failed to mount. It stops waiting after listedAnswerWait.
// It returns only ctx's error. Ask again after it returns.
func (l *ListedParticipants) AwaitParticipant(ctx context.Context, sharedObjectID string, remote peer.ID) error {
	// Wait for the answer or the bound.
	waitCtx, cancel := context.WithTimeout(ctx, listedAnswerWait)
	defer cancel()
	_ = l.bcast.Wait(waitCtx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		admitted, settled := l.askLocked(sharedObjectID, remote, CanReadState)
		return admitted || settled, nil
	})

	// The bound ends the wait without an error.
	return ctx.Err()
}

// authorize admits remote when the listed object sharedObjectID, or any listed
// object when it is empty, gives it a role that satisfies allow. It returns
// ctx's error once ctx ends, so a cancelled check is not taken for a refusal.
func (l *ListedParticipants) authorize(ctx context.Context, sharedObjectID string, remote peer.ID, allow func(SOParticipantRole) bool) error {
	// Leave a cancelled check without an answer.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Ask while no watch changes what it read.
	var admitted bool
	l.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		admitted, _ = l.askLocked(sharedObjectID, remote, allow)
	})
	if !admitted {
		return ErrNotListedParticipant
	}
	return nil
}

// askLocked asks the listed object sharedObjectID, or every listed object when
// it is empty, about remote. It reports whether one admits remote, and whether
// the list is loaded and each object was read or failed to mount. The caller
// holds the lock of bcast.
func (l *ListedParticipants) askLocked(sharedObjectID string, remote peer.ID, allow func(SOParticipantRole) bool) (admitted, settled bool) {
	list := l.lists.GetValue()
	settled = list != nil
	for _, entry := range list.GetSharedObjects() {
		// Skip the objects that were not asked about.
		ref := entry.GetRef()
		if sharedObjectID != "" && ref.GetProviderResourceRef().GetId() != sharedObjectID {
			continue
		}

		// Find what the watch read of it.
		key, err := ref.MarshalVT()
		if err != nil {
			continue
		}
		object, ok := l.objects[string(key)]
		if !ok || !object.settled {
			settled = false
			continue
		}

		// Admit on the first admission.
		if allow(object.getConfig().GetParticipantRole(remote.String())) {
			return true, true
		}
	}
	return false, settled
}

// errListedMountEnded makes the watch of an object mount it again.
var errListedMountEnded = errors.New("listed shared object mount ended")

// Watch calls changed after each change that may alter an answer: a change of
// the list, of a listed object's config, or of whether the object mounts. It
// also calls changed when it starts and each time it has mounted an object,
// since a config may have changed while nothing watched it. Changes that arrive
// during a call to changed share the next call.
//
// It holds each object mounted while the list stays the same, and mounts it
// again after its mount fails or ends and after a list change. An object that is
// slow to mount delays only its own watch. It returns once ctx has ended and
// every mount is released. Run one Watch at a time.
func (l *ListedParticipants) Watch(ctx context.Context, changed func()) error {
	// Watch the objects of each list.
	listErr := make(chan error, 1)
	go func() {
		listErr <- l.watchLists(ctx)
	}()

	// Call changed from this goroutine only.
	for {
		select {
		case err := <-listErr:
			return err
		case <-l.pending:
			changed()
		}
	}
}

// update applies fn to what the watches have read, then wakes the waits and
// queues one report. The report follows the update, so that whoever it reaches
// gets the new answer.
func (l *ListedParticipants) update(fn func()) {
	l.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		fn()
		broadcast()
	})
	select {
	case l.pending <- struct{}{}:
	default:
	}
}

// watchLists watches every object of the current list at once, until ctx ends.
// It releases the mounts of one list before it watches the next, so an object
// whose mount never reported its end is mounted anew.
func (l *ListedParticipants) watchLists(ctx context.Context) error {
	for {
		// Keep what the last list's watches read of the objects still listed.
		list := l.lists.GetValue()
		refs := make(map[string]*SharedObjectRef, len(list.GetSharedObjects()))
		for _, entry := range list.GetSharedObjects() {
			key, err := entry.GetRef().MarshalVT()
			if err != nil {
				return err
			}
			refs[string(key)] = entry.GetRef()
		}
		objects := make(map[string]*listedObject, len(refs))
		l.update(func() {
			for key := range refs {
				objects[key] = l.objects[key]
				if objects[key] == nil {
					objects[key] = &listedObject{}
				}
			}
			l.objects = objects
		})

		// Watch each object until the list changes, which may drop participants.
		watchCtx, cancel := context.WithCancel(ctx)
		var watches sync.WaitGroup
		for key, ref := range refs {
			watches.Go(func() { l.followObject(watchCtx, ref, objects[key]) })
		}
		_, err := l.lists.WaitValueChange(ctx, list, nil)
		cancel()
		watches.Wait()
		if err != nil {
			return err
		}
	}
}

// followObject watches the object ref names until ctx ends or the object turns
// out to hold no state here. It mounts the object again after its mount fails
// or ends, and waits longer after each failure in a row.
func (l *ListedParticipants) followObject(ctx context.Context, ref *SharedObjectRef, object *listedObject) {
	retry := (&backoff.Backoff{}).Construct()
	for {
		// Follow one mount. A mount that was read starts the waits over.
		if err := l.watchObject(ctx, ref, object, retry.Reset); err == nil {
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

// watchObject mounts the object ref names and keeps object equal to what it
// reads. It calls mounted after the first read. It returns an error when the
// mount fails or ends, and nil for an object that holds no state here.
func (l *ListedParticipants) watchObject(ctx context.Context, ref *SharedObjectRef, object *listedObject, mounted func()) error {
	// Forget the config of an earlier mount if this one takes too long.
	defer l.expireConfig(object)()

	// Mount the object, and end the watch when the mount ends.
	ctx, ended := context.WithCancel(ctx)
	defer ended()
	host, release, err := mountListedHost(ctx, l.mount, ref, ended)
	if err != nil || host == nil {
		l.withdraw(ctx, object, err)
		return err
	}
	defer release()

	// Follow the object's state, and end the watch when the state ends.
	states, releaseStates, err := host.GetSOStateCtr(ctx, ended)
	if err != nil {
		l.withdraw(ctx, object, err)
		return err
	}
	defer releaseStates()
	held, err := states.WaitValue(ctx, nil)
	if err != nil {
		l.withdraw(ctx, object, err)
		return err
	}
	mounted()

	// Answer from the live state until the mount ends, then from the config it
	// had at the end.
	l.update(func() {
		object.states, object.config, object.settled = states, held.GetConfig(), true
	})
	defer l.update(func() {
		object.config, object.states = object.getConfig(), nil
		object.expires = time.Now().Add(listedRemountWait)
	})
	for {
		// Wait for the next state. One that keeps the config, such as a new
		// operation, changes no answer.
		next, err := states.WaitValueChange(ctx, held, nil)
		if err != nil || next == nil {
			return errListedMountEnded
		}
		if !next.GetConfig().EqualVT(held.GetConfig()) {
			l.update(func() { object.config = next.GetConfig() })
		}
		held = next
	}
}

// expireConfig makes object admit nobody once the config it kept from an earlier
// mount expires, unless a mount is live by then. It returns a function that
// stops the expiry. An object that keeps no config expires nothing.
func (l *ListedParticipants) expireConfig(object *listedObject) (stop func()) {
	// Read how long the kept config still answers.
	var left time.Duration
	var kept bool
	l.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		left, kept = time.Until(object.expires), object.config != nil && object.states == nil
	})
	if !kept {
		return func() {}
	}

	// Withdraw it at that time, or at once when it has passed.
	timer := time.AfterFunc(left, func() { //gostyle:timer bounds a kept admission
		l.update(func() {
			if object.states == nil {
				object.config, object.settled = nil, true
			}
		})
	})
	return func() { timer.Stop() }
}

// withdraw makes object admit nobody after its mount failed with err, or when
// it holds no state here. A mount that was cancelled, as by a restart of the
// object, is no failure and leaves the last config in place.
func (l *ListedParticipants) withdraw(ctx context.Context, object *listedObject, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	l.update(func() { object.config, object.settled = nil, true })
}
