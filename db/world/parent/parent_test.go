package world_parent_test

import (
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestSetObjectParentClears checks that an empty parent key clears the parent
// with and without reset.
func TestSetObjectParentClears(t *testing.T) {
	// Create a child and its parent.
	ctx := t.Context()
	ws := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false)).WorldState
	for _, key := range []string{"child", "parent"} {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Set the parent, then clear it.
	for _, reset := range []bool{true, false} {
		for _, parent := range []string{"parent", ""} {
			if err := world_parent.SetObjectParent(ctx, ws, "child", parent, reset); err != nil {
				t.Fatal(err)
			}
			got, err := world_parent.GetObjectParent(ctx, ws, "child")
			if err != nil {
				t.Fatal(err)
			}
			if got != parent {
				t.Errorf("parent after setting %q with reset %v = %q", parent, reset, got)
			}
		}
	}
}
