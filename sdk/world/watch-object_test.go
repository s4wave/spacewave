package s4wave_world

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// errWatchDone ends a watch after its last scripted revision.
var errWatchDone = errors.New("no more revisions")

// revisionObject is an object that advances through a fixed number of revisions.
type revisionObject struct {
	world.ObjectState
	// rev is the current revision and last the final one.
	rev, last uint64
}

// GetRootRef returns the current revision.
func (o *revisionObject) GetRootRef(context.Context) (*bucket.ObjectRef, uint64, error) {
	return nil, o.rev, nil
}

// WaitRev advances to the next revision, or ends the watch after the last.
func (o *revisionObject) WaitRev(_ context.Context, rev uint64, _ bool) (uint64, error) {
	if rev > o.last {
		return 0, errWatchDone
	}
	o.rev = rev
	return rev, nil
}

// revisionWorld holds one object.
type revisionWorld struct {
	world.WorldState
	// obj is the object every key finds.
	obj *revisionObject
}

// GetObject returns the object.
func (w *revisionWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return w.obj, true, nil
}

// TestWatchWorldObjectFirstRead checks that the first read counts as a change
// even when the object holds no value yet.
func TestWatchWorldObjectFirstRead(t *testing.T) {
	// Read nothing twice, then a value twice.
	obj := &revisionObject{rev: 1, last: 4}
	values := map[uint64]*ObjectBody{3: {ObjectKey: "a"}, 4: {ObjectKey: "a"}}
	var got []bool
	err := WatchWorldObject(t.Context(), &revisionWorld{obj: obj}, "a",
		func(context.Context, world.ObjectState) (*ObjectBody, error) { return values[obj.rev], nil },
		func(_ *ObjectBody, changed bool) error {
			got = append(got, changed)
			return nil
		})
	if !errors.Is(err, errWatchDone) {
		t.Fatal(err)
	}

	// Only the first read and the first value are changes.
	if want := []bool{true, false, true, false}; !slices.Equal(got, want) {
		t.Fatalf("changed = %v, want %v", got, want)
	}
}
