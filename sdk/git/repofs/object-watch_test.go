package repofs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// revObject is an object with only a revision.
type revObject struct {
	world.ObjectState
	// rootRef returns the revision of GetRootRef when set.
	rootRef func() (uint64, error)
	// bcast guards rev.
	bcast broadcast.Broadcast
	// rev is the revision of the object.
	rev uint64
}

// GetRootRef returns the revision.
func (o *revObject) GetRootRef(context.Context) (*bucket.ObjectRef, uint64, error) {
	if o.rootRef != nil {
		rev, err := o.rootRef()
		return nil, rev, err
	}
	var rev uint64
	o.bcast.HoldLock(func(func(), func() <-chan struct{}) { rev = o.rev })
	return nil, rev, nil
}

// WaitRev waits until the object has the revision.
func (o *revObject) WaitRev(ctx context.Context, rev uint64, _ bool) (uint64, error) {
	var got uint64
	err := o.bcast.Wait(ctx, func(func(), func() <-chan struct{}) (bool, error) {
		got = o.rev
		return got >= rev, nil
	})
	return got, err
}

// advance adds a revision.
func (o *revObject) advance() {
	o.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		o.rev++
		broadcast()
	})
}

// TestObjectWatchReplacedCallback checks that a callback registered while the
// last one is released still learns of changes.
func TestObjectWatchReplacedCallback(t *testing.T) {
	// Watch an object.
	obj := &revObject{rev: 1}
	watch := newObjectWatch(t.Context(), obj)
	defer watch.close()
	release := watch.AddDotGitChangeCb(func() {})
	for i := range 5000 {
		// Release the only callback beside the registration of the next.
		released := make(chan struct{})
		go func() {
			defer close(released)
			release()
		}()
		changed := make(chan struct{}, 8)
		next := watch.AddDotGitChangeCb(func() { changed <- struct{}{} })
		<-released

		// The next callback sees a change.
		obj.advance()
		select {
		case <-changed:
		case <-time.After(10 * time.Second):
			t.Fatalf("round %d: the callback was not called", i)
		}
		release = next
	}
	release()
}

// TestObjectWatchFailedStart checks that every callback is invalidated when the
// watch cannot read the object, not only the one that started it.
func TestObjectWatchFailedStart(t *testing.T) {
	// Fail the first registration while a second one joins it.
	joined := make(chan struct{})
	started := make(chan struct{})
	obj := &revObject{rootRef: func() (uint64, error) {
		close(started)
		<-joined
		return 0, errors.New("read failed")
	}}
	watch := newObjectWatch(t.Context(), obj)
	defer watch.close()
	calls := make(chan string, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watch.AddDotGitChangeCb(func() { calls <- "first" })()
	}()
	<-started
	release := watch.AddDotGitChangeCb(func() { calls <- "second" })
	defer release()
	close(joined)
	<-done

	// Both callbacks ran, in order.
	for _, want := range []string{"first", "second"} {
		select {
		case got := <-calls:
			if got != want {
				t.Fatalf("called %s, want %s", got, want)
			}
		default:
			t.Fatalf("the %s callback was not called", want)
		}
	}
}
