package sobject

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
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

// newListed answers for the objects of list, as an account does.
func newListed(list *SharedObjectList, mount MountListedObject) *ListedParticipants {
	return NewListedParticipants(ccontainer.NewCContainer(list), mount)
}

// runWatch runs the watch of listed until the test ends, and calls changed for
// each report.
func runWatch(t *testing.T, ctx context.Context, listed *ListedParticipants, changed func()) {
	t.Helper()
	watchCtx, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		_ = listed.Watch(watchCtx, changed)
	}()
	t.Cleanup(func() {
		cancel()
		<-watched
	})
}

// watchRemoval runs the watch of listed. It returns a function that waits until
// a report finds that listed refuses remote, as a transport's recheck does.
func watchRemoval(t *testing.T, ctx context.Context, listed *ListedParticipants, remote peer.ID) (awaitRemoval func()) {
	t.Helper()
	removed := make(chan struct{}, 1)
	var admitted atomic.Bool
	runWatch(t, ctx, listed, func() {
		if admitted.Load() && listed.AuthorizeParticipant(ctx, remote) != nil {
			select {
			case removed <- struct{}{}:
			default:
			}
		}
	})

	// Count refusals only once remote was admitted.
	awaitAdmission(t, ctx, listed, remote)
	admitted.Store(true)
	return func() {
		t.Helper()
		select {
		case <-removed:
		case <-ctx.Done():
			t.Fatal("no report found the removal")
		}
	}
}

// awaitAdmission waits until listed admits remote.
func awaitAdmission(t *testing.T, ctx context.Context, listed *ListedParticipants, remote peer.ID) {
	t.Helper()
	if err := listed.AwaitParticipant(ctx, "", remote); err != nil {
		t.Fatal(err)
	}
	if err := listed.AuthorizeParticipant(ctx, remote); err != nil {
		t.Fatal(err)
	}
}

// TestListedParticipantsRoles verifies that each question asks for the right
// role and the right object.
func TestListedParticipantsRoles(t *testing.T) {
	// List one object with an owner and a reader.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 3)
	owner, reader, stranger := peers[0].GetPeerID(), peers[1].GetPeerID(), peers[2].GetPeerID()
	listed := newListed(listObjects(mockSharedObjectID), mountExceptBlocked(newReaderHost(ctx, owner, reader)))

	// Nobody is admitted before the first read.
	if err := listed.AuthorizeParticipant(ctx, reader); err != ErrNotListedParticipant {
		t.Fatalf("before the first read = %v, want a refusal", err)
	}
	runWatch(t, ctx, listed, func() {})
	awaitAdmission(t, ctx, listed, reader)

	// Compare each answer.
	for _, tc := range []struct {
		name  string
		err   error
		admit bool
	}{
		{"a reader of the object", listed.AuthorizeReader(ctx, mockSharedObjectID, reader), true},
		{"a reader who asks to write", listed.AuthorizeWriter(ctx, mockSharedObjectID, reader), false},
		{"the owner who asks to write", listed.AuthorizeWriter(ctx, mockSharedObjectID, owner), true},
		{"a reader of an object not listed", listed.AuthorizeReader(ctx, "other", reader), false},
		{"a reader of no object", listed.AuthorizeReader(ctx, "", reader), false},
		{"a stranger", listed.AuthorizeParticipant(ctx, stranger), false},
	} {
		if (tc.err == nil) != tc.admit {
			t.Errorf("%s: %v, want admitted = %v", tc.name, tc.err, tc.admit)
		}
	}
}

// TestListedParticipantsReportsChangeDuringMount verifies that a participant
// removed while the object mounts is never admitted, without another change.
func TestListedParticipantsReportsChangeDuringMount(t *testing.T) {
	// Remove the reader while the watch mounts the object.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
	listed := newListed(listObjects(mockSharedObjectID), func(context.Context, *SharedObjectRef, func()) (SharedObject, func(), error) {
		if err := removeReader(ctx, host); err != nil {
			return nil, nil, err
		}
		return &hostedObject{host: host}, func() {}, nil
	})
	runWatch(t, ctx, listed, func() {})
	if err := listed.AwaitParticipant(ctx, "", reader); err != nil {
		t.Fatal(err)
	}
	if err := listed.AuthorizeParticipant(ctx, reader); err != ErrNotListedParticipant {
		t.Fatalf("removed reader = %v, want a refusal", err)
	}
}

// TestListedParticipantsRestart ends an object's mount while its next mount is
// held back. The last config answers meanwhile, and the next mount's config
// answers after it.
func TestListedParticipantsRestart(t *testing.T) {
	// Give each mount its own host, as a restarted object has, and hold back
	// every mount after the first.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	peers := createMockPeers(t, 3)
	owner, reader, stranger := peers[0].GetPeerID(), peers[1].GetPeerID(), peers[2].GetPeerID()
	ends := make(chan func(), 4)
	mounting := make(chan struct{}, 4)
	resume := make(chan struct{})
	var mounts atomic.Int32
	listed := newListed(listObjects("blocked", mockSharedObjectID), func(mountCtx context.Context, ref *SharedObjectRef, released func()) (SharedObject, func(), error) {
		// Never finish the first listed object.
		if ref.GetProviderResourceRef().GetId() == "blocked" {
			<-mountCtx.Done()
			return nil, nil, mountCtx.Err()
		}

		// Remove the reader before the second mount reads the object.
		host := newReaderHost(ctx, owner, reader)
		if mounts.Add(1) > 1 {
			mounting <- struct{}{}
			select {
			case <-resume:
			case <-mountCtx.Done():
				return nil, nil, mountCtx.Err()
			}
			if err := removeReader(ctx, host); err != nil {
				return nil, nil, err
			}
		}
		ends <- released
		return &hostedObject{host: host}, func() {}, nil
	})
	awaitRemoval := watchRemoval(t, ctx, listed, reader)

	// End the mount. The reader keeps its admission while the object mounts
	// again, and a stranger is refused without a wait.
	(<-ends)()
	select {
	case <-mounting:
	case <-ctx.Done():
		t.Fatal("the watch did not mount the object again")
	}
	if err := listed.AuthorizeParticipant(ctx, reader); err != nil {
		t.Fatalf("a restart refused a participant: %v", err)
	}
	if err := listed.AuthorizeParticipant(ctx, stranger); err != ErrNotListedParticipant {
		t.Fatalf("stranger during the restart = %v, want a refusal", err)
	}

	// The next mount reports the removal it missed.
	close(resume)
	awaitRemoval()
}

// TestListedParticipantsRemovalBesideBlockedObject removes a reader while
// another listed object never finishes mounting. The report must find the
// refusal, which used to wait for that object.
func TestListedParticipantsRemovalBesideBlockedObject(t *testing.T) {
	// Admit the reader to the second object only.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
	listed := newListed(listObjects("blocked", mockSharedObjectID), mountExceptBlocked(host))
	awaitRemoval := watchRemoval(t, ctx, listed, reader)

	// Remove the reader. The answer changes at once and the report follows.
	if err := removeReader(ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := listed.AuthorizeParticipant(ctx, reader); err != ErrNotListedParticipant {
		t.Fatalf("removed reader = %v, want a refusal", err)
	}
	awaitRemoval()

	// A new admission still waits for the object that nobody has read.
	waitCtx, stopWait := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stopWait()
	if err := listed.AwaitParticipant(waitCtx, "", reader); err == nil {
		t.Fatal("the wait ended before every object was read")
	}
}

// TestListedParticipantsFailedMount verifies that an object whose mount fails
// admits nobody, also when it admitted a reader before.
func TestListedParticipantsFailedMount(t *testing.T) {
	// Fail every mount after the first.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	ends := make(chan func(), 1)
	var mounts atomic.Int32
	listed := newListed(listObjects(mockSharedObjectID), func(_ context.Context, _ *SharedObjectRef, released func()) (SharedObject, func(), error) {
		if mounts.Add(1) > 1 {
			return nil, nil, errors.New("the object is gone")
		}
		ends <- released
		return &hostedObject{host: newReaderHost(ctx, peers[0].GetPeerID(), reader)}, func() {}, nil
	})
	awaitRemoval := watchRemoval(t, ctx, listed, reader)
	(<-ends)()
	awaitRemoval()
}

// TestListedParticipantsUnlistedObject verifies that dropping an object from the
// list refuses its participants.
func TestListedParticipantsUnlistedObject(t *testing.T) {
	// List the object, then empty the list.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	lists := ccontainer.NewCContainer(listObjects(mockSharedObjectID))
	listed := NewListedParticipants(lists, mountExceptBlocked(newReaderHost(ctx, peers[0].GetPeerID(), reader)))
	awaitRemoval := watchRemoval(t, ctx, listed, reader)
	lists.SetValue(listObjects())
	awaitRemoval()
}

// TestListedParticipantsRemountsSoon verifies that a mount that worked starts
// the retry waits over, so an object that ends often is never left unwatched
// for long.
func TestListedParticipantsRemountsSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Watch an object whose mounts the test ends.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		host := newReaderHost(ctx, peers[0].GetPeerID(), peers[1].GetPeerID())
		ends := make(chan func(), 1)
		listed := newListed(listObjects(mockSharedObjectID), func(_ context.Context, _ *SharedObjectRef, released func()) (SharedObject, func(), error) {
			ends <- released
			return &hostedObject{host: host}, func() {}, nil
		})
		runWatch(t, ctx, listed, func() {})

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

// TestListedParticipantsRemountsOnListChange verifies that a list change
// releases an object and mounts it again even when its mount never reported its
// end, that the reader keeps its admission meanwhile, and that Watch releases
// every mount before it returns.
func TestListedParticipantsRemountsOnListChange(t *testing.T) {
	// Watch one object and count its mounts and releases.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := createMockPeers(t, 2)
	reader := peers[1].GetPeerID()
	host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
	mounts, held := make(chan int32, 4), atomic.Int32{}
	lists := ccontainer.NewCContainer(listObjects(mockSharedObjectID))
	listed := NewListedParticipants(lists, func(context.Context, *SharedObjectRef, func()) (SharedObject, func(), error) {
		mounts <- held.Add(1)
		return &hostedObject{host: host}, func() { held.Add(-1) }, nil
	})
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	watched := make(chan error, 1)
	go func() { watched <- listed.Watch(watchCtx, func() {}) }()
	awaitAdmission(t, ctx, listed, reader)

	// Change the list and require another mount after the release.
	for i := range 3 {
		select {
		case n := <-mounts:
			if n != 1 {
				t.Fatalf("mount %d began while another was held", i)
			}
		case <-ctx.Done():
			t.Fatal("the watch did not mount the object")
		}
		if err := listed.AuthorizeParticipant(ctx, reader); err != nil {
			t.Fatalf("a list change refused a participant: %v", err)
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

// TestListedParticipantsWaitEnds verifies that a new admission waits for an
// object that never finishes mounting only until the bound, without an error.
func TestListedParticipantsWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// List an object that never mounts beside one that admits the owner only.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		reader := peers[1].GetPeerID()
		host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
		if err := removeReader(ctx, host); err != nil {
			t.Fatal(err)
		}
		listed := newListed(listObjects("blocked", mockSharedObjectID), mountExceptBlocked(host))
		runWatch(t, ctx, listed, func() {})

		// Require the wait to end at the bound, and a refusal after it.
		start := time.Now()
		if err := listed.AwaitParticipant(ctx, "", reader); err != nil {
			t.Fatal(err)
		}
		if waited := time.Since(start); waited != listedAnswerWait {
			t.Fatalf("waited %v for the blocked object, want %v", waited, listedAnswerWait)
		}
		if err := listed.AuthorizeParticipant(ctx, reader); err != ErrNotListedParticipant {
			t.Fatalf("removed reader = %v, want a refusal", err)
		}
	})
}

// TestListedParticipantsPendingRemountExpires verifies that an object that never
// finishes mounting again stops admitting a reader at the bound, which a list
// change in the meantime does not extend.
func TestListedParticipantsPendingRemountExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Finish only the first mount of the object.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		reader := peers[1].GetPeerID()
		host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
		ends := make(chan func(), 1)
		var mounts atomic.Int32
		lists := ccontainer.NewCContainer(listObjects(mockSharedObjectID))
		listed := NewListedParticipants(lists, func(mountCtx context.Context, _ *SharedObjectRef, released func()) (SharedObject, func(), error) {
			if mounts.Add(1) > 1 {
				<-mountCtx.Done()
				return nil, nil, mountCtx.Err()
			}
			ends <- released
			return &hostedObject{host: host}, func() {}, nil
		})
		awaitRemoval := watchRemoval(t, ctx, listed, reader)

		// End the mount, then change the list halfway to the bound.
		start := time.Now()
		(<-ends)()
		time.Sleep(listedRemountWait / 2)
		lists.SetValue(listObjects(mockSharedObjectID, "blocked"))
		synctest.Wait()
		if err := listed.AuthorizeParticipant(ctx, reader); err != nil {
			t.Fatalf("a restart refused a participant before the bound: %v", err)
		}

		// The report at the bound finds the refusal.
		awaitRemoval()
		if waited := time.Since(start); waited != listedRemountWait {
			t.Fatalf("the reader stayed admitted for %v, want %v", waited, listedRemountWait)
		}
	})
}

// TestListedParticipantsWaitsForList verifies that a new admission waits for a
// list that is still loading.
func TestListedParticipantsWaitsForList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start the wait before the list arrives.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		peers := createMockPeers(t, 2)
		reader := peers[1].GetPeerID()
		host := newReaderHost(ctx, peers[0].GetPeerID(), reader)
		lists := ccontainer.NewCContainer[*SharedObjectList](nil)
		listed := NewListedParticipants(lists, mountExceptBlocked(host))
		runWatch(t, ctx, listed, func() {})
		time.AfterFunc(time.Second, func() { lists.SetValue(listObjects(mockSharedObjectID)) })

		// The wait ends once the list and its object were read.
		if err := listed.AwaitParticipant(ctx, "", reader); err != nil {
			t.Fatal(err)
		}
		if err := listed.AuthorizeParticipant(ctx, reader); err != nil {
			t.Fatalf("the wait ended without the list: %v", err)
		}
	})
}
