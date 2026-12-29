//go:build !js

package resource_world

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// incrementObjectRev increments the revision of the object at key.
func incrementObjectRev(ctx context.Context, t *testing.T, ws world.WorldState, key string) {
	// Look up the object and increment its revision.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		t.Fatalf("object %s: found=%v err=%v", key, found, err)
	}
	defer world.ReleaseObjectState(obj)
	if _, err := obj.IncrementRev(ctx); err != nil {
		t.Fatal(err)
	}
}

// listChangelog lists one changelog page for key, failing t on error.
func listChangelog(ctx context.Context, t *testing.T, ws world.WorldState, req *s4wave_world.ListObjectChangelogRequest) *s4wave_world.ListObjectChangelogResponse {
	// Request the page and fail on error.
	resp, err := listObjectChangelog(ctx, ws, req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestListObjectChangelogFilters checks that a page holds only the entries
// that touch the object, including graph links that name it.
func TestListObjectChangelogFilters(t *testing.T) {
	// Write changes to two objects and link them.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
	ws := tb.WorldState
	createBlobObject(ctx, t, ws, "obj/a", 16)
	createBlobObject(ctx, t, ws, "obj/b", 16)
	incrementObjectRev(ctx, t, ws, "obj/b")
	incrementObjectRev(ctx, t, ws, "obj/a")
	if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("obj/b", "<rel>", "obj/a", "")); err != nil {
		t.Fatal(err)
	}

	// List the changes to obj/a and expect the link, the increment and the create.
	resp := listChangelog(ctx, t, ws, &s4wave_world.ListObjectChangelogRequest{ObjectKey: "obj/a"})
	if resp.GetChangelogDisabled() || resp.GetNextCursor() != 0 || resp.GetScanTruncated() {
		t.Fatalf("unexpected page flags: %v", resp)
	}
	want := []s4wave_world.ObjectChangeKind{
		s4wave_world.ObjectChangeKind_OBJECT_CHANGE_KIND_GRAPH_SET,
		s4wave_world.ObjectChangeKind_OBJECT_CHANGE_KIND_INC_REV,
		s4wave_world.ObjectChangeKind_OBJECT_CHANGE_KIND_SET,
	}
	entries := resp.GetEntries()
	if len(entries) != len(want) {
		t.Fatalf("expected %d entries, got %v", len(want), entries)
	}
	for i, entry := range entries {
		if entry.GetChangeKind() != want[i] {
			t.Fatalf("entry %d: expected %v, got %v", i, want[i], entry.GetChangeKind())
		}
		if i != 0 && entry.GetSeqno() >= entries[i-1].GetSeqno() {
			t.Fatalf("entries not newest first: %v", entries)
		}
	}

	// Check the summaries and undo data of each kind.
	if got := entries[0].GetSummary(); got != "Linked rel ← obj/b" {
		t.Fatalf("unexpected graph summary %q", got)
	}
	if !entries[0].GetUndoComplete() || entries[1].GetUndoComplete() || !entries[2].GetUndoComplete() {
		t.Fatalf("unexpected undo data: %v", entries)
	}
	if entries[2].GetSummary() != "Created" {
		t.Fatalf("unexpected create summary %q", entries[2].GetSummary())
	}
}

// TestListObjectChangelogPaging checks that pages follow next_cursor without
// gaps or repeats until no older entries remain.
func TestListObjectChangelogPaging(t *testing.T) {
	// Write one create and twelve increments to the object, with noise between.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
	ws := tb.WorldState
	createBlobObject(ctx, t, ws, "obj/paged", 16)
	createBlobObject(ctx, t, ws, "obj/noise", 16)
	for range 12 {
		incrementObjectRev(ctx, t, ws, "obj/paged")
		incrementObjectRev(ctx, t, ws, "obj/noise")
	}

	// Page through the object's entries five at a time.
	var seqnos []uint64
	var pages int
	req := &s4wave_world.ListObjectChangelogRequest{ObjectKey: "obj/paged", Limit: 5}
	for {
		resp := listChangelog(ctx, t, ws, req)
		pages++
		for _, entry := range resp.GetEntries() {
			seqnos = append(seqnos, entry.GetSeqno())
		}
		if resp.GetNextCursor() == 0 {
			break
		}
		if len(resp.GetEntries()) != 5 {
			t.Fatalf("expected a full page before the cursor, got %d", len(resp.GetEntries()))
		}
		req.BeforeSeqno = resp.GetNextCursor()
	}

	// Expect every entry once, newest first, over three pages.
	if len(seqnos) != 13 || pages != 3 {
		t.Fatalf("expected 13 entries over 3 pages, got %d over %d: %v", len(seqnos), pages, seqnos)
	}
	for i := 1; i < len(seqnos); i++ {
		if seqnos[i] >= seqnos[i-1] {
			t.Fatalf("seqnos not strictly descending: %v", seqnos)
		}
	}

	// Stop at after_seqno and expect only the newer entries.
	resp := listChangelog(ctx, t, ws, &s4wave_world.ListObjectChangelogRequest{
		ObjectKey:  "obj/paged",
		AfterSeqno: seqnos[3],
	})
	if len(resp.GetEntries()) != 3 || resp.GetNextCursor() != 0 {
		t.Fatalf("expected the three entries above after_seqno, got %v", resp)
	}
}

// TestListObjectChangelogDisabled checks that a World without a changelog
// reports it disabled with no entries.
func TestListObjectChangelogDisabled(t *testing.T) {
	// Write an object to a World that keeps no changelog.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	createBlobObject(ctx, t, tb.WorldState, "obj/a", 16)

	// List its changes and expect the disabled flag.
	resp := listChangelog(ctx, t, tb.WorldState, &s4wave_world.ListObjectChangelogRequest{ObjectKey: "obj/a"})
	if !resp.GetChangelogDisabled() || len(resp.GetEntries()) != 0 || resp.GetNextCursor() != 0 {
		t.Fatalf("expected a disabled changelog, got %v", resp)
	}
}

// TestListObjectChangelogRebuiltRoot checks that WorldChange_OBJECT_REBUILD
// entries report as non-undoable Updates with valid ObjectChangeKind values
// and the recorded object revision.
func TestListObjectChangelogRebuiltRoot(t *testing.T) {
	// Create an object and replace its root twice under WithRebuiltRoot.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
	ws := tb.WorldState
	createBlobObject(ctx, t, ws, "obj/rebuilt", 16)
	for _, payload := range [][]byte{[]byte("rebuild-1"), []byte("rebuild-2")} {
		obj, found, err := ws.GetObject(ctx, "obj/rebuilt")
		if err != nil || !found {
			world.ReleaseObjectState(obj)
			t.Fatalf("object obj/rebuilt: found=%v err=%v", found, err)
		}
		_, _, err = world.AccessObjectState(world.WithRebuiltRoot(ctx), obj, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			_, err := blob.BuildBlobWithBytes(ctx, payload, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}

	// List the object's changelog and check the rebuild entries and create entry.
	resp := listChangelog(ctx, t, ws, &s4wave_world.ListObjectChangelogRequest{ObjectKey: "obj/rebuilt"})
	entries := resp.GetEntries()
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %v", len(entries), entries)
	}
	for i, wantRev := range []uint64{3, 2} {
		e := entries[i]
		if e.GetChangeKind() != s4wave_world.ObjectChangeKind_OBJECT_CHANGE_KIND_SET ||
			e.GetSummary() != "Updated" || e.GetUndoComplete() || e.GetObjectRev() != wantRev {
			t.Fatalf("entry %d: got %v, want SET/Updated/undo=false/rev=%d", i, e, wantRev)
		}
	}
	if entries[2].GetSummary() != "Created" || !entries[2].GetUndoComplete() {
		t.Fatalf("create entry: got %v, want Created/undo=true", entries[2])
	}
}
