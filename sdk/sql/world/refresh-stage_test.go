package s4wave_sql_world

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// movingSQLWorld serves successive revisions on either side of a cursor reopen.
type movingSQLWorld struct {
	world.WorldState
	// roots holds the remaining object revisions.
	roots []*bucket.ObjectRef
	// retired marks the first stage as no longer writable.
	retired bool
}

// sqlRoot holds the revision one lookup returned.
type sqlRoot struct {
	world.ObjectState
	// ref names the root and its transform table.
	ref *bucket.ObjectRef
}

// GetRootRef returns this lookup's revision.
func (r sqlRoot) GetRootRef(context.Context) (*bucket.ObjectRef, uint64, error) {
	return r.ref.Clone(), 1, nil
}

// GetObject advances the root between refresh and restaging.
func (w *movingSQLWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	root := w.roots[0]
	if len(w.roots) > 1 {
		w.roots = w.roots[1:]
	}
	return sqlRoot{ref: root}, true, nil
}

// StageWorldState lets the test retire the original stage without retiring its replacement.
func (w *movingSQLWorld) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	stage, err := w.WorldState.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	if len(w.roots) != 2 {
		return stage, nil
	}
	return world.NewCheckedStage(stage, func(context.Context) error {
		if w.retired {
			return world.ErrStageRetired
		}
		return nil
	}), nil
}

// TestRefreshKeepsReopenedRoot checks a table change without retirement and a
// later write between the two root reads when the original stage retires.
func TestRefreshKeepsReopenedRoot(t *testing.T) {
	// Build three roots with distinct block addresses.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	root := func(name string, id uint32) *bucket.ObjectRef {
		t.Helper()
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		return &bucket.ObjectRef{RootRef: ref, TransformConfId: id}
	}

	// Change just the table ID on a live stage, and the encoding too on
	// a retired stage. In both cases the World moves again during reopen.
	for _, retired := range []bool{false, true} {
		newest := root("newest", 3)
		observed := root("observed", 2)
		if retired {
			storage, err := tb.WorldState.BuildStorageCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			observed.TransformConf = storage.GetRefWithOpArgs().GetTransformConf()
			storage.Release()
			if observed.TransformConf.GetEmpty() {
				t.Fatal("test World lacks a transform")
			}
		}
		ws := &movingSQLWorld{WorldState: tb.WorldState, roots: []*bucket.ObjectRef{root("old", 1), observed, newest}}
		db, err := NewWorldBackedSql(ctx, ws, "sql/refresh")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ws.retired = retired

		// Both the cursor and the publication base must describe the second read.
		if err := db.refreshInnerRoot(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := db.inner.GetRootNodeRef(ctx)
		if err != nil || !got.EqualsRef(newest) || !db.worldRoot.EqualsRef(newest) {
			t.Fatalf("retired %v: cursor %v, base %v, want %v: %v", retired, got, db.worldRoot, newest, err)
		}
	}
}
