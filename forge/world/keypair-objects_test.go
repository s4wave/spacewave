//go:build !js

package forge_world_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_world "github.com/s4wave/spacewave/forge/world"
	identity_world "github.com/s4wave/spacewave/identity/world"
)

// countingWorld counts the graph reads made through it: each filter looked up
// and each key a path query returns. Its change feed is the wrapped World's.
type countingWorld struct {
	world.WorldState
	// reads counts the filters looked up and the keys queried.
	reads atomic.Int64
}

// LookupGraphQuads counts the filter.
func (c *countingWorld) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	c.reads.Add(1)
	return c.WorldState.LookupGraphQuads(ctx, filter, limit)
}

// LookupGraphQuadsBatch counts each filter.
func (c *countingWorld) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	c.reads.Add(int64(len(filters)))
	return c.WorldState.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
}

// QueryGraphPath counts the start keys and the keys it returns.
func (c *countingWorld) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	res, err := c.WorldState.QueryGraphPath(ctx, query)
	c.reads.Add(int64(len(query.StartKeys)))
	if res != nil {
		c.reads.Add(int64(len(res.ObjectKeys)))
	}
	return res, err
}

// errChangesDone ends the harness's change watch.
var errChangesDone = errors.New("changes done")

// keypairHarness drives a KeypairObjects against a World and checks it against
// the full listing.
type keypairHarness struct {
	t   *testing.T
	ctx context.Context
	// ws is the World written by the test.
	ws world.WorldState
	// counted is ws with a count of the graph reads.
	counted *countingWorld
	// objects is the KeypairObjects under test.
	objects forge_world.KeypairObjects
	// seqno is the World seqno of the previous update.
	seqno uint64
	// incremental counts the updates given known changes.
	incremental int
}

// newKeypairHarness opens a World with a type object per Forge type.
func newKeypairHarness(t *testing.T) *keypairHarness {
	t.Helper()

	// Open the World testbed.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Start from the World's current seqno.
	h := &keypairHarness{t: t, ctx: ctx, ws: tb.WorldState, counted: &countingWorld{WorldState: tb.WorldState}}
	h.seqno, err = h.ws.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// ensure creates the object at key unless it exists.
func (h *keypairHarness) ensure(key string) {
	h.t.Helper()

	// Skip an object that exists.
	found, err := h.ws.HasObject(h.ctx, key)
	if err != nil {
		h.t.Fatal(err)
	}
	if found {
		return
	}

	// Create it.
	obj, err := h.ws.CreateObject(h.ctx, key, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		h.t.Fatal(err)
	}
}

// link links the object at key to the keypair, creating both when missing.
func (h *keypairHarness) link(key, keypairKey string) {
	h.t.Helper()

	// Both ends of a quad must exist.
	h.ensure(key)
	h.ensure(keypairKey)

	// Write the quad.
	if err := h.ws.SetGraphQuad(h.ctx, identity_world.NewObjectToKeypairQuad(key, keypairKey)); err != nil {
		h.t.Fatal(err)
	}
}

// unlink removes the link of the object at key to the keypair.
func (h *keypairHarness) unlink(key, keypairKey string) {
	h.t.Helper()
	if err := h.ws.DeleteGraphQuad(h.ctx, identity_world.NewObjectToKeypairQuad(key, keypairKey)); err != nil {
		h.t.Fatal(err)
	}
}

// setType sets the type of the object at key, creating it when missing.
func (h *keypairHarness) setType(key, typeID string) {
	h.t.Helper()
	h.ensure(key)
	if err := world_types.SetObjectType(h.ctx, h.ws, key, typeID); err != nil {
		h.t.Fatal(err)
	}
}

// clearType removes every type edge of the object at key.
func (h *keypairHarness) clearType(key string) {
	h.t.Helper()

	// Delete each type quad the object has.
	quads, err := h.ws.LookupGraphQuads(h.ctx, world.NewGraphQuadWithKeys(key, world_types.TypePred.String(), "", ""), 0)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, q := range quads {
		if err := h.ws.DeleteGraphQuad(h.ctx, q); err != nil {
			h.t.Fatal(err)
		}
	}
}

// remove deletes the object at key and its graph quads.
func (h *keypairHarness) remove(key string) {
	h.t.Helper()
	if _, err := h.ws.DeleteObject(h.ctx, key); err != nil {
		h.t.Fatal(err)
	}
}

// changesSince merges the World's changes since the previous update, as the
// WatchLoop does, or returns nil when they are unknown.
func (h *keypairHarness) changesSince(now uint64) *world.ChangeSet {
	h.t.Helper()

	// Nothing changed when the World did not move.
	if now <= h.seqno {
		return &world.ChangeSet{}
	}

	// Merge the revisions through now.
	var merged *world.ChangeSet
	err := world.WatchChanges(h.ctx, h.ws, h.seqno, func(seqno uint64, next *world.ChangeSet) error {
		merged = world.MergeChangeSets(merged, next, 4096, world.UnknownMergeLimit)
		if merged.Unknown || seqno >= now {
			return errChangesDone
		}
		return nil
	})
	if !errors.Is(err, errChangesDone) {
		h.t.Fatal(err)
	}
	if merged.Unknown {
		return nil
	}
	return merged
}

// update runs one Update for keypairKeys with the changes since the previous
// one, or with unknown changes when forget is set, and returns the keys with
// the graph reads it made. It fails unless they equal the full listing.
func (h *keypairHarness) update(keypairKeys []string, forget bool) ([]string, int64) {
	h.t.Helper()

	// Read the seqno before the update, and the changes up to it.
	now, err := h.ws.GetSeqno(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	changes := h.changesSince(now)
	if forget {
		changes = nil
	}
	if changes != nil {
		h.incremental++
	}

	// Update through the counting World.
	before := h.counted.reads.Load()
	got, err := h.objects.Update(h.ctx, h.counted, keypairKeys, changes)
	if err != nil {
		h.t.Fatal(err)
	}
	reads := h.counted.reads.Load() - before
	h.seqno = now

	// Compare with the full listing.
	want, err := forge_world.ListKeypairObjects(h.ctx, h.ws, keypairKeys...)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		h.t.Fatalf("update = %v, full listing = %v", got, want)
	}
	return got, reads
}

// TestKeypairObjectsMatchesFullListing verifies the incremental list equals the
// full listing across additions, removals, type changes, deletions, keypair
// changes and unknown changes.
func TestKeypairObjectsMatchesFullListing(t *testing.T) {
	// Seed objects linked to two keypairs.
	h := newKeypairHarness(t)
	kpA, kpB := identity_world.NewKeypairKey("a"), identity_world.NewKeypairKey("b")
	h.setType("task/1", forge_task.TaskTypeID)
	h.link("task/1", kpA)
	h.setType("pass/1", forge_pass.PassTypeID)
	h.link("pass/1", kpB)
	h.setType("other/1", "other/type")
	h.link("other/1", kpA)

	// List them in full.
	got, _ := h.update([]string{kpA}, false)
	if !slices.Equal(got, []string{"task/1"}) {
		t.Fatalf("seed listing = %v", got)
	}

	// A new Forge object is added, and an object of another type is not.
	h.setType("exec/1", forge_execution.ExecutionTypeID)
	h.link("exec/1", kpA)
	h.setType("other/2", "other/type")
	h.link("other/2", kpA)
	if got, _ := h.update([]string{kpA}, false); !slices.Equal(got, []string{"exec/1", "task/1"}) {
		t.Fatalf("after add = %v", got)
	}

	// The link before the type, in separate commits, adds the object once typed.
	h.link("late/1", kpA)
	if got, _ := h.update([]string{kpA}, false); len(got) != 2 {
		t.Fatalf("untyped link listed: %v", got)
	}
	h.setType("late/1", forge_task.TaskTypeID)
	if got, _ := h.update([]string{kpA}, false); !slices.Contains(got, "late/1") {
		t.Fatalf("type after link = %v", got)
	}

	// The type before the link, batched with another object's removal.
	h.setType("late/2", forge_pass.PassTypeID)
	h.unlink("exec/1", kpA)
	h.link("late/2", kpA)
	got, _ = h.update([]string{kpA}, false)
	if slices.Contains(got, "exec/1") || !slices.Contains(got, "late/2") {
		t.Fatalf("batched add and removal = %v", got)
	}

	// A Forge object retyped to another type leaves the list, and back.
	h.setType("task/1", "other/type")
	if got, _ := h.update([]string{kpA}, false); slices.Contains(got, "task/1") {
		t.Fatalf("retyped object listed: %v", got)
	}
	h.setType("task/1", forge_task.TaskTypeID)
	if got, _ := h.update([]string{kpA}, false); !slices.Contains(got, "task/1") {
		t.Fatalf("restored type not listed: %v", got)
	}

	// A type edge removed, and a whole object deleted, leave the list.
	h.clearType("late/1")
	h.remove("late/2")
	got, _ = h.update([]string{kpA}, false)
	if slices.Contains(got, "late/1") || slices.Contains(got, "late/2") {
		t.Fatalf("untyped and deleted objects listed: %v", got)
	}

	// Another keypair, both keypairs and none read the list in full.
	for _, kps := range [][]string{{kpB}, {kpA, kpB}, {kpB, kpA}, nil, {kpA}} {
		h.update(kps, false)
	}

	// A link added while the changes are unknown is found by the full listing.
	h.setType("unknown/1", forge_task.TaskTypeID)
	h.link("unknown/1", kpA)
	if got, _ := h.update([]string{kpA}, true); !slices.Contains(got, "unknown/1") {
		t.Fatalf("unknown changes missed an add: %v", got)
	}

	// Known changes follow the unknown ones.
	h.unlink("unknown/1", kpA)
	if got, _ := h.update([]string{kpA}, false); slices.Contains(got, "unknown/1") {
		t.Fatalf("removal after unknown changes: %v", got)
	}

	// The updates above used known changes.
	if h.incremental == 0 {
		t.Fatal("no update ran with known changes")
	}
}

// TestKeypairObjectsRandomMatchesFullListing runs a random sequence of World
// writes, batched into commits and updates, against the full listing.
func TestKeypairObjectsRandomMatchesFullListing(t *testing.T) {
	// Fix the random sequence.
	h := newKeypairHarness(t)
	rng := rand.New(rand.NewSource(7))
	kps := []string{identity_world.NewKeypairKey("a"), identity_world.NewKeypairKey("b"), identity_world.NewKeypairKey("c")}
	keypairSets := [][]string{{kps[0]}, {kps[0], kps[1]}, {kps[1]}, {kps[0], kps[1], kps[2]}, nil}
	typeIDs := append(slices.Clone(forge_world.ForgeObjectTypeIDs), "other/type", "other/type2")
	objKey := func() string { return fmt.Sprintf("obj/%02d", rng.Intn(24)) }

	// Run batches of writes, updating after each.
	set := keypairSets[0]
	const steps = 250
	for step := range steps {
		for range 1 + rng.Intn(4) {
			key := objKey()
			switch rng.Intn(7) {
			case 0, 1:
				h.link(key, kps[rng.Intn(len(kps))])
			case 2:
				h.unlink(key, kps[rng.Intn(len(kps))])
			case 3, 4:
				h.setType(key, typeIDs[rng.Intn(len(typeIDs))])
			case 5:
				h.clearType(key)
			case 6:
				h.remove(key)
			}
		}
		if rng.Intn(8) == 0 {
			set = keypairSets[rng.Intn(len(keypairSets))]
		}
		h.update(set, rng.Intn(12) == 0)
		if t.Failed() {
			t.Fatalf("diverged at step %d", step)
		}
	}

	// Most updates must have used known changes, or the test checks nothing.
	if h.incremental < steps/2 {
		t.Fatalf("only %d of %d updates had known changes", h.incremental, steps)
	}
}

// TestKeypairObjectsReadsFollowTheDelta verifies an update after one
// assignment change reads a number of quads that does not grow with the linked
// objects, where the full listing reads more of them as they grow.
func TestKeypairObjectsReadsFollowTheDelta(t *testing.T) {
	// Measure at two sizes.
	deltaReads := map[int][2]int64{}
	fullReads := map[int]int64{}
	for _, n := range []int{50, 200} {
		// Link n Forge objects to one keypair.
		h := newKeypairHarness(t)
		kp := identity_world.NewKeypairKey("a")
		for i := range n {
			key := fmt.Sprintf("task/%04d", i)
			h.setType(key, forge_task.TaskTypeID)
			h.link(key, kp)
		}
		got, full := h.update([]string{kp}, false)
		if len(got) != n {
			t.Fatalf("seed listing has %d objects, want %d", len(got), n)
		}
		fullReads[n] = full

		// Add one object, then remove one.
		h.setType("task/new", forge_task.TaskTypeID)
		h.link("task/new", kp)
		got, added := h.update([]string{kp}, false)
		if len(got) != n+1 {
			t.Fatalf("listing after add has %d objects, want %d", len(got), n+1)
		}
		h.unlink("task/0000", kp)
		got, removed := h.update([]string{kp}, false)
		if len(got) != n {
			t.Fatalf("listing after removal has %d objects, want %d", len(got), n)
		}
		deltaReads[n] = [2]int64{added, removed}

		// The full listing costs at least a lookup per linked object.
		if full < int64(n) {
			t.Fatalf("full listing read %d for %d objects", full, n)
		}
		t.Logf("n=%d: full listing %d reads, add %d, remove %d", n, full, added, removed)
	}

	// The delta reads are the same at both sizes, and far below the full ones.
	if deltaReads[50] != deltaReads[200] {
		t.Fatalf("delta reads grew with the linked objects: %v at 50, %v at 200", deltaReads[50], deltaReads[200])
	}
	if limit := fullReads[200] / 10; deltaReads[200][0] > limit || deltaReads[200][1] > limit {
		t.Fatalf("delta reads %v not far below the full listing's %d", deltaReads[200], fullReads[200])
	}
}
