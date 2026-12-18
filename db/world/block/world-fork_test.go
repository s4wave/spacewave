package world_block

import (
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// newPageTreeFixture opens a volume fixture whose head is an empty page tree
// World, and returns it with an authority and an engine on that head.
func newPageTreeFixture(t *testing.T) (*volumeFixture, *LocalAuthority, *Engine) {
	// Open a volume fixture.
	t.Helper()
	ctx := t.Context()
	f := newVolumeFixture(t)

	// Write the empty World and name it the head.
	data, err := NewWorld(WorldFormat_WORLD_FORMAT_PAGE_TREE, false).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	rootRef, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := &block.PutBatchEntry{Ref: rootRef, Data: data, RefsKnown: true}
	if err := f.store.SetRoots(ctx, []*block.PutBatchEntry{root}, []block.NamedRoot{{Name: fixtureRootName, Ref: rootRef}}); err != nil {
		t.Fatal(err)
	}

	// Open an engine on that head.
	authority := f.authority()
	return f, authority, f.openEngine(t, authority)
}

// TestDirtyForkCommitsStagedPages forks a write state that holds uncommitted
// writes on a page tree World, commits the fork and discards the state. The
// fork stages its pages in a store of its own, so its root reads whole from
// the store it was written to, with every page it references, and the
// discard of the state takes none of them away.
func TestDirtyForkCommitsStagedPages(t *testing.T) {
	for _, more := range []bool{false, true} {
		t.Run("fork writes more "+strconv.FormatBool(more), func(t *testing.T) {
			// Open a stage on the Volume's store, which holds the blocks no
			// named root reaches yet.
			ctx := t.Context()
			f, _, _ := newPageTreeFixture(t)
			store, release, err := block.OpenStage(ctx, f.store)
			if err != nil {
				t.Fatal(err)
			}
			defer release()

			// Build the helpers that write and open World states on it.
			keys := fixtureKeys("o", 300)
			var wantQuads, wantObjects []string
			write := func(ws *WorldState, from, to int, pred string) {
				t.Helper()
				for i := from; i < to; i++ {
					// Create the object on a payload block in the stage.
					payload, _, err := store.PutBlock(ctx, []byte(keys[i]), nil)
					if err != nil {
						t.Fatal(err)
					}
					obj, err := ws.CreateObject(ctx, keys[i], &bucket.ObjectRef{RootRef: payload})
					world.ReleaseObjectState(obj)
					if err != nil {
						t.Fatal(err)
					}

					// Link it to an earlier object.
					q := regenQuad(keys[i], pred, keys[(i*7+1)%(i+1)], "")
					if err := ws.SetGraphQuad(ctx, q); err != nil {
						t.Fatal(err)
					}
					wantObjects, wantQuads = append(wantObjects, keys[i]), append(wantQuads, regenQuadText(q))
				}
			}
			open := func(root *block.BlockRef, write bool) *WorldState {
				// Build a state at root that reads and writes the stage.
				t.Helper()
				btx, bcs := block.NewTransaction(store, nil, root, nil)
				ws, err := NewWorldState(ctx, f.le, write, btx, bcs, store, nil, nil, false)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(ws.Discard)
				return ws
			}

			// Seed a page tree World with trees of several pages.
			seed := open(f.worldRoot(t), true)
			write(seed, 0, 200, "<p0>")
			if err := seed.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			// Leave writes to both trees uncommitted in a write state, which
			// stages their pages. They are not part of what the fork commits.
			w := open(seed.GetRootRef(), true)
			committedObjects, committedQuads := len(wantObjects), len(wantQuads)
			write(w, 200, 260, "<p9>")
			wantObjects, wantQuads = wantObjects[:committedObjects], wantQuads[:committedQuads]

			// Fork the dirty state. The fork starts at the root the state last
			// committed, and the state keeps its own writes.
			forked, err := w.Fork(ctx)
			if err != nil {
				t.Fatal(err)
			}
			fork := forked.(*WorldState)
			defer fork.Discard()
			fixtureHas(t, fork, keys[259], false)
			fixtureHas(t, w, keys[259], true)

			// Write more on the fork when asked.
			if more {
				write(fork, 260, 300, "<p8>")
			}

			// Commit the fork, then discard the state it came from.
			if err := fork.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			forkRoot := fork.GetRootRef()
			w.Discard()

			// Read the fork's root from the Volume's store alone.
			ws := open(forkRoot, false)
			found, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", "", ""), 0)
			if err != nil {
				t.Fatal(err)
			}
			var quads, objects []string
			for _, q := range found {
				quads = append(quads, regenQuadText(q))
			}
			it := ws.IterateObjects(ctx, "", false)
			for it.Next() {
				objects = append(objects, it.Key())
			}
			if err := it.Err(); err != nil {
				t.Fatal(err)
			}
			it.Close()

			// The root holds exactly the committed, staged and forked writes.
			slices.Sort(quads)
			slices.Sort(objects)
			slices.Sort(wantQuads)
			slices.Sort(wantObjects)
			if !slices.Equal(quads, wantQuads) || !slices.Equal(objects, wantObjects) {
				t.Fatalf("fork root holds %d quads and %d objects, want %d and %d", len(quads), len(objects), len(wantQuads), len(wantObjects))
			}
		})
	}
}
