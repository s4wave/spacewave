//go:build !js

package resource_world_test

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"github.com/sirupsen/logrus"
)

// countingEngine wraps a world.Engine to count NewTransaction calls made by
// watchers during steady-state change delivery.
type countingEngine struct {
	world.Engine
	readTxCount atomic.Int64
}

// NewTransaction counts read transactions opened through this wrapper.
func (c *countingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if !write {
		c.readTxCount.Add(1)
	}
	return c.Engine.NewTransaction(ctx, write)
}

// WatchIndexedChanges forwards WatchIndexedChanges to the wrapped engine.
func (c *countingEngine) WatchIndexedChanges(
	ctx context.Context,
	afterSeqno uint64,
	interest *world.ChangeInterest,
	cb func(uint64, *world.ChangeSet) error,
) error {
	return world.WatchInterestedChanges(ctx, c.Engine, afterSeqno, interest, cb)
}

// seedTypedObject creates or updates a typed object with raw body bytes.
func seedTypedObject(ctx context.Context, t testing.TB, engine world.Engine, key, typeID string, body []byte) uint64 {
	t.Helper()
	var seqno uint64
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the object if absent, or open the existing handle.
		obj, exists, err := ws.GetObject(ctx, key)
		if err != nil {
			world.ReleaseObjectState(obj)
			return err
		}
		if !exists {
			world.ReleaseObjectState(obj)
			obj, err = ws.CreateObject(ctx, key, &bucket.ObjectRef{})
			if err != nil {
				world.ReleaseObjectState(obj)
				return err
			}
		}
		defer world.ReleaseObjectState(obj)

		// Write the raw body block and attach it to the object.
		if body != nil {
			stage, err := ws.StageWorldState(ctx)
			if err != nil {
				return err
			}
			defer stage.Release()
			stageCursor, err := stage.BuildStorageCursor(ctx)
			if err != nil {
				return err
			}
			stagedRef, _, err := stageCursor.PutBlock(ctx, body, nil)
			stageCursor.Release()
			if err != nil {
				return err
			}
			baseRef, _, err := obj.GetRootRef(ctx)
			if err != nil {
				return err
			}
			if _, err := obj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: stagedRef}, world.ObjectRootExpectation(baseRef)); err != nil {
				return err
			}
		}

		// Ensure the object's <type> quad is set when requested.
		if typeID != "" {
			if err := world_types.SetObjectType(ctx, ws, key, typeID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedTypedObject(%s, %s): %v", key, typeID, err)
	}
	seqno, err = engine.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno: %v", err)
	}
	return seqno
}

// TestReadScopedEngineEnforcesScopeAndRevocation verifies type/prefix admission,
// write and raw-cursor refusals, both-endpoint graph filtering, zero-read steady
// state watches, and immediate lease revocation.
func TestReadScopedEngineEnforcesScopeAndRevocation(t *testing.T) {
	// Seed a target World with allowed, out-of-prefix, disallowed-type, and untyped objects.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatalf("world_testbed.Default: %v", err)
	}
	defer tb.Release()

	seedTypedObject(ctx, t, tb.Engine, "goals/public/g1", "glados/goal", []byte("goal-1"))
	seedTypedObject(ctx, t, tb.Engine, "goals/public/g2", "glados/goal", []byte("goal-2"))
	seedTypedObject(ctx, t, tb.Engine, "goals/private/g3", "glados/goal", []byte("goal-private"))
	seedTypedObject(ctx, t, tb.Engine, "assembly/main", "glados/assembly", []byte("asm-main"))
	seedTypedObject(ctx, t, tb.Engine, "habits/sleep", "quorra/habit", []byte("secret-habit"))
	seedTypedObject(ctx, t, tb.Engine, "untyped/raw", "", []byte("raw"))

	// Add graph quads between allowed-allowed and allowed-disallowed pairs.
	err = world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("goals/public/g1", "<ref>", "assembly/main", "")); err != nil {
			return err
		}
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("goals/public/g1", "<ref>", "habits/sleep", "")); err != nil {
			return err
		}
		return ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("goals/public/g1", "<ref>", "goals/private/g3", ""))
	})
	if err != nil {
		t.Fatalf("seed graph quads: %v", err)
	}

	// Build a read-scoped Engine allowing goals/public/ + all glados/assembly.
	counter := &countingEngine{Engine: tb.Engine}
	leaseCtx, cancelLease := context.WithCancelCause(ctx)
	defer cancelLease(nil)
	scopes := []*device_policy.WorldReadScope{
		{TypeId: "glados/goal", KeyPrefix: "goals/public/"},
		{TypeId: "glados/assembly"},
	}
	scoped := resource_world.NewReadScopedEngine(leaseCtx, counter, scopes)

	// Mount scoped through EngineResource with WithReadOnlyScope over SRPC.
	le := logrus.NewEntry(logrus.New())
	engRes := resource_world.NewMount(le, tb.Bus, nil, resource_world.WithReadOnlyScope()).NewEngineResource(scoped, &s4wave_world.EngineInfo{EngineId: "target"})
	defer engRes.Close()
	resServer := resource_server.NewResourceServer(engRes.GetMux(), "test-scoped")
	srvMux := srpc.NewMux()
	if err := srvMux.Register(resource.NewSRPCResourceServiceHandler(resServer, "test-scoped")); err != nil {
		t.Fatalf("register resource service: %v", err)
	}
	resClient, err := resource_client.NewClient(
		ctx,
		resource.NewSRPCResourceServiceClientWithServiceID(
			srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(srvMux))),
			"test-scoped",
		),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer resClient.Release()
	rootRef := resClient.AccessRootResource()
	sdkEng, err := sdk_world_engine.NewSDKEngine(resClient, rootRef)
	if err != nil {
		rootRef.Release()
		t.Fatalf("NewSDKEngine: %v", err)
	}
	defer sdkEng.Release()
	rawRootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatalf("rootRef.GetClient: %v", err)
	}

	// Verify allowed reads: ListObjectsWithType, ListTypeCounts, and single-tx batch bodies
	// (including mixed existing + missing allowed-prefix keys in 1 target read tx).
	counter.readTxCount.Store(0)
	rtx, err := sdkEng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("NewTransaction(read): %v", err)
	}
	defer rtx.Discard()
	goalKeys, more, err := rtx.ListObjectsWithType(ctx, "glados/goal", "", 1)
	if err != nil || !more || !slices.Equal(goalKeys, []string{"goals/public/g1"}) {
		t.Fatalf("ListObjectsWithType page 1 = (%v, %v, %v), want ([goals/public/g1], true, nil)", goalKeys, more, err)
	}
	goalKeys2, more2, err := rtx.ListObjectsWithType(ctx, "glados/goal", "goals/public/g1", 10)
	if err != nil || more2 || !slices.Equal(goalKeys2, []string{"goals/public/g2"}) {
		t.Fatalf("ListObjectsWithType page 2 = (%v, %v, %v), want ([goals/public/g2], false, nil)", goalKeys2, more2, err)
	}
	counts, err := rtx.ListTypeCounts(ctx)
	if err != nil {
		t.Fatalf("ListTypeCounts: %v", err)
	}
	countMap := make(map[string]uint64, len(counts))
	for _, tc := range counts {
		countMap[tc.GetTypeId()] = tc.GetCount()
	}
	if countMap["glados/goal"] != 2 || countMap["glados/assembly"] != 1 || countMap["quorra/habit"] != 0 {
		t.Fatalf("ListTypeCounts = %v, want goal=2 assembly=1 habit=0", countMap)
	}
	bodies, _, _, err := rtx.GetObjectBodiesBatchPage(ctx, []string{"goals/public/g1", "goals/public/missing", "assembly/main"}, 1<<20)
	if err != nil || len(bodies) != 3 || string(bodies[0].Body) != "goal-1" || bodies[1].Exists || string(bodies[2].Body) != "asm-main" {
		t.Fatalf("GetObjectBodiesBatchPage = (%v, %v), want goal-1, missing, and asm-main", bodies, err)
	}
	if txs := counter.readTxCount.Load(); txs != 1 {
		t.Fatalf("readTxCount across pinned read tx = %d, want 1", txs)
	}

	// Verify LookupGraphQuads (including bounded limit) and LookupGraphQuadsBatch return only admitted-endpoint edges.
	quads, err := rtx.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("goals/public/g1", "<ref>", "", ""), 1)
	if err != nil {
		t.Fatalf("LookupGraphQuads: %v", err)
	}
	if len(quads) != 1 || quads[0].GetObj() != "<assembly/main>" {
		t.Fatalf("LookupGraphQuads = %v, want only <assembly/main>", quads)
	}
	batchQuads, err := rtx.LookupGraphQuadsBatch(ctx, []world.GraphQuad{
		world.NewGraphQuadWithKeys("goals/public/g1", "<ref>", "", ""),
		world.NewGraphQuadWithKeys("assembly/main", "<ref>", "", ""),
	}, 5)
	if err != nil || len(batchQuads) != 2 || len(batchQuads[0]) != 1 || batchQuads[0][0].GetObj() != "<assembly/main>" {
		t.Fatalf("LookupGraphQuadsBatch = (%v, %v), want 1 edge in group 0", batchQuads, err)
	}

	// Verify out-of-scope types, out-of-prefix keys, untyped objects, writes, and raw cursors fail with cross-space/unbridged.
	checkUnbridged := func(label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s succeeded, want cross-space/unbridged", label)
		}
		if code := s4wave_space_bridge.ErrorCode(err); code != s4wave_space_bridge.ErrCodeUnbridged {
			t.Fatalf("%s error code = %q (%v), want %q", label, code, err, s4wave_space_bridge.ErrCodeUnbridged)
		}
	}
	obj, _, err := rtx.GetObject(ctx, "habits/sleep")
	world.ReleaseObjectState(obj)
	checkUnbridged("GetObject(disallowed type)", err)
	obj, _, err = rtx.GetObject(ctx, "goals/private/g3")
	world.ReleaseObjectState(obj)
	checkUnbridged("GetObject(out-of-prefix)", err)
	obj, _, err = rtx.GetObject(ctx, "untyped/raw")
	world.ReleaseObjectState(obj)
	checkUnbridged("GetObject(untyped)", err)
	_, _, err = rtx.ListObjectsWithType(ctx, "quorra/habit", "", 10)
	checkUnbridged("ListObjectsWithType(disallowed)", err)
	_, _, _, err = rtx.GetObjectBodiesBatchPage(ctx, []string{"goals/public/g1", "habits/sleep"}, 1<<20)
	checkUnbridged("GetObjectBodiesBatchPage(mixed disallowed)", err)
	_, err = sdkEng.NewTransaction(ctx, true)
	checkUnbridged("NewTransaction(write)", err)
	_, err = sdkEng.BuildStorageCursor(ctx)
	checkUnbridged("BuildStorageCursor", err)
	rawEngClient := s4wave_world.NewSRPCEngineResourceServiceClient(rawRootClient)
	_, err = rawEngClient.GetWorldRootSnapshot(ctx, &s4wave_world.GetWorldRootSnapshotRequest{})
	checkUnbridged("GetWorldRootSnapshot", err)
	_, err = rawEngClient.SetRetainedRoot(ctx, &s4wave_world.SetRetainedRootRequest{Name: "x"})
	checkUnbridged("SetRetainedRoot", err)

	// Start a scoped watch and verify zero target tree reads on steady-state updates and zero wakes on unrelated commits.
	startSeq, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("GetSeqno: %v", err)
	}
	watchEvents := make(chan *world.ChangeSet, 8)
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- scoped.WatchChanges(ctx, startSeq, nil, func(_ uint64, cs *world.ChangeSet) error {
			watchEvents <- cs
			return nil
		})
	}()
	// Allow initial subscription to register before resetting read counter.
	time.Sleep(30 * time.Millisecond)
	counter.readTxCount.Store(0)

	// Commit an unrelated type write; watcher must not wake and must open 0 read txs.
	seedTypedObject(ctx, t, tb.Engine, "habits/water", "quorra/habit", []byte("8-cups"))
	select {
	case ev := <-watchEvents:
		t.Fatalf("unexpected watch event on unrelated type commit: %+v", ev)
	case <-time.After(40 * time.Millisecond):
	}
	if reads := counter.readTxCount.Load(); reads != 0 {
		t.Fatalf("readTxCount after unrelated commit = %d, want 0", reads)
	}

	// Update an existing admitted object body; watcher must wake with 0 read txs.
	seedTypedObject(ctx, t, tb.Engine, "goals/public/g1", "", []byte("goal-1-v2"))
	select {
	case ev := <-watchEvents:
		if !slices.Equal(ev.Keys, []string{"goals/public/g1"}) {
			t.Fatalf("steady-state watch event keys = %v, want [goals/public/g1]", ev.Keys)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for admitted body update")
	}
	if reads := counter.readTxCount.Load(); reads != 0 {
		t.Fatalf("readTxCount after steady-state body update = %d, want 0", reads)
	}

	// Create a new admitted object; watcher must wake and index it for future zero-read updates.
	seedTypedObject(ctx, t, tb.Engine, "goals/public/g4", "glados/goal", []byte("goal-4"))
	select {
	case ev := <-watchEvents:
		if !slices.Contains(ev.Keys, "goals/public/g4") {
			t.Fatalf("new admitted object event keys = %v, want goals/public/g4", ev.Keys)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for new admitted object")
	}
	time.Sleep(20 * time.Millisecond)
	counter.readTxCount.Store(0)
	seedTypedObject(ctx, t, tb.Engine, "goals/public/g4", "", []byte("goal-4-v2"))
	select {
	case ev := <-watchEvents:
		if !slices.Equal(ev.Keys, []string{"goals/public/g4"}) {
			t.Fatalf("newly-indexed object body update keys = %v, want [goals/public/g4]", ev.Keys)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for newly-indexed object body update")
	}
	if reads := counter.readTxCount.Load(); reads != 0 {
		t.Fatalf("readTxCount after newly-indexed body update = %d, want 0", reads)
	}

	// Cancel leaseCtx and confirm WatchChanges ends immediately with cross-space/revoked.
	cancelLease(s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, "grant revoked"))
	select {
	case err := <-watchDone:
		if code := s4wave_space_bridge.ErrorCode(err); code != s4wave_space_bridge.ErrCodeRevoked {
			t.Fatalf("watch error after revoke = %q (%v), want %q", code, err, s4wave_space_bridge.ErrCodeRevoked)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watch cancellation on lease revoke")
	}
}

// BenchmarkOpenWorldViewUnrelatedCommits measures target Engine commit latency
// and watcher read count at 0, 10, and 100 attached OpenWorldView watchers when
// commits touch only an unrelated type.
func BenchmarkOpenWorldViewUnrelatedCommits(b *testing.B) {
	for _, watchers := range []int{0, 10, 100} {
		b.Run("watchers-"+strconv.Itoa(watchers), func(b *testing.B) {
			// Initialize a target Engine with one admitted object and one unrelated object.
			ctx := context.Background()
			tb, err := world_testbed.Default(ctx)
			if err != nil {
				b.Fatalf("world_testbed.Default: %v", err)
			}
			defer tb.Release()
			seedTypedObject(ctx, b, tb.Engine, "goals/g1", "glados/goal", []byte("g1"))
			seedTypedObject(ctx, b, tb.Engine, "turns/t1", "glados/llm-turn", []byte("t1"))

			// Attach W read-scoped watchers interested only in glados/goal.
			counter := &countingEngine{Engine: tb.Engine}
			watchCtx, cancelWatches := context.WithCancel(ctx)
			startSeq, err := tb.Engine.GetSeqno(ctx)
			if err != nil {
				b.Fatalf("GetSeqno: %v", err)
			}
			var wg sync.WaitGroup
			var wakes atomic.Int64
			scopes := []*device_policy.WorldReadScope{{TypeId: "glados/goal"}}
			for range watchers {
				scoped := resource_world.NewReadScopedEngine(watchCtx, counter, scopes)
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = scoped.WatchChanges(watchCtx, startSeq, nil, func(_ uint64, _ *world.ChangeSet) error {
						wakes.Add(1)
						return nil
					})
				}()
			}
			if watchers > 0 {
				time.Sleep(50 * time.Millisecond)
			}
			counter.readTxCount.Store(0)

			// Benchmark unrelated-type commits and verify zero watcher wakes and zero tree reads.
			b.ResetTimer()
			for i := range b.N {
				seedTypedObject(ctx, b, tb.Engine, "turns/t1", "", []byte("turn-"+strconv.Itoa(i)))
			}
			b.StopTimer()

			cancelWatches()
			wg.Wait()
			if w := wakes.Load(); w != 0 {
				b.Fatalf("unexpected watcher wakes on unrelated commits: %d", w)
			}
			if r := counter.readTxCount.Load(); r != 0 {
				b.Fatalf("unexpected watcher read txs on unrelated commits: %d", r)
			}
			b.ReportMetric(0, "watcher-reads/op")
		})
	}
}

// BenchmarkOpenWorldViewMatchingCommits measures steady-state matching-type
// body updates at 0, 10, and 100 attached OpenWorldView watchers, asserting
// zero added target tree reads during notification delivery.
func BenchmarkOpenWorldViewMatchingCommits(b *testing.B) {
	for _, watchers := range []int{0, 10, 100} {
		b.Run("watchers-"+strconv.Itoa(watchers), func(b *testing.B) {
			// Initialize a target Engine with one admitted object.
			ctx := context.Background()
			tb, err := world_testbed.Default(ctx)
			if err != nil {
				b.Fatalf("world_testbed.Default: %v", err)
			}
			defer tb.Release()
			seedTypedObject(ctx, b, tb.Engine, "goals/g1", "glados/goal", []byte("g1"))

			// Attach W read-scoped watchers interested in glados/goal.
			counter := &countingEngine{Engine: tb.Engine}
			watchCtx, cancelWatches := context.WithCancel(ctx)
			startSeq, err := tb.Engine.GetSeqno(ctx)
			if err != nil {
				b.Fatalf("GetSeqno: %v", err)
			}
			var wg sync.WaitGroup
			var wakes atomic.Int64
			scopes := []*device_policy.WorldReadScope{{TypeId: "glados/goal"}}
			for range watchers {
				scoped := resource_world.NewReadScopedEngine(watchCtx, counter, scopes)
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = scoped.WatchChanges(watchCtx, startSeq, nil, func(_ uint64, _ *world.ChangeSet) error {
						wakes.Add(1)
						return nil
					})
				}()
			}
			if watchers > 0 {
				time.Sleep(50 * time.Millisecond)
			}
			counter.readTxCount.Store(0)

			// Benchmark matching-type body updates and verify zero tree reads by watchers.
			b.ResetTimer()
			for i := range b.N {
				seedTypedObject(ctx, b, tb.Engine, "goals/g1", "", []byte("goal-"+strconv.Itoa(i)))
			}
			b.StopTimer()

			cancelWatches()
			wg.Wait()
			if r := counter.readTxCount.Load(); r != 0 {
				b.Fatalf("unexpected watcher read txs on steady-state matching commits: %d", r)
			}
			b.ReportMetric(0, "watcher-reads/op")
		})
	}
}
