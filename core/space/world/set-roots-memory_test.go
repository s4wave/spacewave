//go:build !goscript

package space_world_test

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
)

// TestCheckpointsForgetStoredPages writes one object per operation in turn
// over many objects, so every World shares most of its pages with the Worlds
// around it, on a Volume that frees what nothing holds. Once each checkpoint
// installs, memory keeps only pages of the few operations around it, however
// many pages the World gathered, and the store gains only new ones. A snapshot
// opened between two checkpoints, whose World no checkpoint stored, still
// reads whole after the checkpoints that replaced its pages and a collection.
// It takes over a minute under GoScript to check when the shared Go code frees
// memory, so it runs only under Go.
func TestCheckpointsForgetStoredPages(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, countOnly: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()

	// Drop the changelog, whose entries would land every replaced page, and
	// create the objects over many pages.
	const objects = 3000
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		if _, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", &space_world.SpaceSettings{}, true, time.Now()); err != nil {
			return err
		}
		for i := range objects {
			obj, err := ws.CreateObject(ctx, "object-"+strconv.Itoa(i), nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// write commits one operation that sets object i's body to msg.
	write := func(i int, msg string) {
		t.Helper()
		key := "object-" + strconv.Itoa(i)
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
				bcs.ClearAllRefs()
				bcs.SetBlock(&block_mock.Example{Msg: msg}, true)
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(ws world.WorldState, i int) string {
		t.Helper()
		var msg string
		if _, _, err := world.AccessWorldObject(ctx, ws, "object-"+strconv.Itoa(i), false, func(bcs *block.Cursor) error {
			blk, err := block.UnmarshalBlock[block_mock.Example](ctx, bcs)
			msg = blk.GetMsg()
			return err
		}); err != nil {
			t.Fatalf("read object %d: %v", i, err)
		}
		return msg
	}

	// Write rounds a little longer than a checkpoint, so operations follow
	// each checkpoint, spread over the objects, and hold a snapshot of the
	// first round's last World.
	const perRound, stride = sobject.MinCheckpointOperations + 5, 97
	n := 0
	var snap world.Tx
	var kept []int
	for round := range 20 {
		height := checkpointHeight(ctx, t, f.space(t))
		for range perRound {
			write(n*stride%objects, "write "+strconv.Itoa(n))
			n++
		}
		waitCheckpointAbove(ctx, t, f.space(t), height)
		if round == 0 {
			var err error
			if snap, err = eng.NewTransaction(ctx, false); err != nil {
				t.Fatal(err)
			}
			defer snap.Discard()
		}
		f.collect(t)
		kept = append(kept, adapterOf(ctx, t, eng).KeptPages().KeptBytes())
	}

	// Memory holds the few pages of each operation above the checkpoint, never
	// the stored pages the World still uses.
	t.Logf("kept bytes after each round: %v", kept)
	if most, limit := slices.Max(kept), 4096*sobject.MinCheckpointOperations; most > limit {
		t.Fatalf("the adapter kept %d bytes after a round, want at most %d", most, limit)
	}

	// The snapshot reads its World, and the head reads the last writes.
	for i := range perRound {
		if got, want := read(snap, i*stride%objects), "write "+strconv.Itoa(i); got != want {
			t.Fatalf("the snapshot reads %q after write %d, want %q", got, i, want)
		}
	}
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		for i := range n {
			if got, want := read(ws, i*stride%objects), "write "+strconv.Itoa(i); got != want {
				t.Fatalf("the head reads %q after write %d, want %q", got, i, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestMemoryPinKeepsReplacedRoot replaces an object's root, then checkpoints
// and collects. A memory pin a reader took on the replaced root keeps its
// blocks readable, though no World holds them and the store never gains them,
// and they leave memory after the release. Without a pin they are gone. It
// takes over a minute under GoScript to check when the shared Go code frees
// memory, so it runs only under Go.
func TestMemoryPinKeepsReplacedRoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	lookup := world.LookupOpSlice{optypes.LookupWorldOp, lookupRebuiltOp}.LookupOp
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: lookup}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()

	// Create two objects in a World without a changelog, whose entries would
	// store every replaced root.
	keys := []string{"pinned", "plain"}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		if _, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", &space_world.SpaceSettings{}, true, time.Now()); err != nil {
			return err
		}
		for _, key := range keys {
			obj, err := ws.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// build sets each object's root to the blob msg stands for.
	build := func(msg string) {
		t.Helper()
		for _, key := range keys {
			if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
				_, _, err := ws.ApplyWorldOp(ctx, &rebuiltOp{MockWorldOp: world_mock.NewMockWorldOp(key, key+" "+msg)}, "")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// openRoot calls fn with a transaction on ref in the World's storage.
	openRoot := func(ref *bucket.ObjectRef, fn func(*block.Transaction, *block.Cursor) error) error {
		return world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
			storage, err := ws.BuildStorageCursor(ctx)
			if err != nil {
				return err
			}
			defer storage.Release()
			cursor, err := storage.FollowRef(ctx, ref)
			if err != nil {
				return err
			}
			defer cursor.Release()
			btx, bcs := cursor.BuildTransaction(nil)
			return fn(btx, bcs)
		})
	}

	// Read each root and pin the first object's.
	build("first")
	roots := make(map[string]*bucket.ObjectRef)
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		for _, key := range keys {
			obj, err := world.MustGetObject(ctx, ws, key)
			if err != nil {
				return err
			}
			ref, _, err := obj.GetRootRef(ctx)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			roots[key] = ref.Clone()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var release func()
	if err := openRoot(roots["pinned"], func(btx *block.Transaction, bcs *block.Cursor) (err error) {
		release, err = block.PinRoot(block.WithMemoryPin(ctx), btx.GetStoreOps(), bcs.GetRef())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	defer release()

	// readable reports whether key's first blob still reads whole.
	readable := func(key string) bool {
		t.Helper()
		var got []byte
		err := openRoot(roots[key], func(_ *block.Transaction, bcs *block.Cursor) (err error) {
			got, err = blob.FetchToBytes(ctx, bcs)
			return err
		})
		if err != nil {
			t.Logf("read the replaced root of %s: %v", key, err)
			return false
		}
		return bytes.Equal(got, rebuiltBlob(key+" first"))
	}
	stored := func(key string) bool {
		t.Helper()
		exists, err := f.space(t).GetBlockStore().GetBlockExists(ctx, roots[key].GetRootRef())
		if err != nil {
			t.Fatal(err)
		}
		return exists
	}

	// pass replaces both roots over two checkpoints and collects.
	pass := func(name string) {
		t.Helper()
		for round := range 2 {
			height := checkpointHeight(ctx, t, f.space(t))
			for i := range sobject.MinCheckpointOperations {
				build(name + "-" + strconv.Itoa(round) + "-" + strconv.Itoa(i))
			}
			waitCheckpointAbove(ctx, t, f.space(t), height)
		}
		f.collect(t)
	}

	// Only the pinned root outlives the Worlds that held it, in memory alone.
	pass("held")
	if !readable("pinned") || stored("pinned") {
		t.Fatalf("the pinned root is readable %v, stored %v, want only readable", readable("pinned"), stored("pinned"))
	}
	if readable("plain") {
		t.Fatal("the unpinned root outlived the Worlds that held it")
	}

	// It leaves memory after the release.
	release()
	pass("released")
	if readable("pinned") {
		t.Fatal("the released root is still kept")
	}
}
