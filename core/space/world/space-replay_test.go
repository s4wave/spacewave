package space_world

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space/world/cursorcodec"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// newWorldReplay returns a transient replay over an in-memory Volume that
// runs World transactions, and the World it initialized.
func newWorldReplay(t *testing.T) (*spaceReplay, *InnerState) {
	// Open the bucket.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	tb, err := db_testbed.NewTestbed(ctx, logrus.NewEntry(log), db_testbed.WithVolumeConfig(&volume_kvtxinmem.Config{
		VolumeConfig: &volume_controller.Config{GcIntervalDur: "1h"},
		StoreConfig:  &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: time.Hour.String()},
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	cursor, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)

	// Build the adapter and its replay.
	a := &Adapter{
		rootLedger: rootLedger{moves: newRootMoveQueue(false)},
		le:         logrus.NewEntry(log),
		opts:       AdapterOptions{Bus: tb.Bus, StepFactorySet: tb.StepFactorySet},
		bucketID:   tb.BucketId,
		so:         &bucketObject{store: &bucketStore{StoreOps: cursor.GetRawBucket()}},
		pages:      block.NewPendingStore(cursor.GetRawBucket(), 1<<20),
		cursors:    cursorcodec.New(logrus.NewEntry(log), tb.Bus, tb.StepFactorySet, nil, true),
	}
	r := &spaceReplay{a: a, stage: newReplayStage(a.pages)}
	t.Cleanup(r.close)

	// Initialize a World whose first commit writes its root.
	conf, err := buildDefaultTransformConf()
	if err != nil {
		t.Fatal(err)
	}
	start, reason, err := r.applyInit(ctx, &InitWorldOp{TransformConf: conf}, &InnerState{})
	if err != nil || reason != "" {
		t.Fatal(reason, err)
	}
	return r, start
}

// createOn commits a World transaction on prev that creates key.
func createOn(ctx context.Context, t *testing.T, r *spaceReplay, prev *InnerState, key string) *InnerState {
	t.Helper()
	next, reason, err := r.commitOn(ctx, prev, "create failed", func(btx *world_block.EngineTx) (bool, error) {
		obj, err := btx.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		return err == nil, err
	})
	if err != nil || reason != "" {
		t.Fatal(reason, err)
	}
	return next
}

// hasKeys reports which of keys the World state holds, on the replay engine.
func hasKeys(ctx context.Context, t *testing.T, r *spaceReplay, state *InnerState, keys ...string) []bool {
	t.Helper()
	engine, err := r.bind(ctx, state.GetHeadRef())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := engine.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	out := make([]bool, len(keys))
	for i, key := range keys {
		var obj world.ObjectState
		obj, out[i], err = tx.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestSeededWorldStartsInTheConfiguredFormat checks that the first change to a
// World seeded with only its transform, as a cloud Space is created, writes the
// root SpaceInitWorldOp describes, on an adapter configured with none. It
// fails when the change runs on the empty root, which starts the World in the
// kv format with a changelog.
func TestSeededWorldStartsInTheConfiguredFormat(t *testing.T) {
	// Seed a World that specifies only its transform, and create a key on
	// it.
	ctx := t.Context()
	r, start := newWorldReplay(t)
	seeded := &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{TransformConf: start.GetHeadRef().GetTransformConf()}},
	}
	next := createOn(ctx, t, r, seeded, "a")
	if got := hasKeys(ctx, t, r, next, "a"); !got[0] {
		t.Fatal("the seeded World lost its first change")
	}

	// Read the World's root.
	engine, err := r.bind(ctx, next.GetHeadRef())
	if err != nil {
		t.Fatal(err)
	}
	var root *world_block.World
	err = engine.AccessWorldState(ctx, nil, func(cursor *bucket_lookup.Cursor) error {
		_, bcs := cursor.BuildTransaction(nil)
		root, err = world_block.UnmarshalWorld(ctx, bcs)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if root.GetFormat() != world_block.NewestWorldFormat || !root.GetLastChangeDisable() {
		t.Fatalf("seeded World root has format %v and changelog disabled %v", root.GetFormat(), root.GetLastChangeDisable())
	}

	// Require the engine to report the same layout its log line names.
	if format, ok := engine.GetFormat(); !ok || format != world_block.NewestWorldFormat {
		t.Fatalf("engine reports format %v (ok %v)", format, ok)
	}
}

// TestReplayMovesEngineToAnotherWorld checks that a replay whose next
// operation runs on another World than its engine serves, as after an adopted
// own candidate or a reorder, moves the engine there rather than building a
// new one, and that the operation then sees that World, not the one the
// engine served. It fails when bind rebuilds the engine for another World.
func TestReplayMovesEngineToAnotherWorld(t *testing.T) {
	ctx := t.Context()
	r, start := newWorldReplay(t)

	// Build a then b on the initial World.
	first := createOn(ctx, t, r, start, "a")
	engine := r.engine
	second := createOn(ctx, t, r, first, "b")
	if r.engine != engine {
		t.Fatal("a commit on the engine's own head rebuilt the engine")
	}

	// Branch from the first World: the engine moves back to it.
	branch := createOn(ctx, t, r, first, "c")
	if r.engine != engine {
		t.Fatal("an operation on another World rebuilt the replay engine")
	}
	if got := hasKeys(ctx, t, r, branch, "a", "b", "c"); !got[0] || got[1] || !got[2] {
		t.Fatalf("the branch holds a, b, c = %v, want true, false, true", got)
	}
	if got := hasKeys(ctx, t, r, second, "a", "b", "c"); !got[0] || !got[1] || got[2] {
		t.Fatalf("the second World holds a, b, c = %v, want true, true, false", got)
	}
	if r.engine != engine {
		t.Fatal("reading another World rebuilt the replay engine")
	}
}

// TestSpaceCursorsProveOnlyStoredBlocks checks that every cursor kind the
// adapter builds over its pages, and a cursor rebuilt over one's base store as
// the release encoder builds it, reads a block the pages keep in memory but
// never reports it as stored. A proof that counted it would skip a subtree
// that a Sweep can forget. block.KeepsBlocks requires each new cursor kind
// over the pages to join this test.
//
// It also probes a cursor over block.ForwardRoots wrapping the pages, which no
// production path builds: the wrapper holds the pages behind its StoreOps
// field and does not forward GetStoredStore, since forwarding it would drop an
// outer wrapper's own existence check. The probe requires the checks below to
// catch that cursor reporting the kept block as stored, so a new cursor kind
// built over such a wrapper fails this test rather than passing it.
func TestSpaceCursorsProveOnlyStoredBlocks(t *testing.T) {
	// Keep a block in the pages that the Volume does not store.
	ctx := t.Context()
	r, start := newWorldReplay(t)
	kept, _, err := r.a.pages.PutBlock(ctx, []byte("kept in the pages"), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}

	// Build the serving, replay and read-checkpoint cursors.
	head := start.GetHeadRef()
	serving, err := r.a.newCursor(ctx, r.a.pages, head)
	if err != nil {
		t.Fatal(err)
	}
	defer serving.Release()
	replay, err := r.a.newCursor(ctx, r.store(), head)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Release()
	checkpoint := (&readCheckpointEngine{}).readOnlyCursor(ctx, serving, nil)
	defer checkpoint.Release()

	// Add a cursor rebuilt over each one's base store.
	built := map[string]*bucket_lookup.Cursor{"serving": serving, "replay": replay, "read checkpoint": checkpoint}
	cursors := maps.Clone(built)
	for name, c := range built {
		rebuilt := bucket_lookup.NewCursor(ctx, nil, r.a.le, nil, c.GetBaseStore(), nil, c.GetRef(), c.GetOpArgs(), nil)
		defer rebuilt.Release()
		cursors[name+" rebuilt"] = rebuilt
	}

	// Each reads the kept block and proves it absent from storage.
	for _, name := range slices.Sorted(maps.Keys(cursors)) {
		for _, fault := range keptBlockProofFaults(ctx, cursors[name], kept) {
			t.Errorf("%s cursor %s", name, fault)
		}
	}

	// A cursor over ForwardRoots wrapping the pages reads the kept block, and
	// the same checks catch it reporting the block as stored.
	forwarded, err := r.a.newCursor(ctx, block.ForwardRoots{StoreOps: r.a.pages}, head)
	if err != nil {
		t.Fatal(err)
	}
	defer forwarded.Release()
	faults := keptBlockProofFaults(ctx, forwarded, kept)
	if len(faults) != 2 {
		t.Fatalf("ForwardRoots cursor faults = %q, want it to read the kept block and report it stored twice", faults)
	}
}

// keptBlockProofFaults returns how cursor c fails to read the block kept,
// which the pages keep in memory only, or reports it as stored.
func keptBlockProofFaults(ctx context.Context, c *bucket_lookup.Cursor, kept *block.BlockRef) []string {
	// Read the kept block through the cursor's block store.
	var faults []string
	if found, err := c.GetBlockStore().GetBlockExists(ctx, kept); err != nil || !found {
		faults = append(faults, fmt.Sprintf("does not read the kept block: found=%v err=%v", found, err))
	}

	// Prove it absent through the stored view and the raw bucket.
	if found, err := c.HasStoredBlock(ctx, kept); err != nil || found {
		faults = append(faults, fmt.Sprintf("reports the kept block as stored: err=%v", err))
	}
	if found, err := c.GetRawBucket().GetBlockExistsBatch(ctx, []*block.BlockRef{kept}); err != nil || found[0] {
		faults = append(faults, fmt.Sprintf("raw bucket reports the kept block as stored: err=%v", err))
	}
	return faults
}

// TestCursorWaitsPastACheckpoint checks that the adapter stores no replay
// cursor while the positions above the checkpoint are only what the next
// checkpoint covers and the unstable ones after it, and saves it once they
// run replayCursorOperations past it. It fails when the cursor saves within
// the checkpoint cadence, which stores a World between every two checkpoints.
func TestCursorWaitsPastACheckpoint(t *testing.T) {
	f := newReplayFixture(t, 1<<20)
	a, ctx := f.a, t.Context()

	// The stable operations of the next checkpoint and as many unstable ones
	// store nothing.
	for i := range 2*sobject.MinCheckpointOperations - 1 {
		name := "position " + strconv.Itoa(i)
		f.apply(name, f.put(name, 0))
		if err := a.maybeSaveCursor(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a.waitBackground()
	if a.replay.saved != 0 {
		t.Fatalf("the cursor saved at %d positions within the checkpoint cadence", a.replay.saved)
	}

	// The next position, with no checkpoint, saves it.
	f.apply("last", f.put("last", 0))
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	if want := len(a.replay.positions); a.replay.saved != want {
		t.Fatalf("the cursor saved %d positions, want %d", a.replay.saved, want)
	}
}

// TestCursorSavedForQuietSpace checks that a Space with no saved cursor saves
// one as soon as its installed World has a root and a transform, with no
// position above the checkpoint, that a first save which fails is tried again
// at the next call, and that no second one is saved until the cadence is due.
// A reader without the Space's keys, such as the collector's front prover and
// the audit walk, finds the World transform only in the cursor, so it fails
// when a quiet Space stores none. It also checks that a cursor the next load
// ignores leaves the Space without one, so the first save replaces it, and
// that no save writes, and no load accepts, a cursor whose World no store
// holds.
func TestCursorSavedForQuietSpace(t *testing.T) {
	f := newReplayFixture(t, 1<<20)
	a, ctx := f.a, t.Context()

	// A World without a transform saves nothing.
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	if cursor, err := readSavedCursor(ctx, a.so); err != nil || cursor != nil {
		t.Fatalf("a World with no transform saved cursor %v, %v", cursor, err)
	}

	// A save over a base World no store holds fails in the background and
	// leaves the Space without a cursor.
	conf := &block_transform.Config{Steps: []*block_transform.StepConfig{{Id: "test"}}}
	lost := f.entry("lost", 0).Ref
	a.replay.base = &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: lost, TransformConf: conf}},
	}
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	if cursor, err := readSavedCursor(ctx, a.so); err != nil || cursor != nil || a.replay.stored.Load() {
		t.Fatalf("a save over a lost World left cursor %v, %v, stored %v", cursor, err, a.replay.stored.Load())
	}

	// A save whose record write fails in the background leaves the Space
	// without a cursor.
	a.replay.base = &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: f.put("base", 0), TransformConf: conf}},
	}
	so := a.so.(*localStateSpace)
	so.refuse = errors.New("local state refused")
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	so.refuse = nil
	if cursor, err := readSavedCursor(ctx, a.so); err != nil || cursor != nil || a.replay.stored.Load() {
		t.Fatalf("a failed save left cursor %v, %v, stored %v", cursor, err, a.replay.stored.Load())
	}

	// The next call saves a cursor naming the transform.
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	cursor, err := readSavedCursor(ctx, a.so)
	if err != nil || !cursor.World().GetTransformConf().EqualVT(conf) {
		t.Fatalf("quiet Space saved cursor %v, %v, want one naming its transform", cursor, err)
	}

	// The next position, below the cadence, saves nothing more.
	f.apply("next", f.put("next", 0))
	if err := a.maybeSaveCursor(ctx); err != nil {
		t.Fatal(err)
	}
	a.waitBackground()
	if a.replay.saved != 0 {
		t.Fatalf("the cursor saved again at %d positions", a.replay.saved)
	}

	// A load that ignores the cursor, here because the cursor root does not
	// hold its World, leaves the Space without one.
	held := a.cursorWorlds
	a.cursorWorlds = rootSet{name: RootReplayCursor}
	a.replay.stored.Store(false)
	if err := a.loadCursor(ctx); err != nil {
		t.Fatal(err)
	}
	if a.replay.stored.Load() {
		t.Fatal("an ignored cursor marked the Space as having one")
	}
	a.cursorWorlds = held

	// A load ignores a saved cursor whose World the cursor root holds but no
	// store holds, so replay starts from the checkpoint.
	lostState := &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: lost, TransformConf: conf}},
	}
	lostData, err := (&ReplayCursor{Base: lostState, Head: lostState}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	saved, found, err := a.readLocal(ctx, ReplayCursorStoreID, replayCursorKey)
	if err != nil || !found {
		t.Fatalf("reading the saved cursor: %v, found %v", err, found)
	}
	if err := a.writeLocal(ctx, ReplayCursorStoreID, replayCursorKey, lostData); err != nil {
		t.Fatal(err)
	}
	a.cursorWorlds = rootSet{name: RootReplayCursor}
	a.cursorWorlds.set([]*block.BlockRef{lost}, 1)
	if err := a.loadCursor(ctx); err != nil {
		t.Fatal(err)
	}
	if a.replay.stored.Load() {
		t.Fatal("a cursor naming a lost World marked the Space as having one")
	}
	a.cursorWorlds = held
	if err := a.writeLocal(ctx, ReplayCursorStoreID, replayCursorKey, saved); err != nil {
		t.Fatal(err)
	}
	if err := a.loadCursor(ctx); err != nil {
		t.Fatal(err)
	}
	if !a.replay.stored.Load() {
		t.Fatal("an accepted cursor left the Space without one")
	}
}

// TestCheckpointReplacingWorldServesNewEngine checks that a checkpoint install
// that leaves the head below the published one retires the serving engine and
// serves a new one at the lower head, and that a wait parked past the old head
// through a RefCountEngine returns the new head's seqno instead of hanging. It
// installs through Install, once with the head published at once and once with
// an operation missing, so installHead publishes the head only after the
// serving loop has had the chance to run between the two. An engine built in
// that gap at the old head must not count as serving the new World.
func TestCheckpointReplacingWorldServesNewEngine(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run("missing="+strconv.FormatBool(missing), func(t *testing.T) {
			runCheckpointReplacingWorld(t, missing)
		})
	}
}

// runCheckpointReplacingWorld installs a checkpoint that lowers the served
// head, with an operation above it missing when missing is set.
func runCheckpointReplacingWorld(t *testing.T, missing bool) {
	// Build a World of two commits and a lower one of one commit.
	ctx := t.Context()
	r, start := newWorldReplay(t)
	low := createOn(ctx, t, r, start, "low")
	high := createOn(ctx, t, r, createOn(ctx, t, r, start, "a"), "b")
	lowSeqno, err := r.seqno(ctx, low)
	if err != nil {
		t.Fatal(err)
	}
	highSeqno, err := r.seqno(ctx, high)
	if err != nil {
		t.Fatal(err)
	}
	if lowSeqno >= highSeqno {
		t.Fatalf("lower World at seqno %d, higher at %d", lowSeqno, highSeqno)
	}

	// Install the higher World and serve it. The replay is transient, so it
	// holds no roots and saves no cursor.
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := r.a
	a.replay, a.queue, a.installed = r, &opQueue{}, true
	a.opened, a.missing, a.opts.transient = openedNow(), make(map[string]struct{}), true
	a.so = &servedSpace{SharedObject: a.so, peerID: p.GetPeerID()}
	r.base, r.baseSeqno = high, highSeqno
	if err := a.installHead(ctx); err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- a.serveEngines(runCtx) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("serving ended with %v", err)
		}
	})
	engine := world.NewRefCountEngine(ctx, true, func(ctx context.Context, _ func()) (*world.Engine, func(), error) {
		eng, release, err := a.AcquireEngine(ctx)
		if err != nil {
			return nil, nil, err
		}
		release()
		var we world.Engine = eng
		return &we, func() {}, nil
	})
	t.Cleanup(engine.ClearContext)
	if seqno, err := engine.GetSeqno(ctx); err != nil || seqno != highSeqno {
		t.Fatalf("served seqno = %d, %v; want %d", seqno, err, highSeqno)
	}
	first, release, err := a.AcquireEngine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()

	// Park a wait past the head.
	waited := make(chan error, 1)
	var waitedSeqno uint64
	go func() {
		var err error
		waitedSeqno, err = engine.WaitSeqno(ctx, highSeqno+1)
		waited <- err
	}()

	// Install the lower World as a checkpoint whose World differs from the
	// replay's. With an operation missing, its operation set still holds the
	// operation above the checkpoint, so installHead waits for it.
	data, err := low.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := &sobject.SOCheckpointInner{Height: 1, StateData: data}
	set := sobject.NewSOOperationSet("space", checkpoint)
	var op *sobject.SOOperation
	if missing {
		priv, err := p.GetPrivKey(ctx)
		if err != nil {
			t.Fatal(err)
		}
		op, err = sobject.BuildSOOperation("space", priv, []byte("m"), &sobject.SOOperationLink{Nonce: 1, ConfigHash: bytes.Repeat([]byte{3}, 32)}, sobject.NewSOOperationLocalID())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := set.Add(op); err != nil {
			t.Fatal(err)
		}
		a.missing[string(op.Hash())] = struct{}{}
	}
	if kept, err := a.Install(ctx, &sobject.OrderEvent{Checkpoint: checkpoint, Set: set}, 0, nil); err != nil || kept {
		t.Fatalf("Install of the lower World = kept %v, %v; want a replacement", kept, err)
	}
	a.waitBackground()

	// Let the serving loop settle on the head Install left published, then
	// publish the lower head as Apply does once the missing operation replays.
	if missing {
		err := a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			return a.engine != nil && a.engineGen == a.worldGen, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		delete(a.missing, string(op.Hash()))
		if err := a.installHead(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// The wait returns the lower World's seqno, and a new engine serves it.
	select {
	case err := <-waited:
		if err != nil || waitedSeqno != lowSeqno {
			t.Fatalf("WaitSeqno across the replacement = %d, %v; want %d", waitedSeqno, err, lowSeqno)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitSeqno hangs on the replaced World")
	}
	var next *Engine
	err = a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		next = a.engine
		return next != nil && a.engineGen == a.worldGen, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next == first {
		t.Fatal("the replaced World is still served by its old engine")
	}
	if seqno, err := next.GetSeqno(ctx); err != nil || seqno != lowSeqno {
		t.Fatalf("new engine seqno = %d, %v; want %d", seqno, err, lowSeqno)
	}

	// A later publication at the head replaces nothing.
	if err := a.installHead(ctx); err != nil {
		t.Fatal(err)
	}
	var gen uint64
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		gen = a.worldGen
	})
	if gen != 1 {
		t.Fatalf("World replacements = %d, want 1", gen)
	}
}

// servedSpace is a SharedObject whose state is an empty order, which replay
// has reached at height zero.
type servedSpace struct {
	sobject.SharedObject
	// peerID is the device's peer ID.
	peerID peer.ID
}

// GetPeerID returns the device's peer ID.
func (s *servedSpace) GetPeerID() peer.ID { return s.peerID }

// GetSharedObjectState returns the empty order.
func (s *servedSpace) GetSharedObjectState(context.Context) (sobject.SharedObjectStateSnapshot, error) {
	return servedSnapshot{}, nil
}

// servedSnapshot is an empty order: a default config and a checkpoint at
// height zero with no operations above it.
type servedSnapshot struct {
	sobject.SharedObjectStateSnapshot
}

// GetConfig returns an empty config.
func (servedSnapshot) GetConfig(context.Context) (*sobject.SharedObjectConfig, error) {
	return &sobject.SharedObjectConfig{}, nil
}

// GetCheckpoint returns the checkpoint at height zero.
func (servedSnapshot) GetCheckpoint(context.Context) (*sobject.SOCheckpointInner, error) {
	return &sobject.SOCheckpointInner{}, nil
}

// GetOperationSet returns no operations.
func (servedSnapshot) GetOperationSet(context.Context) (*sobject.SOOperationSet, error) {
	return sobject.NewSOOperationSet("space", &sobject.SOCheckpointInner{}), nil
}
