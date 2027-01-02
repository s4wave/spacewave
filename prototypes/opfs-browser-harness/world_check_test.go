//go:build !js

package opfsbrowserharness

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	world "github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// countingWorld counts the object handles it hands out and gets back.
type countingWorld struct {
	world.WorldState
	// held is the number of handles not released yet.
	held int
}

// CreateObject creates the object and counts the returned handle.
func (w *countingWorld) CreateObject(ctx context.Context, key string, ref *bucket.ObjectRef) (world.ObjectState, error) {
	obj, err := w.WorldState.CreateObject(ctx, key, ref)
	if err != nil {
		return nil, err
	}
	w.held++
	return &countedObject{ObjectState: obj, world: w}, nil
}

// countedObject is an object handle that reports its release.
type countedObject struct {
	world.ObjectState
	// world is the state that counts the handle.
	world *countingWorld
}

// Release releases the handle and uncounts it.
func (o *countedObject) Release() {
	o.world.held--
	world.ReleaseObjectState(o.ObjectState)
}

func TestCheckWorldReleasesCreatedObjects(t *testing.T) {
	tb := world_testbed.MustDefault(t, t.Context())
	ws := &countingWorld{WorldState: tb.WorldState}
	if err := CheckWorld(t.Context(), ws); err != nil {
		t.Fatal(err)
	}
	if ws.held != 0 {
		t.Fatalf("CheckWorld kept %d object handles", ws.held)
	}
}
