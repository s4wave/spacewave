package sobject

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/net/peer"
)

// hostedObject is a mounted shared object that only exposes its host.
type hostedObject struct {
	SharedObject
	// host is the object's host.
	host *SOHost
}

// GetSOHost returns the object's host.
func (o *hostedObject) GetSOHost() *SOHost {
	return o.host
}

// newReaderHost hosts an object that admits reader next to its owner.
func newReaderHost(ctx context.Context, owner, reader peer.ID) *SOHost {
	host, _ := newTestSOHost(ctx, &SOState{Config: &SharedObjectConfig{Participants: []*SOParticipantConfig{
		{PeerId: owner.String(), Role: SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: reader.String(), Role: SOParticipantRole_SOParticipantRole_READER},
	}}})
	return host
}

// removeReader drops every participant of host but the owner.
func removeReader(ctx context.Context, host *SOHost) error {
	return host.UpdateSOState(ctx, func(next *SOState) error {
		next.Config.Participants = next.Config.Participants[:1]
		return nil
	})
}

// listObjects lists the shared objects ids.
func listObjects(ids ...string) *SharedObjectList {
	list := &SharedObjectList{}
	for _, id := range ids {
		list.SharedObjects = append(list.SharedObjects, &SharedObjectListEntry{Ref: NewSharedObjectRef("test", "account", id, "store")})
	}
	return list
}

// mountExceptBlocked mounts host for every object but the one named "blocked", whose
// mount never finishes.
func mountExceptBlocked(host *SOHost) MountListedObject {
	return func(ctx context.Context, ref *SharedObjectRef, _ func()) (SharedObject, func(), error) {
		if ref.GetProviderResourceRef().GetId() == "blocked" {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		return &hostedObject{host: host}, func() {}, nil
	}
}

// admitsReader reports whether host's config lets reader read state.
func admitsReader(ctx context.Context, host *SOHost, reader peer.ID) bool {
	state, err := host.GetHostState(ctx)
	return err != nil || CanReadState(state.GetConfig().GetParticipantRole(reader.String()))
}

// watchListed runs WatchListedParticipants until the test ends. It returns a
// function that waits until a report finds that admitted no longer holds.
func watchListed(t *testing.T, ctx context.Context, list *SharedObjectList, mount MountListedObject, admitted func() bool) (awaitRemoval func()) {
	// Check admission during each report, as a transport does.
	t.Helper()
	watchCtx, cancel := context.WithCancel(ctx)
	removed, watched := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(watched)
		_ = WatchListedParticipants(watchCtx, ccontainer.NewCContainer(list), mount, func() {
			if !admitted() {
				select {
				case removed <- struct{}{}:
				default:
				}
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-watched
	})

	// Wait for the first report that finds the removal.
	return func() {
		t.Helper()
		select {
		case <-removed:
		case <-ctx.Done():
			t.Fatal("the watch did not report the removal")
		}
	}
}

// TestWatchListedParticipantsReportsChangeDuringMount verifies that the watch
// reports a member removed after the caller authorized them and before the watch
// read the object's config.
func TestWatchListedParticipantsReportsChangeDuringMount(t *testing.T) {
	// Host an object that admits one reader.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host, list := newReaderHost(ctx, peers[0].GetPeerID(), reader), listObjects(mockSharedObjectID)
	mount := func(context.Context, *SharedObjectRef, func()) (SharedObject, func(), error) {
		return &hostedObject{host: host}, func() {}, nil
	}
	if err := AuthorizeListedParticipant(ctx, list, mount, reader); err != nil {
		t.Fatal(err)
	}

	// Remove the reader while the watch mounts the object. The report must come
	// without another change.
	awaitRemoval := watchListed(t, ctx, list, func(ctx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error) {
		if err := removeReader(ctx, host); err != nil {
			return nil, nil, err
		}
		return mount(ctx, ref, released)
	}, func() bool {
		return AuthorizeListedParticipant(ctx, list, mount, reader) != ErrNotListedParticipant
	})
	awaitRemoval()
}

// TestWatchListedParticipantsFollowsRestartedMount verifies that the watch
// mounts an object again after its mount ends, and reports a member removed
// from the object's new host.
func TestWatchListedParticipantsFollowsRestartedMount(t *testing.T) {
	// Give each mount its own host, as a restarted object has.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	var current atomic.Pointer[SOHost]
	ends := make(chan func(), 4)
	awaitRemoval := watchListed(t, ctx, listObjects(mockSharedObjectID), func(_ context.Context, _ *SharedObjectRef, released func()) (SharedObject, func(), error) {
		host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
		current.Store(host)
		ends <- released
		return &hostedObject{host: host}, func() {}, nil
	}, func() bool {
		host := current.Load()
		return host == nil || admitsReader(ctx, host, reader)
	})

	// End the first mount and remove the reader from the second.
	(<-ends)()
	select {
	case <-ends:
	case <-ctx.Done():
		t.Fatal("the watch did not mount the object again")
	}
	if err := removeReader(ctx, current.Load()); err != nil {
		t.Fatal(err)
	}
	awaitRemoval()
}

// TestWatchListedParticipantsSkipsBlockedMount verifies that an object that
// never finishes mounting does not keep the watch from reporting a change of
// the object listed after it.
func TestWatchListedParticipantsSkipsBlockedMount(t *testing.T) {
	// Block every mount of the first listed object.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
	mounted := make(chan struct{}, 1)
	mount := mountExceptBlocked(host)
	awaitRemoval := watchListed(t, ctx, listObjects("blocked", mockSharedObjectID), func(ctx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error) {
		so, release, err := mount(ctx, ref, released)
		if err == nil {
			mounted <- struct{}{}
		}
		return so, release, err
	}, func() bool { return admitsReader(ctx, host, reader) })

	// Remove the reader from the other object once the watch mounts it.
	select {
	case <-mounted:
	case <-ctx.Done():
		t.Fatal("the blocked object kept the watch from mounting the other")
	}
	if err := removeReader(ctx, host); err != nil {
		t.Fatal(err)
	}
	awaitRemoval()
}

// TestAuthorizeListedParticipantSkipsBlockedMount verifies that an object that
// never finishes mounting does not delay admission by the object listed after
// it.
func TestAuthorizeListedParticipantSkipsBlockedMount(t *testing.T) {
	// Admit the reader to the second object only.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
	if err := AuthorizeListedParticipant(ctx, listObjects("blocked", mockSharedObjectID), mountExceptBlocked(host), reader); err != nil {
		t.Fatal(err)
	}
}

// TestAuthorizeListedParticipantRefusesPastBlockedMount verifies that an object
// that never finishes mounting does not keep a removed member's link forever.
func TestAuthorizeListedParticipantRefusesPastBlockedMount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Remove the reader from the only object that mounts.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		reader := peers[1].GetPeerID()
		host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
		if err := removeReader(ctx, host); err != nil {
			t.Fatal(err)
		}

		// Require a refusal once the wait for the blocked object ends.
		list, start := listObjects("blocked", mockSharedObjectID), time.Now()
		if err := AuthorizeListedParticipant(ctx, list, mountExceptBlocked(host), reader); err != ErrNotListedParticipant {
			t.Fatalf("AuthorizeListedParticipant = %v, want %v", err, ErrNotListedParticipant)
		}
		if waited := time.Since(start); waited != listedAnswerWait {
			t.Fatalf("waited %v for the blocked object, want %v", waited, listedAnswerWait)
		}
	})
}

// TestWatchListedParticipantsRemountsSoon verifies that a mount that worked
// starts the retry waits over, so an object that ends often is never left
// unwatched for long.
func TestWatchListedParticipantsRemountsSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Watch an object whose mounts the test ends.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		host := newReaderHost(ctx, peers[0].GetPeerID(), peers[1].GetPeerID())
		ends := make(chan func(), 1)
		watchListed(t, ctx, listObjects(mockSharedObjectID), func(_ context.Context, _ *SharedObjectRef, released func()) (SharedObject, func(), error) {
			ends <- released
			return &hostedObject{host: host}, func() {}, nil
		}, func() bool { return true })

		// End ten mounts. Without the reset the later waits exceed 10 seconds.
		end := <-ends
		for i := range 10 {
			synctest.Wait()
			start := time.Now()
			end()
			end = <-ends
			if waited := time.Since(start); waited > 2*time.Second {
				t.Fatalf("mount %d came after %v", i, waited)
			}
		}
	})
}

// TestWatchListedParticipantsRemountsOnListChange verifies that a list change
// mounts an object again even when its mount never reported its end.
func TestWatchListedParticipantsRemountsOnListChange(t *testing.T) {
	// Watch one object and count its mounts and releases.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	host := newReaderHost(ctx, peers[0].GetPeerID(), peers[1].GetPeerID())
	mounts, held := make(chan struct{}, 4), atomic.Int32{}
	lists := ccontainer.NewCContainer(listObjects(mockSharedObjectID))
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	watched := make(chan error, 1)
	go func() {
		watched <- WatchListedParticipants(watchCtx, lists, func(context.Context, *SharedObjectRef, func()) (SharedObject, func(), error) {
			held.Add(1)
			mounts <- struct{}{}
			return &hostedObject{host: host}, func() { held.Add(-1) }, nil
		}, func() {})
	}()

	// Change the list and require another mount.
	for range 2 {
		select {
		case <-mounts:
		case <-ctx.Done():
			t.Fatal("the watch did not mount the object")
		}
		lists.SetValue(listObjects(mockSharedObjectID))
	}

	// Require every mount released by the time the watch returns.
	stop()
	<-watched
	if n := held.Load(); n != 0 {
		t.Fatalf("the watch returned with %d mounts held", n)
	}
}
