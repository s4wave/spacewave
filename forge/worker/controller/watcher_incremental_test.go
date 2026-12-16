package worker_controller

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// readCountingWorld counts the graph reads made through it: each filter looked
// up and each key a path query returns. It forwards the wrapped World's change
// feed, which a bare embedded interface would hide.
type readCountingWorld struct {
	world.WorldState
	// reads counts the filters looked up and the keys queried.
	reads atomic.Int64
	// hideFeed makes the World report no change feed.
	hideFeed bool
}

// LookupGraphQuads counts the filter.
func (c *readCountingWorld) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	c.reads.Add(1)
	return c.WorldState.LookupGraphQuads(ctx, filter, limit)
}

// LookupGraphQuadsBatch counts each filter.
func (c *readCountingWorld) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	c.reads.Add(int64(len(filters)))
	return c.WorldState.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
}

// QueryGraphPath counts the start keys and the keys it returns.
func (c *readCountingWorld) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	// Count the query's start keys, then the keys it returns.
	res, err := c.WorldState.QueryGraphPath(ctx, query)
	c.reads.Add(int64(len(query.StartKeys)))
	if res != nil {
		c.reads.Add(int64(len(res.ObjectKeys)))
	}
	return res, err
}

// WatchChanges forwards the wrapped World's change feed, or reports every
// revision as unknown when the feed is hidden.
func (c *readCountingWorld) WatchChanges(ctx context.Context, afterSeqno uint64, touches world.ChangeFilter, cb func(uint64, *world.ChangeSet) error) error {
	if c.hideFeed {
		return world.WatchSeqnoChanges(ctx, c.WorldState, afterSeqno, cb)
	}
	return world.WatchTouchingChanges(ctx, c.WorldState, afterSeqno, touches, cb)
}

// workerFixture is a World with a Worker whose keypair objects link to Forge
// objects, and the controller that watches it.
type workerFixture struct {
	t   *testing.T
	ctx context.Context
	// engine and ws are the World the test writes.
	engine world.Engine
	ws     world.WorldState
	// sender is the peer applying operations.
	sender peer.ID
	// kpKey is the Worker's first keypair object.
	kpKey string
	// counted is the controller's view of the World.
	counted *readCountingWorld
	// runs counts the controller's handler runs.
	runs *loopRuns
	// c is the controller under test.
	c *Controller
}

// newWorkerFixture builds a World with the Worker worker/1 and its keypair, and
// runs a Worker controller on it. hideFeed hides the World's change feed from
// the controller, as a World without one. peerID is the controller's configured
// peer, or empty to track every keypair of the Worker.
func newWorkerFixture(t *testing.T, hideFeed, usePeerID bool) *workerFixture {
	t.Helper()

	// Start a testbed whose block store holds the World.
	ctx := t.Context()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Use caller-owned publication so every commit carries its exact summary.
	base, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.Release)
	btx, bcs := base.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(world_block.NewestWorldFormat, false), true)
	root, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	base.SetRootRef(root)
	engine, err := world_block.NewEngine(ctx, tb.Logger, base, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	fx := &workerFixture{t: t, ctx: ctx, engine: engine, ws: world.NewEngineWorldState(engine, true), sender: tb.Volume.GetPeerID()}

	// Create the Worker and its keypair.
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Store them in the World.
	if _, _, err := forge_worker.CreateWorker(ctx, fx.ws, "worker/1", "worker", []*identity.Keypair{kp}, fx.sender); err != nil {
		t.Fatal(err)
	}
	fx.kpKey = identity_world.NewKeypairKey(workerPeer.GetPeerID().String())

	// Run the controller's watch loop with a logger that counts its runs.
	fx.runs = &loopRuns{}
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	log.SetOutput(io.Discard)
	log.AddHook(fx.runs)
	var configPeer peer.ID
	if usePeerID {
		configPeer = workerPeer.GetPeerID()
	}
	fx.counted = &readCountingWorld{WorldState: fx.ws, hideFeed: hideFeed}
	fx.c = NewController(logrus.NewEntry(log), tb.Bus, NewConfig("test-worker", "worker/1", configPeer, false))
	go func() { _ = fx.c.objLoop.Execute(ctx, fx.counted) }()
	return fx
}

// write applies fn in one write transaction, so it is one commit.
func (fx *workerFixture) write(fn func(tx world.WorldState)) {
	fx.t.Helper()
	err := world.ExecTransaction(fx.ctx, fx.engine, true, func(ctx context.Context, tx world.WorldState) error {
		fn(tx)
		return nil
	})
	if err != nil {
		fx.t.Fatal(err)
	}
}

// add creates the object at key with typeID and links it to keypairKey, in tx.
func (fx *workerFixture) add(tx world.WorldState, key, typeID, keypairKey string) {
	fx.t.Helper()

	// Create the object and give it its type.
	obj, err := tx.CreateObject(fx.ctx, key, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		fx.t.Fatal(err)
	}
	if err := world_types.SetObjectType(fx.ctx, tx, key, typeID); err != nil {
		fx.t.Fatal(err)
	}

	// Link it to the keypair.
	if err := tx.SetGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad(key, keypairKey)); err != nil {
		fx.t.Fatal(err)
	}
}

// expected lists the keys a full scan assigns to the Worker, as the controller
// should track them.
func (fx *workerFixture) expected() []string {
	fx.t.Helper()

	// A missing Worker is assigned nothing.
	found, err := fx.ws.HasObject(fx.ctx, "worker/1")
	if err != nil {
		fx.t.Fatal(err)
	}
	if !found {
		return nil
	}

	// List the objects linked to the keypairs of the Worker, or to the one
	// the controller is configured for.
	keypairKeys, err := forge_worker.ListWorkerKeypairs(fx.ctx, fx.ws, "worker/1")
	if err != nil {
		fx.t.Fatal(err)
	}
	if fx.c.peerID != "" {
		keypairKeys = []string{identity_world.NewKeypairKey(fx.c.peerID.String())}
	}
	keys, err := forge_world.ListKeypairObjects(fx.ctx, fx.ws, keypairKeys...)
	if err != nil {
		fx.t.Fatal(err)
	}
	slices.Sort(keys)
	return keys
}

// tracked lists the keys the controller tracks.
func (fx *workerFixture) tracked() []string {
	keys := fx.c.objectTrackers.GetKeys()
	slices.Sort(keys)
	return keys
}

// settleMatches waits for the controller to track exactly the keys a full scan
// assigns, and for its loop to go idle, then checks both again. It returns the
// graph reads the controller made since since.
func (fx *workerFixture) settleMatches(since int64) int64 {
	fx.t.Helper()

	// Wait for the controller to catch up with the World.
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Equal(fx.tracked(), fx.expected()) {
		if time.Now().After(deadline) {
			fx.t.Fatalf("tracking %v, a full scan assigns %v", fx.tracked(), fx.expected())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Let the loop go idle, then require it to still match: a late run must
	// not add or drop a key.
	fx.runs.settle()
	if got, want := fx.tracked(), fx.expected(); !slices.Equal(got, want) {
		fx.t.Fatalf("after settling, tracking %v, a full scan assigns %v", got, want)
	}
	return fx.counted.reads.Load() - since
}

// TestWorkerIncrementalMatchesFullScan verifies the Worker controller tracks the
// same objects as a full scan across additions, removals, retyping, deletion,
// keypair changes and a Worker deleted and created again, with the change feed
// and without it, and that with the feed an assignment change reads a number
// of quads that does not grow with the objects already assigned.
func TestWorkerIncrementalMatchesFullScan(t *testing.T) {
	const nObjects = 40
	for _, tc := range []struct {
		name     string
		hideFeed bool
	}{
		{name: "change feed"},
		{name: "unknown changes", hideFeed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Track every keypair of a Worker with many assigned objects.
			fx := newWorkerFixture(t, tc.hideFeed, false)
			fx.write(func(tx world.WorldState) {
				for i := range nObjects {
					fx.add(tx, fmt.Sprintf("task/%03d", i), forge_task.TaskTypeID, fx.kpKey)
				}
			})
			fx.settleMatches(0)
			if got := len(fx.tracked()); got != nObjects+1 {
				t.Fatalf("tracking %d objects, want %d and the Worker", got, nObjects)
			}

			// maxDelta is the reads an incremental assignment change may make,
			// well below a full scan's three per assigned object.
			const maxDelta = 40
			checkReads := func(what string, reads int64) {
				t.Helper()
				t.Logf("%s: %d graph reads for %d assigned objects", what, reads, nObjects)
				if tc.hideFeed && reads < nObjects {
					t.Fatalf("%s read %d without a change feed, want a full scan", what, reads)
				}
				if !tc.hideFeed && reads > maxDelta {
					t.Fatalf("%s read %d, want at most %d", what, reads, maxDelta)
				}
			}

			// One assignment added.
			before := fx.counted.reads.Load()
			fx.write(func(tx world.WorldState) { fx.add(tx, "pass/new", forge_pass.PassTypeID, fx.kpKey) })
			checkReads("add", fx.settleMatches(before))

			// One assignment removed.
			before = fx.counted.reads.Load()
			fx.write(func(tx world.WorldState) {
				if err := tx.DeleteGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("task/000", fx.kpKey)); err != nil {
					t.Fatal(err)
				}
			})
			checkReads("unlink", fx.settleMatches(before))

			// One assigned object deleted.
			before = fx.counted.reads.Load()
			fx.write(func(tx world.WorldState) {
				if _, err := tx.DeleteObject(fx.ctx, "task/001"); err != nil {
					t.Fatal(err)
				}
			})
			checkReads("delete", fx.settleMatches(before))

			// An object of another type is not assigned until it is retyped,
			// and is dropped when retyped back.
			fx.write(func(tx world.WorldState) { fx.add(tx, "other/1", "other/type", fx.kpKey) })
			fx.settleMatches(0)
			if slices.Contains(fx.tracked(), "other/1") {
				t.Fatal("tracking an object of another type")
			}
			before = fx.counted.reads.Load()
			fx.write(func(tx world.WorldState) {
				if err := world_types.SetObjectType(fx.ctx, tx, "other/1", forge_task.TaskTypeID); err != nil {
					t.Fatal(err)
				}
			})
			checkReads("retype", fx.settleMatches(before))
			if !slices.Contains(fx.tracked(), "other/1") {
				t.Fatal("not tracking the retyped object")
			}
			fx.write(func(tx world.WorldState) {
				if err := world_types.SetObjectType(fx.ctx, tx, "other/1", "other/type"); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)

			// Several commits in a row are all found.
			for i := range 5 {
				fx.write(func(tx world.WorldState) { fx.add(tx, fmt.Sprintf("burst/%d", i), forge_task.TaskTypeID, fx.kpKey) })
			}
			fx.write(func(tx world.WorldState) {
				if err := tx.DeleteGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("burst/2", fx.kpKey)); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)

			// Objects linked to a second keypair are assigned once the Worker
			// links that keypair, and dropped when it unlinks it.
			otherPeer, err := peer.NewPeer(nil)
			if err != nil {
				t.Fatal(err)
			}
			otherKp, err := identity.NewKeypair(otherPeer.GetPubKey(), "", nil)
			if err != nil {
				t.Fatal(err)
			}
			var otherKey string
			fx.write(func(tx world.WorldState) {
				keys, err := identity_world.EnsureKeypairsExist(fx.ctx, tx, fx.sender, []*identity.Keypair{otherKp}, false)
				if err != nil {
					t.Fatal(err)
				}
				otherKey = keys[0]
				for i := range 8 {
					fx.add(tx, fmt.Sprintf("other-kp/%d", i), forge_task.TaskTypeID, otherKey)
				}
			})
			fx.settleMatches(0)
			if slices.Contains(fx.tracked(), "other-kp/0") {
				t.Fatal("tracking objects of a keypair the Worker does not link")
			}
			fx.write(func(tx world.WorldState) {
				if err := tx.SetGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("worker/1", otherKey)); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)
			if !slices.Contains(fx.tracked(), "other-kp/0") {
				t.Fatal("not tracking objects of a keypair the Worker links")
			}
			fx.write(func(tx world.WorldState) { fx.add(tx, "other-kp/late", forge_pass.PassTypeID, otherKey) })
			fx.settleMatches(0)
			fx.write(func(tx world.WorldState) {
				if err := tx.DeleteGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("worker/1", otherKey)); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)
			if slices.Contains(fx.tracked(), "other-kp/0") {
				t.Fatal("still tracking objects of an unlinked keypair")
			}

			// Deleting the Worker drops everything, and creating it again
			// assigns everything linked to its keypair again.
			fx.write(func(tx world.WorldState) {
				if _, err := tx.DeleteObject(fx.ctx, "worker/1"); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)
			if got := fx.tracked(); len(got) != 0 {
				t.Fatalf("deleted Worker tracks %v", got)
			}

			// Create the Worker again and link its keypair.
			if _, _, err := forge_worker.CreateWorker(fx.ctx, fx.ws, "worker/1", "worker", nil, fx.sender); err != nil {
				t.Fatal(err)
			}
			fx.write(func(tx world.WorldState) {
				if err := tx.SetGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("worker/1", fx.kpKey)); err != nil {
					t.Fatal(err)
				}
			})
			fx.settleMatches(0)
			if !slices.Contains(fx.tracked(), "worker/1") || !slices.Contains(fx.tracked(), "task/002") {
				t.Fatalf("recreated Worker tracks %v", fx.tracked())
			}
		})
	}
}

// TestWorkerIncrementalConfiguredPeer verifies a Worker configured with one
// peer tracks only the objects of that keypair through additions and removals.
func TestWorkerIncrementalConfiguredPeer(t *testing.T) {
	// Assign objects to the configured keypair and to another one the Worker
	// also links.
	fx := newWorkerFixture(t, false, true)
	otherPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	otherKp, err := identity.NewKeypair(otherPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Store the other keypair, link it to the Worker and assign an object to
	// each keypair.
	var otherKey string
	fx.write(func(tx world.WorldState) {
		keys, err := identity_world.EnsureKeypairsExist(fx.ctx, tx, fx.sender, []*identity.Keypair{otherKp}, false)
		if err != nil {
			t.Fatal(err)
		}
		otherKey = keys[0]

		// Link the Worker to it.
		if err := tx.SetGraphQuad(fx.ctx, identity_world.NewObjectToKeypairQuad("worker/1", otherKey)); err != nil {
			t.Fatal(err)
		}

		// Assign one object to each keypair.
		fx.add(tx, "mine/1", forge_task.TaskTypeID, fx.kpKey)
		fx.add(tx, "theirs/1", forge_task.TaskTypeID, otherKey)
	})
	fx.settleMatches(0)

	// Changes to either keypair leave only the configured one's objects.
	fx.write(func(tx world.WorldState) { fx.add(tx, "mine/2", forge_pass.PassTypeID, fx.kpKey) })
	fx.write(func(tx world.WorldState) { fx.add(tx, "theirs/2", forge_pass.PassTypeID, otherKey) })
	fx.settleMatches(0)
	if got := fx.tracked(); !slices.Equal(got, []string{"mine/1", "mine/2", "worker/1"}) {
		t.Fatalf("tracking %v", got)
	}
}
