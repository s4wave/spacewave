//go:build !js

package device_flowgraph

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_nodetype "github.com/s4wave/spacewave/sdk/flowgraph/nodetype"
	"github.com/sirupsen/logrus"
)

// readCountEngine counts the objects each transaction reads by key.
type readCountEngine struct {
	// Engine supplies the real transactional World.
	world.Engine

	// mtx guards reads.
	mtx sync.Mutex
	// reads counts GetObject calls by object key.
	reads map[string]int
}

// NewTransaction wraps every transaction so its object reads are counted.
func (e *readCountEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &readCountTx{Tx: tx, engine: e}, nil
}

// reset forgets the counted reads.
func (e *readCountEngine) reset() {
	e.mtx.Lock()
	defer e.mtx.Unlock()
	e.reads = make(map[string]int)
}

// readsOf returns the number of object reads of each key with prefix.
func (e *readCountEngine) readsOf(prefix string) map[string]int {
	// Copy the matching counts under the lock.
	e.mtx.Lock()
	defer e.mtx.Unlock()
	out := make(map[string]int)
	for key, n := range e.reads {
		if strings.HasPrefix(key, prefix) {
			out[key] = n
		}
	}
	return out
}

// readCountTx counts the objects its transaction opens.
type readCountTx struct {
	world.Tx
	engine *readCountEngine
}

// GetObject counts the read and opens the object.
func (t *readCountTx) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	// Count the read under the engine's lock.
	t.engine.mtx.Lock()
	t.engine.reads[key]++
	t.engine.mtx.Unlock()

	// Open the object.
	return t.Tx.GetObject(ctx, key)
}

// candidates returns the sorted keys of the indexed graphs.
func candidates(t *testing.T, ctx context.Context, engine world.Engine) []string {
	t.Helper()

	// Read the index edges in one transaction.
	var keys []string
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		keys, err = s4wave_flowgraph.ReadPlacementCandidates(ctx, ws)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	return keys
}

// replicaNode returns a node that waits for count copies.
func replicaNode(count uint32) *s4wave_flowgraph.FlowgraphNode {
	node := requirementNode(250, "docker", nil)
	node.GetRequirements().Replicas = count
	return node
}

// TestPlacementIndexTracksNodeState proves each World edit that changes whether
// a node waits for placement adds or removes the graph's index edge in the same
// transaction, and a write that changes nothing leaves the index as it was.
func TestPlacementIndexTracksNodeState(t *testing.T) {
	// Seed three Devices to hold copies and an empty graph beside a placed one.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	engine := tb.Engine
	seedFlowgraph(t, ctx, engine, map[string]string{"device/a": newPeerID(t), "device/b": newPeerID(t), "device/c": newPeerID(t)})
	const other = "flowgraph/other"
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: other, Name: "other"}, "")
		return err
	})
	update := func(key string, request *s4wave_flowgraph.UpdateFlowgraphRequest) {
		t.Helper()
		commit(t, ctx, engine, func(tx world.Tx) error {
			_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, key, request)
			return err
		})
	}
	nodes := func(count uint32) map[string]*s4wave_flowgraph.FlowgraphNode {
		return map[string]*s4wave_flowgraph.FlowgraphNode{"n": replicaNode(count)}
	}
	place := func(devices ...string) map[string]*s4wave_flowgraph.FlowgraphPlacements {
		group := &s4wave_flowgraph.FlowgraphPlacements{}
		for _, device := range devices {
			group.Copies = append(group.Copies, devicePlacement(device))
		}
		return map[string]*s4wave_flowgraph.FlowgraphPlacements{"n": group}
	}
	want := func(step string, keys ...string) {
		t.Helper()
		if got := candidates(t, ctx, engine); !slices.Equal(got, keys) {
			t.Fatalf("%s: candidates = %v, want %v", step, got, keys)
		}
	}
	want("empty graphs")

	// A new requirement node and a missing placement make the graph a candidate.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(2)})
	want("requirement added", testFlowgraphKey)
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: place("device/a")})
	want("one of two copies", testFlowgraphKey)

	// Completing the placement removes the graph.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: place("device/a", "device/b")})
	want("both copies")

	// A write that changes no answer, here to this graph and to an unrelated
	// graph, adds nothing.
	name := "renamed"
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{Name: &name})
	update(other, &s4wave_flowgraph.UpdateFlowgraphRequest{Name: &name})
	want("unrelated writes")

	// Removing a placement, or raising the count above the copies, adds it again.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: place("device/a")})
	want("placement removed", testFlowgraphKey)
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: place("device/a", "device/b")})
	want("placed again")
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(3)})
	want("replicas raised", testFlowgraphKey)

	// Lowering the count to the copies removes it. Below the copies it stays
	// until a claim pass trims the extra copy, then the trim removes it.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(2)})
	want("replicas lowered to the copies")
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(1)})
	want("replicas below the copies", testFlowgraphKey)
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: place("device/a")})
	want("trimmed")

	// Dropping the requirement or the node removes the graph from the index.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{RemovePlacementNodeIds: []string{"n"}})
	want("unplaced", testFlowgraphKey)
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"n": {TypeId: "test/fixture"}}})
	want("requirement removed")
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(1)})
	want("requirement restored", testFlowgraphKey)
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{RemoveNodeIds: []string{"n"}})
	want("node removed")

	// Deleting the graph while it wants a placement removes its edge with it.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes(1)})
	want("wanting again", testFlowgraphKey)
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := tx.DeleteObject(ctx, testFlowgraphKey)
		return err
	})
	want("graph deleted")
}

// TestClaimPassReadsOnlyCandidateGraphs proves that with 200 fully placed
// Flowgraphs and one waiting graph, a claim pass reads the one candidate and no
// other graph, claims its node, and that a write to a fully placed graph wakes
// no claim pass while a write that leaves a node waiting does.
func TestClaimPassReadsOnlyCandidateGraphs(t *testing.T) {
	// Seed this Device with its Worker, a Device that holds the placed graphs,
	// and the Forge Worker node that lets this Device claim.
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	engine := tb.Engine
	selfPrivate, selfPeer := newSessionPeer(t)
	idlePrivate, _ := newSessionPeer(t)
	createWorkers(t, ctx, engine, "cluster/index", map[string]crypto.PubKey{"worker/self": selfPrivate.GetPublic(), "worker/idle": idlePrivate.GetPublic()})
	seedFlowgraph(t, ctx, engine, map[string]string{testSelfKey: selfPeer, testOtherKey: newPeerID(t), "device/idle": newPeerID(t)})
	update := func(key string, request *s4wave_flowgraph.UpdateFlowgraphRequest) {
		t.Helper()
		commit(t, ctx, engine, func(tx world.Tx) error {
			_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, key, request)
			return err
		})
	}

	// Host this Device's Forge Worker in the fixture graph.
	update(testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"fw-self": forgeWorkerNode("worker/self")},
		SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"fw-self": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}}},
	})

	// Give the Worker a live ownership fence and observed capacity.
	admission := forge_runtime.NewWorldRuntimeAdmission(engine, nil, time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: testSelfKey, ClaimID: "worker/self"}
	claim, err := admission.ClaimWorkerCapacity(ctx, "worker/self", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.ObserveWorker(ctx, "worker/self", ref, claim.OwnerEpoch, 2000, 4294967296, []string{"docker"}, nil); err != nil {
		t.Fatal(err)
	}

	// Place 200 graphs on the other Device, so each node is at its count.
	const placedGraphs = 200
	placedKey := func(i int) string { return fmt.Sprintf("flowgraph/placed-%03d", i) }
	for start := 0; start < placedGraphs; start += 50 {
		commit(t, ctx, engine, func(tx world.Tx) error {
			for i := start; i < start+50; i++ {
				if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: placedKey(i), Name: "placed"}, ""); err != nil {
					return err
				}
				_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, placedKey(i), &s4wave_flowgraph.UpdateFlowgraphRequest{
					SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"n": requirementNode(250, "docker", nil)},
					SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"n": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}}},
				})
				if err != nil {
					return err
				}
			}
			return nil
		})
	}
	const waitingKey = "flowgraph/waiting"
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: waitingKey, Name: "waiting"}, "")
		return err
	})
	update(waitingKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"n": requirementNode(250, "docker", nil)}})
	if got := candidates(t, ctx, engine); !slices.Equal(got, []string{waitingKey}) {
		t.Fatalf("candidates = %v, want only %s", got, waitingKey)
	}

	// Build the Device's reconciler over a counting engine.
	le := logrus.NewEntry(logrus.New())
	b := inmem.NewBus(directive_controller.NewController(ctx, le))
	releaseTypes, err := b.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTypes()
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{NodeTypeId: []string{s4wave_flowgraph.ForgeWorkerNodeTypeID, "test/fixture"}}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	counting := &readCountEngine{Engine: engine, reads: make(map[string]int)}
	r := NewReconciler(le, b, counting, tb.EngineID, testSpaceID, policy, NewForgeWorkerWatch(), testSelfKey, selfPeer, func() func() { return func() {} })
	declaration := forgeWorkerDeclaration("worker/self")

	// Run one claim pass and count the graphs it opened.
	started := time.Now()
	if err := r.claimRequirements(ctx, declaration); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	graphReads := counting.readsOf("flowgraph/")
	for key := range graphReads {
		if key != waitingKey && key != testFlowgraphKey {
			t.Fatalf("claim pass read %s, which is no candidate", key)
		}
	}
	if graphReads[waitingKey] == 0 {
		t.Fatal("claim pass did not read the waiting graph")
	}
	t.Logf("claim pass with %d placed graphs and 1 waiting graph read %d graph objects (%v) in %s", placedGraphs, len(graphReads), graphReads, elapsed)

	// Verify the pass claimed the waiting node and dropped the graph from the index.
	var claimed *s4wave_flowgraph.FlowgraphSnapshot
	err = world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		var err error
		claimed, err = s4wave_flowgraph.ReadFlowgraph(ctx, ws, waitingKey)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if claimed.GetPlacements()["n"].First().GetObjectKey() != testSelfKey {
		t.Fatalf("waiting node placements = %v, want a copy on %s", claimed.GetPlacements()["n"], testSelfKey)
	}
	if got := candidates(t, ctx, engine); len(got) != 0 {
		t.Fatalf("candidates after the claim = %v, want none", got)
	}

	// Measure the scan the pass replaces over the same World, for the record.
	legacyStarted := time.Now()
	legacy := 0
	err = world.ExecTransaction(ctx, engine, false, func(ctx context.Context, ws world.WorldState) error {
		var after string
		for {
			keys, more, err := ws.ListObjectsWithType(ctx, s4wave_flowgraph.FlowgraphTypeID, after, 64)
			if err != nil {
				return err
			}
			for _, key := range keys {
				if _, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, key); err != nil {
					return err
				}
				legacy++
				after = key
			}
			if !more {
				return nil
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the scan the index replaces reads %d graphs in %s", legacy, time.Since(legacyStarted))

	// Run the claim pass as a watched view, as the Reconciler runs it. The
	// graph is already claimed, so the first pass finds nothing to do.
	woke := make(chan struct{}, 16)
	viewCtx, stop := context.WithCancel(ctx)
	viewDone := make(chan error, 1)
	stopView := func() {
		stop()
		<-viewDone
	}
	go func() {
		viewDone <- world.WatchView(viewCtx, r.engine, func(viewCtx context.Context, _ world.WorldState) error {
			err := r.claimRequirements(viewCtx, declaration)
			woke <- struct{}{}
			return err
		})
	}()
	defer stop()
	<-woke

	// A write to a fully placed graph wakes no claim pass, and a write that
	// leaves a node waiting does: the first wake after both writes follows the
	// second, and no wake came between them.
	renamed := "renamed"
	update(placedKey(7), &s4wave_flowgraph.UpdateFlowgraphRequest{Name: &renamed})
	if len(woke) != 0 {
		t.Fatal("a write to a fully placed graph woke a claim pass")
	}
	const secondKey = "flowgraph/second"
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: secondKey, Name: "second"}, "")
		return err
	})
	update(secondKey, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"n": requirementNode(250, "docker", nil)}})
	select {
	case <-woke:
	case <-ctx.Done():
		t.Fatal("a newly waiting graph did not wake a claim pass")
	}

	// A lapsed Worker whose Device holds no placement adds no placed graph to
	// the pass: the 200 graphs on the other Device stay unread.
	lapsing := forge_runtime.NewWorldRuntimeAdmission(engine, nil, time.Hour, time.Nanosecond)
	lapsedRef := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/idle", ClaimID: "worker/idle"}
	if _, err := lapsing.ClaimWorkerCapacity(ctx, "worker/idle", lapsedRef); err != nil {
		t.Fatal(err)
	}
	lapsedCapacity, err := forge_runtime.LookupWorkerCapacity(ctx, tb.WorldState, "worker/idle")
	if err != nil || r.now().Before(lapsedCapacity.GetOwnerLeaseExpiresAt().AsTime()) {
		t.Fatalf("the idle Worker's lease did not lapse: %v %v", lapsedCapacity, err)
	}
	stopView()
	counting.reset()
	if err := r.claimRequirements(ctx, declaration); err != nil {
		t.Fatal(err)
	}
	for key := range counting.readsOf("flowgraph/placed-") {
		t.Fatalf("a lapsed Worker on an idle Device made the pass read %s", key)
	}
}

// TestPlacementBackfillRepairsIndex proves the sweep adds the edge a graph made
// before the index lacks and drops the edge a graph that no longer wants a
// placement still holds.
func TestPlacementBackfillRepairsIndex(t *testing.T) {
	// Seed a waiting graph and a placed graph, then strip and plant index edges.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	engine := tb.Engine
	seedFlowgraph(t, ctx, engine, map[string]string{"device/a": newPeerID(t)})
	const placedKey = "flowgraph/placed"
	commit(t, ctx, engine, func(tx world.Tx) error {
		// Create the placed graph at its count.
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: placedKey, Name: "placed"}, ""); err != nil {
			return err
		}
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, placedKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"n": replicaNode(1)},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"n": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement("device/a")}}},
		})
		if err != nil {
			return err
		}

		// Leave the fixture graph waiting for a copy.
		_, err = s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"n": replicaNode(1)},
		})
		if err != nil {
			return err
		}

		// Drop the waiting graph's edge, as a graph made before the index lacks
		// it, and plant one on the placed graph.
		if err := tx.DeleteGraphQuad(ctx, s4wave_flowgraph.PlacementIndexQuad(testFlowgraphKey)); err != nil {
			return err
		}
		return tx.SetGraphQuad(ctx, s4wave_flowgraph.PlacementIndexQuad(placedKey))
	})
	if got := candidates(t, ctx, engine); !slices.Equal(got, []string{placedKey}) {
		t.Fatalf("candidates before the sweep = %v", got)
	}

	// Sweep and verify the index matches the graphs.
	r := &Reconciler{le: logrus.NewEntry(logrus.New()), engine: world.NewReadTrackingEngine(engine)}
	if err := r.sweepPlacementIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if got := candidates(t, ctx, engine); !slices.Equal(got, []string{testFlowgraphKey}) {
		t.Fatalf("candidates after the sweep = %v, want [%s]", got, testFlowgraphKey)
	}
}

// TestPlacementBackfillFollowsDeviceDeletion proves that deleting a Device, which
// drops the placement edges of the graphs pinned to it without a Flowgraph
// write, makes the running backfill sweep and index those graphs.
func TestPlacementBackfillFollowsDeviceDeletion(t *testing.T) {
	// Pin a node to a Device so the graph is at its count and unindexed.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	engine := tb.Engine
	seedFlowgraph(t, ctx, engine, map[string]string{"device/a": newPeerID(t), "device/b": newPeerID(t)})
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"n": replicaNode(1)},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"n": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement("device/a")}}},
		})
		return err
	})
	if got := candidates(t, ctx, engine); len(got) != 0 {
		t.Fatalf("candidates before the deletion = %v", got)
	}

	// Start the backfill and wait for its first sweep, after which it watches the Devices.
	swept := make(chan struct{}, 8)
	r := &Reconciler{le: logrus.NewEntry(logrus.New()), engine: world.NewReadTrackingEngine(engine), onPlacementSweep: func() { swept <- struct{}{} }}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.backfillPlacementIndex(runCtx) }()
	defer func() {
		stop()
		<-done
	}()
	<-swept
	if got := candidates(t, ctx, engine); len(got) != 0 {
		t.Fatalf("candidates after the first sweep = %v", got)
	}

	// Delete the pinned Device and wait for the sweep it triggers.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := tx.DeleteObject(ctx, "device/a")
		return err
	})
	<-swept
	if got := candidates(t, ctx, engine); !slices.Equal(got, []string{testFlowgraphKey}) {
		t.Fatalf("candidates after the Device deletion = %v, want [%s]", got, testFlowgraphKey)
	}
}
