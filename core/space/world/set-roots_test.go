package space_world_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// storeTestKeypair stores a new keypair through KeypairUpdateOp, whose apply
// sets the object root to a block it staged outside any payload, and returns
// the keypair's object key and peer ID.
func storeTestKeypair(ctx context.Context, t *testing.T, eng world.Engine) (string, string) {
	t.Helper()
	_, _, pub, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(pub, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := identity_world.StoreKeypair(ctx, ws, "", kp, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return identity_world.NewKeypairKey(kp.GetPeerId()), kp.GetPeerId()
}

// requireKeypair reads the keypair at key through eng and fails unless it has
// peer ID peerID.
func requireKeypair(ctx context.Context, t *testing.T, phase string, eng world.Engine, key, peerID string) {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var got string
	err := world.ExecTransaction(rctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		body, err := identity_world.LookupKeypairBody(ctx, ws, key)
		got = body.GetPeerId()
		return err
	})
	if err != nil || got != peerID {
		t.Fatalf("%s: keypair %s read peer %q, want %q: %v", phase, key, got, peerID, err)
	}
}

// storedTxs returns the recorded transaction of every stored World operation
// above the checkpoint, read the way a restart or an account replica reads
// them, without applying them.
func storedTxs(ctx context.Context, t *testing.T, so sobject.SharedObject) []*world_block_tx.Tx {
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set, err := snap.GetOperationSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var txs []*world_block_tx.Tx
	for _, h := range set.Order() {
		inner := set.Get(h)
		if inner.IsAcknowledgment() {
			continue
		}
		_, data, reason, err := sobject.PrepareReplayOp(ctx, snap, inner)
		if err != nil || reason != "" {
			continue
		}
		op := &space_world.WorldOp{}
		if op.UnmarshalVT(data) != nil || op.GetApplyTxOp().GetTx().SizeVT() == 0 {
			continue
		}
		txs = append(txs, op.GetApplyTxOp().GetTx())
	}
	return txs
}

// requireDurableSetRoots fails unless every root that a stored World operation
// above the checkpoint holds is in the Space's durable block store, which a
// restart reads without the adapter's kept pages, resolving operation types
// with lookup. It returns how many set roots the operations recorded.
func requireDurableSetRoots(ctx context.Context, t *testing.T, so sobject.SharedObject, lookup world.LookupOp) int {
	t.Helper()
	store := so.GetBlockStore()
	named := 0
	for i, tx := range storedTxs(ctx, t, so) {
		named += len(tx.GetTxApplyWorldOp().GetSetRoots()) + len(tx.GetTxApplyObjectOp().GetSetRoots())
		refs, err := tx.PayloadRefs(ctx, lookup)
		if err != nil {
			t.Fatalf("operation %d: payload refs: %v", i, err)
		}
		for _, ref := range refs {
			exists, err := store.GetBlockExists(ctx, ref)
			if err != nil || !exists {
				t.Fatalf("operation %d is durable but its root %s is not stored: exists=%v err=%v",
					i, ref.MarshalString(), exists, err)
			}
		}
	}
	return named
}

// TestSetRootSurvivesCheckpointAndRemount stores a keypair, then reads it
// after the write, after a checkpoint install sweeps the adapter's pages, and
// after a remount replays.
func TestSetRootSurvivesCheckpointAndRemount(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	key, peerID := storeTestKeypair(ctx, t, eng)
	requireKeypair(ctx, t, "after write", eng, key, peerID)

	// Commit enough operations for a checkpoint, whose install sweeps.
	for i := range sobject.MinCheckpointOperations + 1 {
		k := "fill-" + strconv.Itoa(i)
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, k, nil)
			world.ReleaseObjectState(obj)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitCheckpoint(ctx, t, f.space(t))
	requireKeypair(ctx, t, "after checkpoint", eng, key, peerID)

	eng, engRef = f.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	requireKeypair(ctx, t, "after remount", eng, key, peerID)
}

// TestAdmitHoldsEarlyDrains commits one transaction too large for the write
// buffer, whose capacity drains reach only the writer's stage and never the
// candidate's entries, on a Volume that frees every block no root holds once
// the grace passes. After the transaction ended, it collects, reads every
// object at the head, writes a checkpoint over it, and reads them again after
// a remount loads that checkpoint.
func TestAdmitHoldsEarlyDrains(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()

	// Note whether a kept candidate reports blocks drained to its stage.
	var staged atomic.Bool
	defer space_world.SetAdmittedHook(func(c world.Candidate) {
		if c.Staged {
			staged.Store(true)
		}
	})()

	// Create more objects in one transaction than the buffer's 4,096 entries.
	keys := make([]string, 6000)
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		for i := range keys {
			keys[i] = "drain-" + strconv.Itoa(i)
			obj, err := ws.CreateObject(ctx, keys[i], nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !staged.Load() {
		t.Fatal("no candidate reported a drain to its stage: the test no longer covers one")
	}

	// readAll fails unless the head serves every object promptly: a page the
	// collector freed would leave a read waiting for good, so any bound finds
	// it. Natively a read takes well under a second. Under GoScript the first
	// read of the 6,000 objects took 8.5 s to 16.2 s on a loaded host, so that
	// runtime gets three times the native bound.
	readLimit := 20 * time.Second
	if runtime.GOOS == "js" {
		readLimit = 60 * time.Second
	}
	readAll := func(when string) {
		t.Helper()
		start := time.Now()
		readCtx, readCancel := context.WithTimeout(ctx, readLimit)
		defer readCancel()
		if err := hasObjects(readCtx, eng, keys...); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		t.Logf("%s: read %d objects in %v", when, len(keys), time.Since(start))
	}

	// Collect past the grace with the writer's stage released, then read.
	f.collect(t)
	readAll("after a collection")

	// Write a checkpoint over the transaction, collect, and read it back from
	// a remount.
	for i := range sobject.MinCheckpointOperations + 1 {
		k := "fill-" + strconv.Itoa(i)
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, k, nil)
			world.ReleaseObjectState(obj)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitCheckpoint(ctx, t, f.space(t))
	f.collect(t)
	eng, engRef = f.remount(ctx, t, eng, engRef)
	readAll("after a checkpoint and a remount")
}

// TestSetRootReplaysAboveStoredWorld remounts before any stored World covers
// a KeypairUpdateOp, so the restart drops every kept page and replay applies
// the operation again: the block it set must be durable.
func TestSetRootReplaysAboveStoredWorld(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	key, peerID := storeTestKeypair(ctx, t, eng)
	if h := checkpointHeight(ctx, t, f.space(t)); h != 0 {
		t.Fatalf("checkpoint at %d covers the operation; the test needs it above", h)
	}

	eng, engRef = f.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	requireKeypair(ctx, t, "after remount", eng, key, peerID)
}

// TestSetRootNeverDurableUnheld tries to find a durable operation that
// references a root the store may drop: after a write abandoned between its
// hold and its operation's state write, and after a power cut at each point of
// a write on a store that orders the hold before that state write.
//
// With the admission root moves queued for the durable step, a write's wait
// ends at its deadline, which releases its writer's stage, before its moves
// land. A collection then frees every block no root, kept page or open stage
// holds, and the moves either land or are lost as in a crash.
func TestSetRootNeverDurableUnheld(t *testing.T) {
	t.Run("abandoned", testSetRootAbandoned)
	t.Run("power cut", testSetRootPowerCut)
	t.Run("deferred land", func(t *testing.T) { testSetRootDeferred(t, false) })
	t.Run("deferred crash", func(t *testing.T) { testSetRootDeferred(t, true) })
	t.Run("deferred borrowed payload", func(t *testing.T) { testSetRootDeferredBorrowed(t, "off") })
	t.Run("deferred borrowed payload expected", func(t *testing.T) { testSetRootDeferredBorrowed(t, "on") })
}

// testSetRootDeferred holds a write's queued root moves before they land until
// the write's durability wait ends at its deadline and its writer's stage is
// released, frees every block nothing holds, then lets the moves land, or
// with crash drops them unstored and remounts. Every stored operation's roots
// must be stored after another collection. A landed write must read back
// whole, and a crashed one must leave no object.
func testSetRootDeferred(t *testing.T, crash bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	t.Setenv(space_world.DeferredRootMoveEnv, "on")
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, maxPending: 4096, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()
	key, peerID := storeTestKeypair(ctx, t, eng)

	// Let the quiet Space's first cursor save land, whose root moves land
	// every queued move without the landing hook, before the hooked write.
	if err := adapterOf(ctx, t, eng).WaitCursorSaved(ctx); err != nil {
		t.Fatalf("the first replay cursor save did not land: %v", err)
	}

	// Stop the next write's moves before they land.
	errCrash := errors.New("crashed before the durable step")
	var queued atomic.Bool
	reached, resume := make(chan struct{}), make(chan struct{})
	clearLand := space_world.SetLandHook(func(q bool) error {
		if !q {
			return nil
		}
		queued.Store(true)
		close(reached)
		<-resume
		if crash {
			return errCrash
		}
		return nil
	})
	defer clearLand()

	// End its wait at the deadline, which releases its writer's stage.
	t.Setenv(world_block.DurabilityTimeoutEnv, "300ms")
	data := make([]byte, 3<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	werr := make(chan error, 1)
	go func() { werr <- writeBlob(ctx, eng, "deferred", data) }()
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("the write queued no root move")
	}
	if err := <-werr; !errors.Is(err, world.ErrDurabilityUnknown) {
		t.Fatalf("write before its moves landed returned %v, want an unknown outcome", err)
	}

	// Free what nothing holds, then land or lose the moves.
	collectDecoy(ctx, t, f)
	close(resume)
	clearLand()
	if crash {
		eng, engRef = f.remount(ctx, t, eng, engRef)
	}

	// Another write lets the adapter drop the holds of a lost write.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "after-deferred", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	collectDecoy(ctx, t, f)
	requireDurableSetRoots(ctx, t, f.space(t), optypes.LookupWorldOp)
	requireKeypair(ctx, t, "after the deferred write", eng, key, peerID)
	got, found, err := readBlob(ctx, eng, "deferred")
	switch {
	case err != nil:
		t.Fatalf("deferred blob: %v; %s", err, f.collectReport(ctx))
	case crash && found:
		t.Fatal("a write whose moves were lost applied")
	case !crash && !found:
		t.Fatal("a write whose moves landed did not apply")
	case found && !bytes.Equal(got, data):
		t.Fatalf("deferred blob read %d bytes, want %d", len(got), len(data))
	}
	if !queued.Load() {
		t.Fatal("no admission queued a root move")
	}
}

// collectDecoy stores a block only a released stage held, collects, and
// requires the collection to have freed it, so a test that checks what a
// collection kept knows the collection freed what nothing held.
func collectDecoy(ctx context.Context, t *testing.T, f *adapterFixture) {
	t.Helper()
	store := f.space(t).GetBlockStore()
	stage, release, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	decoy, _, err := stage.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true})
	release()
	if err != nil {
		t.Fatal(err)
	}
	before := f.freed
	f.collect(t)
	// Local collection frees the decoy; once local storage misses, the peer
	// layer may report ErrUnavailable before P2P auto-start decides.
	if _, found, err := store.GetBlock(ctx, decoy); (err != nil && !errors.Is(err, block.ErrUnavailable)) || found {
		t.Fatalf("the collection kept a block nothing held: found %v, %v; %s", found, err, f.collectReport(ctx))
	}
	t.Logf("the collection freed %d blocks", f.freed-before)
}

// adapterOf returns the Adapter that serves eng.
func adapterOf(ctx context.Context, t *testing.T, eng world.Engine) *space_world.Adapter {
	t.Helper()
	var adapter *space_world.Adapter
	if err := world.AccessEngine(ctx, eng, func(_ context.Context, e world.Engine) error {
		adapter = e.(*space_world.Engine).GetAdapter()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return adapter
}

// pauseFirstLanding stops the first durable step that has a queued root move
// before its moves land. reached closes when it stops, and resume lets it go
// on, closed at the latest when the test ends.
func pauseFirstLanding(t *testing.T) (reached chan struct{}, resume func()) {
	reached = make(chan struct{})
	release := make(chan struct{})
	var once, resumed atomic.Bool
	clear := space_world.SetLandHook(func(q bool) error {
		if q && once.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
		return nil
	})
	resume = func() {
		if resumed.CompareAndSwap(false, true) {
			close(release)
		}
	}
	t.Cleanup(func() {
		resume()
		clear()
	})
	return reached, resume
}

// testSetRootDeferredBorrowed writes two objects whose root is one payload
// that only an outside stage holds. The first write queues the strict move
// that holds the payload and stops before it lands. The second finds the
// payload held by that queued move and queues no move of it. The stage then
// ends and a collection frees the payload, so the first move's landing is
// refused, and neither write may leave a durable operation naming it, with or
// without ExpectedWrite.
func testSetRootDeferredBorrowed(t *testing.T, expectWrite string) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	t.Setenv(space_world.ExpectWriteEnv, expectWrite)
	t.Setenv(space_world.DeferredRootMoveEnv, "on")
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer engRef.Release()
	adapter := adapterOf(ctx, t, eng)

	// Let the quiet Space's first cursor save land. Its root moves land every
	// queued move without the landing hook, so a save that had not landed
	// would land the first write's moves while the stage holds the payload.
	if err := adapter.WaitCursorSaved(ctx); err != nil {
		t.Fatalf("the first replay cursor save did not land: %v", err)
	}

	// A payload only the stage holds.
	store := f.space(t).GetBlockStore()
	stage, release, err := block.OpenStage(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	payload, _, err := stage.PutBlock(ctx, []byte("only the stage holds this payload"), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}

	// Stop the first write's moves before they land.
	reached, resume := pauseFirstLanding(t)
	t.Setenv(world_block.DurabilityTimeoutEnv, "300ms")
	write := func(key string) error {
		return world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, key, nil)
			defer world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			ref, _, err := obj.GetRootRef(ctx)
			if err != nil {
				return err
			}
			expected := world.ObjectRootExpectation(ref).Clone()
			ref.RootRef = payload
			_, err = obj.SetRootRef(ctx, ref, expected)
			return err
		})
	}
	first := make(chan error, 1)
	go func() { first <- write("borrowed-first") }()
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("the first write queued no root move")
	}
	if err := <-first; !errors.Is(err, world.ErrDurabilityUnknown) {
		t.Fatalf("first write returned %v, want an unknown outcome", err)
	}
	if err := write("borrowed-second"); !errors.Is(err, world.ErrDurabilityUnknown) {
		t.Fatalf("second write returned %v, want an unknown outcome", err)
	}

	// End the stage, free the payload, then let the refused landing drop.
	release()
	collectDecoy(ctx, t, f)
	if _, found, err := store.GetBlock(ctx, payload); (err != nil && !errors.Is(err, block.ErrUnavailable)) || found {
		t.Fatalf("the collection kept the released payload: found %v, %v", found, err)
	}
	resume()
	if err := adapter.Acknowledge(ctx); err != nil {
		t.Fatal(err)
	}
	requireDurableSetRoots(ctx, t, f.space(t), optypes.LookupWorldOp)
}

// testSetRootAbandoned tries to find a durable operation that
// references a root the store may drop. After each write, and with no
// checkpoint, it reads every stored operation above the checkpoint, the way a
// restart or an account replica does, and requires each root the operation's
// payload refs list to be in the durable store: a KeypairUpdateOp's staged
// root, and an object root whose graph nests chunk blocks below it, which must
// read back whole after a remount. The holds commit with write ordering only,
// as on a store whose state writes order them. A write abandoned after its
// hold and before its operation's state write, as a crash between them leaves
// it, must leave no operation behind, and after a remount and a collection
// that frees every block no root holds, no stored operation may name a block
// the collection freed.
func testSetRootAbandoned(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	defer space_world.ForceOrderedHolds()()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	so := f.space(t)

	// The staged root of a World operation.
	key, peerID := storeTestKeypair(ctx, t, eng)
	if named := requireDurableSetRoots(ctx, t, so, optypes.LookupWorldOp); named == 0 {
		t.Fatalf("no stored operation names a set root; is %s=off?", "SPACEWAVE_WORLD_SET_ROOT_HOLDS")
	}

	// A root whose graph nests blocks below it.
	data := make([]byte, 3<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, "nested", func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireDurableSetRoots(ctx, t, so, optypes.LookupWorldOp)
	if h := checkpointHeight(ctx, t, so); h != 0 {
		t.Fatalf("checkpoint at %d covers the operations; the test needs them above", h)
	}

	// Abandon a write with nested blocks after its ordered hold, before its
	// operation's state write.
	abandon := errors.New("abandoned after the hold")
	var ordered atomic.Bool
	clearHeld := space_world.SetHeldHook(func(o bool) error {
		ordered.Store(o)
		return abandon
	})
	lost := make([]byte, len(data))
	if _, err := rand.Read(lost); err != nil {
		t.Fatal(err)
	}
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, "abandoned", func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, lost, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		return err
	})
	clearHeld()
	if err == nil {
		t.Fatal("abandoned write committed")
	}
	if !ordered.Load() {
		t.Fatal("abandoned write's hold was not ordered")
	}

	// Remount and read both through replay.
	eng, engRef = f.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	requireKeypair(ctx, t, "after remount", eng, key, peerID)

	// Free every block no root holds, after another write lets the adapter
	// drop what it held for the abandoned one: every stored operation's roots
	// must stay, and the abandoned write must have left no operation.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "after-abandon", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	requireDurableSetRoots(ctx, t, so, optypes.LookupWorldOp)
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		obj, found, err := ws.GetObject(ctx, "abandoned")
		world.ReleaseObjectState(obj)
		if err == nil && found {
			return errors.New("abandoned write applied")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var got []byte
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := ws.GetObject(ctx, "nested")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			got, err = blob.FetchToBytes(ctx, bcs)
			return err
		})
		return err
	}); err != nil {
		t.Fatalf("nested blob after remount: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("nested blob after remount read %d bytes, want %d", len(got), len(data))
	}
}

// testSetRootPowerCut cuts power under writes on the s4db store the desktop
// runs, which orders each admitted write's hold before its operation's state
// write: write n loses power at its n-th device call, counting the deadline
// flush that may follow it, and the device keeps what a power loss could
// leave. Since the hold commits ordered, every call comes after it. After each
// cut it boots again and, before the World engine starts and replay holds
// anything, frees every block no durable hold keeps. Every stored operation's
// roots must then be stored, and every blob that reads back must read whole.
// A blob that read back after an earlier cut, or whose write returned
// without an error, must read back after every later one. A write returns
// after its cut when its state commit failed: the store may still show the
// commit, so the write must report its outcome unknown rather than stored.
// The cuts end at the first write that makes no call at its cut point. At least
// one cut must lose a write after its hold, or the run did not test the
// window the ordering closes.
func testSetRootPowerCut(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	lookup := optypes.LookupWorldOp
	dev := device.NewMemory()
	f := newAdapterFixtureOn(t, fixtureOpts{dev: dev, frees: true, opTypes: &space_world.OpTypes{Lookup: lookup}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()
	key, peerID := storeTestKeypair(ctx, t, eng)

	// Note each hold an admitted write takes, and any that was not ordered.
	var held, unordered atomic.Bool
	defer space_world.SetHeldHook(func(ordered bool) error {
		held.Store(true)
		unordered.Store(unordered.Load() || !ordered)
		return nil
	})()

	// write stores a blob with nested chunks under k.
	blobs := make(map[string][]byte)
	write := func(k string) error {
		data := make([]byte, 1<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		blobs[k] = data
		wctx, wcancel := context.WithTimeout(ctx, 20*time.Second)
		defer wcancel()
		return writeBlob(wctx, eng, k, data)
	}

	// Write once uncut, which must hold ordered on s4db.
	if err := write("uncut"); err != nil {
		t.Fatal(err)
	}
	if unordered.Load() || !held.Load() {
		t.Fatal("the write on s4db took no ordered hold")
	}

	// check boots after a power cut, frees what no durable hold keeps, and
	// reads every blob back. found holds each blob that must read back.
	found := map[string]bool{"uncut": true}
	check := func(phase string, seed uint64) {
		t.Helper()
		engRef.Release()
		f.powerCut(t, seed)
		f.collect(t)
		requireDurableSetRoots(ctx, t, f.space(t), lookup)
		eng, engRef = f.start(t)
		requireKeypair(ctx, t, phase, eng, key, peerID)
		for k, data := range blobs {
			got, ok, err := readBlob(ctx, eng, k)
			if err != nil {
				t.Fatalf("%s: blob %s: %v; %s", phase, k, err, f.collectReport(ctx))
			}
			if !ok {
				if found[k] {
					t.Fatalf("%s: durable blob %s is gone", phase, k)
				}
				continue
			}
			found[k] = true
			if !bytes.Equal(got, data) {
				t.Fatalf("%s: blob %s read %d bytes, want %d", phase, k, len(got), len(data))
			}
		}
	}

	// Cut power at each device call of a write and the flush that follows
	// it. A write that returned before its cut may still wait in the queue
	// at the next boot, so the final boot checks it.
	var heldCut []string
	acked := []string{"uncut"}
	cuts := 0
	for n := range 64 {
		k := "cut-" + strconv.Itoa(n)
		held.Store(false)
		dev.CrashAfter(n)
		if err := write(k); err == nil {
			acked = append(acked, k)
		}

		// Wait out the ordered flush deadline for the cut.
		select {
		case <-f.bootDev.cut:
		case <-time.After(3 * time.Second):
		}
		if !f.bootDev.isCut() {
			dev.CrashAfter(-1)
			break
		}
		cuts++
		if held.Load() {
			heldCut = append(heldCut, k)
		}
		check("after cut "+strconv.Itoa(n), uint64(n))
	}
	check("after a clean boot", uint64(cuts))
	for _, k := range acked {
		if !found[k] {
			t.Fatalf("write %s returned without an error but is gone", k)
		}
	}
	if unordered.Load() {
		t.Fatal("a write on s4db took a hold that was not ordered")
	}

	// Require a cut between a hold and its operation's durable state write.
	window := 0
	for _, k := range heldCut {
		if !found[k] {
			window++
		}
	}
	if window == 0 {
		t.Fatalf("no cut of %d landed between a hold and its operation's state write", cuts)
	}
	t.Logf("%d cuts, %d after the hold and before the state write was durable", cuts, window)
}

// writeBlob stores data as a blob in a new object at k.
func writeBlob(ctx context.Context, eng world.Engine, k string, data []byte) error {
	return world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, k, func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		return err
	})
}

// readBlob reads the blob of the object at k, reporting whether it exists.
// A block the store lost fails the read once its timeout passes.
func readBlob(ctx context.Context, eng world.Engine, k string) ([]byte, bool, error) {
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var got []byte
	var found bool
	err := world.ExecTransaction(rctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		obj, ok, err := ws.GetObject(ctx, k)
		defer world.ReleaseObjectState(obj)
		if err != nil || !ok {
			return err
		}
		found = true
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			got, err = blob.FetchToBytes(ctx, bcs)
			return err
		})
		return err
	})
	return got, found, err
}

// rewriteOpTypeID is the type ID of rewriteOp.
const rewriteOpTypeID = "test/space-world/rewrite"

// rewriteOp sets the root of its object twice, then creates an object with a
// root and deletes it, all in one World operation.
type rewriteOp struct {
	*world_mock.MockWorldOp
}

// TypeID returns the operation type identifier.
func (o *rewriteOp) TypeID() string {
	return rewriteOpTypeID
}

// ApplyWorldOp writes the object's root twice and a doomed object's once.
func (o *rewriteOp) ApplyWorldOp(ctx context.Context, le *logrus.Entry, ws world.WorldState, sender peer.ID) (bool, error) {
	if sys, err := world_mock.NewMockWorldOp(o.GetObjectKey(), o.GetNextMsg()+" first").ApplyWorldOp(ctx, le, ws, sender); err != nil {
		return sys, err
	}
	if sys, err := o.MockWorldOp.ApplyWorldOp(ctx, le, ws, sender); err != nil {
		return sys, err
	}
	doomed := o.GetObjectKey() + "-doomed"
	obj, _, err := world.CreateWorldObject(ctx, ws, doomed, func(bcs *block.Cursor) error {
		bcs.SetBlock(&block_mock.Example{Msg: "doomed"}, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		return true, err
	}
	_, err = ws.DeleteObject(ctx, doomed)
	return true, err
}

// lookupRewriteOp resolves rewriteOp.
func lookupRewriteOp(_ context.Context, opTypeID string) (world.Operation, error) {
	if opTypeID != rewriteOpTypeID {
		return nil, nil
	}
	return &rewriteOp{MockWorldOp: &world_mock.MockWorldOp{}}, nil
}

// rewriteMsgs reads the mock block at each root through ws, using the
// transform of the object at key, and returns the messages in order.
func rewriteMsgs(ctx context.Context, ws world.WorldState, key string, roots []*block.BlockRef) ([]string, error) {
	obj, err := world.MustGetObject(ctx, ws, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	objRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	msgs := make([]string, len(roots))
	for i, root := range roots {
		ref := objRef.CloneVT()
		ref.RootRef = root
		if err := ws.AccessWorldState(ctx, ref, func(cursor *bucket_lookup.Cursor) error {
			_, bcs := cursor.BuildTransaction(nil)
			blk, err := block.UnmarshalBlock[block_mock.Example](ctx, bcs)
			msgs[i] = blk.GetMsg()
			return err
		}); err != nil {
			return nil, err
		}
	}
	return msgs, nil
}

// TestSetRootKeepsFinalRoot applies one operation that sets an object's root
// twice and sets and deletes another's. With the changelog off the stored
// operation records only the first object's final root. With it on, the
// committed changelog links every root the operation set, so the operation
// records each of them, final roots first. Every root it records is durable
// once the write returns and reads back after a remount that replays it.
func TestSetRootKeepsFinalRoot(t *testing.T) {
	for _, tc := range []struct {
		name      string
		changelog bool
		want      []string
	}{
		{"changelog off", false, []string{"final"}},
		{"changelog on", true, []string{"final", "final first", "doomed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			lookup := world.LookupOpSlice{optypes.LookupWorldOp, lookupRewriteOp}.LookupOp
			f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: lookup}})
			eng, engRef := f.start(t)
			so := f.space(t)

			// Choose the changelog and create the object.
			if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
				settings := &space_world.SpaceSettings{ChangelogEnabled: tc.changelog}
				if _, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", settings, true, time.Now()); err != nil {
					return err
				}
				obj, err := ws.CreateObject(ctx, "rewritten", nil)
				world.ReleaseObjectState(obj)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
				_, _, err := ws.ApplyWorldOp(ctx, &rewriteOp{MockWorldOp: world_mock.NewMockWorldOp("rewritten", "final")}, "")
				return err
			}); err != nil {
				t.Fatal(err)
			}

			// Read the roots the stored operation records.
			requireDurableSetRoots(ctx, t, so, lookup)
			var roots []*block.BlockRef
			for _, tx := range storedTxs(ctx, t, so) {
				if tx.GetTxApplyWorldOp().GetOperationTypeId() == rewriteOpTypeID {
					roots = tx.GetTxApplyWorldOp().GetSetRoots()
				}
			}
			if h := checkpointHeight(ctx, t, so); h != 0 {
				t.Fatalf("checkpoint at %d covers the operation; the test needs it above", h)
			}

			// Remount before any stored World covers the operation
			// and read every recorded root back.
			eng, engRef = f.remount(ctx, t, eng, engRef)
			defer engRef.Release()
			var got []string
			if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
				var err error
				got, err = rewriteMsgs(ctx, ws, "rewritten", roots)
				return err
			}); err != nil {
				t.Fatalf("set roots after remount: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("operation names set roots holding %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSetRootReplacedInTx records roots that one transaction sets and then
// replaces or deletes, as a GLaDOS drain does when it creates a light and then
// updates it. The stored batch references each recorded root, so each must be
// durable even though the committed World reaches none of them.
func TestSetRootReplacedInTx(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer engRef.Release()
	so := f.space(t)

	// Create an object, then replace its root.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, "light", func(bcs *block.Cursor) error {
			bcs.SetBlock(&block_mock.Example{Msg: "green"}, true)
			return nil
		})
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(&block_mock.Example{Msg: "yellow"}, true)
			return nil
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Create an object, then delete it.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, ws, "scratch", func(bcs *block.Cursor) error {
			bcs.SetBlock(&block_mock.Example{Msg: "scratch"}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, err = ws.DeleteObject(ctx, "scratch")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	requireDurableSetRoots(ctx, t, so, optypes.LookupWorldOp)
}

// TestPayloadBuiltInTx applies a payload operation whose payload the
// transaction builds and the committed World does not reach: an append to a
// file re-chunks the written blob into the file. The stored operation
// references the blob's root, so it must be durable.
func TestPayloadBuiltInTx(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer engRef.Release()
	so := f.space(t)

	// Create the filesystem and a file in it.
	ts := time.Now()
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		if _, _, err := unixfs_world.FsInit(ctx, ws, "", "fs", unixfs_world.FSType_FSType_FS_NODE, nil, false, ts); err != nil {
			return err
		}
		obj, _, err := ws.GetObject(ctx, "fs")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = unixfs_world.FsMknod(ctx, obj, "", unixfs_world.FSType_FSType_FS_NODE, [][]string{{"f"}}, unixfs.NewFSCursorNodeType_File(), 0o644, ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Append to the file, building the payload blob in the transaction.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, _, err := ws.GetObject(ctx, "fs")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = unixfs_world.FsWriteAt(ctx, ws, obj, "", unixfs_world.FSType_FSType_FS_NODE, []string{"f"}, 0, []byte("appended"), ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.collect(t)
	requireDurableSetRoots(ctx, t, so, optypes.LookupWorldOp)
}

// rebuiltOpTypeID is the type ID of rebuiltOp.
const rebuiltOpTypeID = "test/space-world/rebuilt"

// rebuiltOp sets the root of its object to a blob with nested chunks that it
// builds from its message each time it applies.
type rebuiltOp struct {
	*world_mock.MockWorldOp
}

// TypeID returns the operation type identifier.
func (o *rebuiltOp) TypeID() string {
	return rebuiltOpTypeID
}

// rebuiltBlob returns the blob msg stands for.
func rebuiltBlob(msg string) []byte {
	return bytes.Repeat([]byte(msg+" of a blob the operation builds again. "), 40000)
}

// ApplyWorldOp builds the blob and sets the object's root to it.
func (o *rebuiltOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	// Open the object the operation writes.
	obj, err := world.MustGetObject(ctx, ws, o.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return true, err
	}

	// Replace its root with the blob.
	_, _, err = world.AccessObjectState(world.WithRebuiltRoot(ctx), obj, true, func(bcs *block.Cursor) error {
		bcs.ClearAllRefs()
		_, err := blob.BuildBlobWithBytes(ctx, rebuiltBlob(o.GetNextMsg()), bcs)
		return err
	})
	return true, err
}

// lookupRebuiltOp resolves rebuiltOp.
func lookupRebuiltOp(_ context.Context, opTypeID string) (world.Operation, error) {
	if opTypeID != rebuiltOpTypeID {
		return nil, nil
	}
	return &rebuiltOp{MockWorldOp: &world_mock.MockWorldOp{}}, nil
}

// TestRebuiltRootReplaysAboveStoredWorld applies operations that build the
// root they set, on a Volume that frees what nothing holds. The stored
// operations name no root and the store lacks the blocks beneath it, yet the
// object reads whole after a remount that drops every kept page, and again
// after a checkpoint, a collection and another remount.
func TestRebuiltRootReplaysAboveStoredWorld(t *testing.T) {
	for _, tc := range []struct {
		name      string
		changelog bool
	}{
		{"changelog off", false},
		{"changelog on", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testRebuiltRootReplays(t, tc.changelog)
		})
	}
}

// testRebuiltRootReplays is TestRebuiltRootReplaysAboveStoredWorld on a World
// with or without a changelog, whose entries link the replaced root too.
func testRebuiltRootReplays(t *testing.T, changelog bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	lookup := world.LookupOpSlice{optypes.LookupWorldOp, lookupRebuiltOp}.LookupOp
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: lookup}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()

	// Create the object, then set its root twice.
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		settings := &space_world.SpaceSettings{ChangelogEnabled: changelog}
		if _, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", settings, true, time.Now()); err != nil {
			return err
		}
		obj, err := ws.CreateObject(ctx, "rebuilt", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"first", "second"} {
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			_, _, err := ws.ApplyWorldOp(ctx, &rebuiltOp{MockWorldOp: world_mock.NewMockWorldOp("rebuilt", msg)}, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// requireBlob fails unless the object holds the second blob.
	requireBlob := func(phase string) {
		t.Helper()
		got, found, err := readBlob(ctx, eng, "rebuilt")
		if err != nil || !found || !bytes.Equal(got, rebuiltBlob("second")) {
			t.Fatalf("%s: read %d bytes, found %v: %v", phase, len(got), found, err)
		}
	}
	requireBlob("after the writes")

	// The operations name no root, and the store holds none.
	applied := 0
	for _, tx := range storedTxs(ctx, t, f.space(t)) {
		for _, sub := range append([]*world_block_tx.Tx{tx}, tx.GetTxBatch().GetTxs()...) {
			if sub.GetTxApplyWorldOp().GetOperationTypeId() != rebuiltOpTypeID {
				continue
			}
			applied++
			if n := len(sub.GetTxApplyWorldOp().GetSetRoots()); n != 0 {
				t.Fatalf("the operation names %d set roots, want none", n)
			}
		}
	}
	if applied != 2 {
		t.Fatalf("found %d stored operations above the checkpoint, want 2", applied)
	}
	var root *block.BlockRef
	if err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		obj, err := world.MustGetObject(ctx, ws, "rebuilt")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		ref, _, err := obj.GetRootRef(ctx)
		root = ref.GetRootRef().Clone()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if exists, err := f.space(t).GetBlockStore().GetBlockExists(ctx, root); err != nil || exists {
		t.Fatalf("the store holds the rebuilt root before a stored World does: %v, %v", exists, err)
	}

	// Replay builds it again.
	f.collect(t)
	eng, engRef = f.remount(ctx, t, eng, engRef)
	requireBlob("after a remount above the stored World")

	// A checkpoint stores it.
	for i := range sobject.MinCheckpointOperations + 1 {
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, "fill-"+strconv.Itoa(i), nil)
			world.ReleaseObjectState(obj)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitCheckpoint(ctx, t, f.space(t))
	f.collect(t)
	requireBlob("after a checkpoint")
	eng, engRef = f.remount(ctx, t, eng, engRef)
	requireBlob("after a checkpoint and a remount")
}

// TestCheckpointsForgetStoredPages writes one object per operation in turn
// over many objects, so every World shares most of its pages with the Worlds
// around it, on a Volume that frees what nothing holds. Once each checkpoint
// installs, memory keeps only pages of the few operations around it, however
// many pages the World gathered, and the store gains only new ones. A snapshot
// opened between two checkpoints, whose World no checkpoint stored, still
// reads whole after the checkpoints that replaced its pages and a collection.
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
// and they leave memory after the release. Without a pin they are gone.
func TestMemoryPinKeepsReplacedRoot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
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
