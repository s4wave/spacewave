package world_block

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/world"
)

// TestChangeLogSegmentsBoundHistory checks that the changelog retains the
// current and previous segments, contiguous from the head.
func TestChangeLogSegmentsBoundHistory(t *testing.T) {
	// Alternate object creation and deletion so each change is its own entry.
	ctx := t.Context()
	ws, cursor, cleanup := newTestWorld(t, ctx)
	defer cleanup()
	ref := writeTestBlock(t, ctx, cursor, "body")
	for i := range ChangeLogSegmentLen * 3 / 2 {
		key := "obj-" + strconv.Itoa(i)
		obj, err := ws.CreateObject(ctx, key, ref)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ws.DeleteObject(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The history starts at the first entry of the previous segment.
	root, err := ws.GetRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	head := root.GetLastChange().GetSeqno()
	if head <= 2*ChangeLogSegmentLen {
		t.Fatalf("head seqno %d does not span three segments", head)
	}
	oldest := (head-1)/ChangeLogSegmentLen*ChangeLogSegmentLen + 1 - ChangeLogSegmentLen

	// Read the whole history and require every seqno from the head down.
	entries, err := ReadChangeLogEntriesFromCursor(ctx, ws.bcs, ChangeLogReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := uint64(len(entries)), head-oldest+1; got != want {
		t.Fatalf("read %d entries, want %d", got, want)
	}
	for i, entry := range entries {
		if entry.Seqno != head-uint64(i) || len(entry.Changes) == 0 {
			t.Fatalf("entry %d has seqno %d and %d changes", i, entry.Seqno, len(entry.Changes))
		}
	}

	// A cursor inside the previous segment reads only the newer entries.
	after := oldest + 10
	entries, err = ReadChangeLogEntriesFromCursor(ctx, ws.bcs, ChangeLogReadOptions{AfterSeqno: after})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := uint64(len(entries)), head-after; got != want {
		t.Fatalf("read %d entries after %d, want %d", got, after, want)
	}
}

// TestChangeLogRebuiltRootLinksNoObject checks that a root set or created
// under world.WithRebuiltRoot logs the object's new revision as
// WorldChange_OBJECT_REBUILD with zero block references, and that an ordinary
// set after it links both Object blocks.
func TestChangeLogRebuiltRootLinksNoObject(t *testing.T) {
	// Create an object, set a rebuilt root, set an ordinary one, and create an
	// object directly with a non-empty rebuilt root.
	ctx := t.Context()
	ws, cursor, cleanup := newTestWorld(t, ctx)
	defer cleanup()
	obj, err := ws.CreateObject(ctx, "rebuilt", writeTestBlock(t, ctx, cursor, "first"))
	defer world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := obj.SetRootRef(world.WithRebuiltRoot(ctx), writeTestBlock(t, ctx, cursor, "second"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := obj.SetRootRef(ctx, writeTestBlock(t, ctx, cursor, "third"), nil); err != nil {
		t.Fatal(err)
	}
	created, err := ws.CreateObject(world.WithRebuiltRoot(ctx), "rebuilt-created", writeTestBlock(t, ctx, cursor, "created"))
	world.ReleaseObjectState(created)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Read the changes back, newest first.
	entries, err := ReadChangeLogEntriesFromCursor(ctx, ws.bcs, ChangeLogReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var changes []*WorldChange
	for _, entry := range entries {
		changes = append(changes, entry.Changes...)
	}
	if len(changes) != 4 {
		t.Fatalf("the changelog holds %d changes, want 4", len(changes))
	}

	// Require both rebuilt entries to carry no block references.
	for _, tc := range []struct {
		name   string
		change *WorldChange
		key    string
		rev    uint64
	}{
		{"created", changes[0], "rebuilt-created", 1},
		{"set", changes[2], "rebuilt", rev},
	} {
		c := tc.change
		if c.GetChangeType() != WorldChangeType_WorldChange_OBJECT_REBUILD ||
			c.GetKey() != tc.key || c.GetObjectRev() != tc.rev ||
			!c.GetObjectRef().GetEmpty() || !c.GetPrevObjectRef().GetEmpty() {
			t.Fatalf("%s rebuilt root is logged as %v", tc.name, c)
		}
		refs, err := c.GetBlockRefs()
		if err != nil {
			t.Fatalf("%s GetBlockRefs: %v", tc.name, err)
		}
		for id, ref := range refs {
			if !ref.GetEmpty() {
				t.Fatalf("%s rebuilt change pins ref %d = %v", tc.name, id, ref)
			}
		}
	}

	// Require the ordinary set after the rebuild to link both Object blocks.
	if c := changes[1]; c.GetObjectRef().GetEmpty() || c.GetPrevObjectRef().GetEmpty() {
		t.Fatalf("the ordinary set after it is logged as %v", c)
	}
}
