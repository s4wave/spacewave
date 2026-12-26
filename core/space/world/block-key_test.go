package space_world_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
)

// blobBytes returns the bytes of the blob of the object key: two chunks that
// differ per object.
func blobBytes(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return bytes.Repeat(sum[:], 1024)
}

// putBlob creates the object key with its blob in one local write.
func putBlob(ctx context.Context, t *testing.T, eng world.Engine, key string) {
	t.Helper()
	obj, _, err := world.CreateWorldObject(ctx, world.NewEngineWorldState(eng, true), key, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlobWithBytes(ctx, blobBytes(key), bcs)
		return err
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatalf("write %s: %v", key, err)
	}
}

// requireBlobs fails the test unless eng reads the blob of every key.
func requireBlobs(ctx context.Context, t *testing.T, eng world.Engine, keys ...string) {
	t.Helper()
	waitObjects(ctx, t, eng, keys...)
	ws := world.NewEngineWorldState(eng, false)
	for _, key := range keys {
		obj, found, err := ws.GetObject(ctx, key)
		if err != nil || !found {
			t.Fatalf("object %s: found %v, %v", key, found, err)
		}
		var got []byte
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			var err error
			got, err = blob.FetchToBytes(ctx, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil || !bytes.Equal(got, blobBytes(key)) {
			t.Fatalf("object %s read %d bytes: %v", key, len(got), err)
		}
	}
}

// blockSpy records the encoded blocks a graph copy stores.
type blockSpy struct {
	block.StoreOps
	// mtx guards blocks.
	mtx sync.Mutex
	// blocks holds each stored block's bytes by ref.
	blocks map[string][]byte
}

// PutBlockBatch records the entries, then stores them.
func (s *blockSpy) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	s.mtx.Lock()
	for _, entry := range entries {
		s.blocks[entry.Ref.MarshalString()] = bytes.Clone(entry.Data)
	}
	s.mtx.Unlock()
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// worldBlocks returns every encoded block the installed World reaches, its
// pages and its payloads alike, by ref.
func worldBlocks(ctx context.Context, t *testing.T, eng world.Engine) map[string][]byte {
	t.Helper()
	a := adapterOf(ctx, t, eng)
	head, err := a.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spy := &blockSpy{StoreOps: block_mock.NewMockStore(0), blocks: make(map[string][]byte)}
	if err := block.CopyGraph(ctx, a.KeptPages(), spy, block.IdentityRef(head.Root), &block.GraphCopyOptions{Forget: true}); err != nil {
		t.Fatal(err)
	}
	return spy.blocks
}

// thief is what a removed member kept: its private key's view of the state and
// every World transform it ever saw.
type thief struct {
	// device is the removed member.
	device *testDevice
	// confs are the transforms of the Worlds it replayed.
	confs []*block_transform.Config
	// epoch is the last key epoch it was granted.
	epoch uint64
}

// keepKeys returns what device keeps of so's Space now.
func keepKeys(ctx context.Context, t *testing.T, eng world.Engine, so sobject.SharedObject, device *testDevice) *thief {
	t.Helper()
	head := adapterOf(ctx, t, eng).HeadTransforms()
	confs := []*block_transform.Config{head.GetTransformConf()}
	for _, earlier := range head.GetEarlierTransformConfs() {
		confs = append(confs, earlier.GetConf())
	}

	// Derive the World transform of every epoch the device holds a grant for.
	for epoch, key := range bodyKeys(ctx, t, so, device) {
		conf, err := space_world.EpochTransform(confs[0], so.GetSharedObjectID(), epoch, key)
		if err != nil {
			t.Fatal(err)
		}
		confs = append(confs, conf)
	}
	return &thief{device: device, confs: confs, epoch: currentEpoch(ctx, t, so)}
}

// bodyKeys returns the body key of every key epoch of so's state that device
// opens with its own key.
func bodyKeys(ctx context.Context, t *testing.T, so sobject.SharedObject, device *testDevice) map[uint64][]byte {
	t.Helper()
	state, err := so.(sobject.InviteHost).GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	handle := sobject.NewSOStateParticipantHandle(nil, transform_all.BuildFactorySet(), so.GetSharedObjectID(), state, device.priv, device.id)
	keys := make(map[uint64][]byte)
	for _, epoch := range state.GetKeyEpochs() {
		key, err := handle.GetBodyKey(ctx, epoch.GetEpoch())
		if errors.Is(err, sobject.ErrKeyEpochUnavailable) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		keys[epoch.GetEpoch()] = key
	}
	return keys
}

// currentEpoch returns the number of so's current key epoch.
func currentEpoch(ctx context.Context, t *testing.T, so sobject.SharedObject) uint64 {
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := snap.GetKeyEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

// opens returns how many of blocks the thief decodes with the transforms it
// kept. It fails the test when the newest state of the Space gives the thief
// the key of an epoch after its last.
func (th *thief) opens(ctx context.Context, t *testing.T, so sobject.SharedObject, blocks map[string][]byte) int {
	// Read the newest state with the removed member's own key.
	t.Helper()
	for epoch := range bodyKeys(ctx, t, so, th.device) {
		if epoch > th.epoch {
			t.Fatalf("a removed member opens key epoch %d", epoch)
		}
	}

	// Count the blocks any of its transforms opens.
	sfs := transform_all.BuildFactorySet()
	var opened int
	for _, data := range blocks {
		for _, conf := range th.confs {
			xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{}, sfs, conf)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := xfrm.DecodeBlock(bytes.Clone(data)); err == nil {
				opened++
				break
			}
		}
	}
	return opened
}

// removeDevice removes d from the Space and requires a new key epoch.
func removeDevice(ctx context.Context, t *testing.T, so sobject.SharedObject, d *testDevice) {
	t.Helper()
	before := currentEpoch(ctx, t, so)
	host := so.(sobject.InviteHost)
	removed, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), d.id.String(), host.GetPrivKey(), nil)
	if err != nil || !removed {
		t.Fatalf("remove: %v, %v", removed, err)
	}
	ctr, rel, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if _, err := ctr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		epoch, err := snap.GetKeyEpoch(ctx)
		return epoch > before, err
	}, nil); err != nil {
		t.Fatalf("the removal started no key epoch: %v", err)
	}
}

// newBlocks returns the blocks of after that before lacks.
func newBlocks(before, after map[string][]byte) map[string][]byte {
	out := make(map[string][]byte)
	for ref, data := range after {
		if _, ok := before[ref]; !ok {
			out[ref] = data
		}
	}
	return out
}

// TestRemovedMemberCannotOpenLaterBlocks removes two members in turn. Each
// kept every key it ever had and obtains every later encrypted block. It opens
// the blocks written before its removal and none written after, neither a World
// page nor a payload, from the first write after the removal returned on. The
// members that remain, one that joins later, and a remounted device from its
// saved cursor and from the checkpoint read all of them.
func TestRemovedMemberCannotOpenLaterBlocks(t *testing.T) {
	for _, frees := range []bool{false, true} {
		t.Run("frees="+strconv.FormatBool(frees), func(t *testing.T) {
			// Write objects while two members are in.
			ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
			defer cancel()
			f := newAdapterFixtureOn(t, fixtureOpts{frees: frees})
			_, engRef := f.start(t)
			eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
			so := f.space(t)
			first, second := addDevice(t, so), addDevice(t, so)
			keys := []string{"before-0", "before-1"}
			for _, key := range keys {
				putBlob(ctx, t, eng, key)
			}

			// Remove them in turn, writing after each removal.
			for round, member := range []*testDevice{first, second} {
				kept := keepKeys(ctx, t, eng, so, member)
				before := worldBlocks(ctx, t, eng)
				if n := kept.opens(ctx, t, so, before); n != len(before) {
					t.Fatalf("round %d: the member opens %d of its %d blocks", round, n, len(before))
				}
				removeDevice(ctx, t, so, member)
				for i := range 3 {
					key := "after-" + strconv.Itoa(round) + "-" + strconv.Itoa(i)
					keys = append(keys, key)
					putBlob(ctx, t, eng, key)

					// Check every write, the first included.
					later := newBlocks(before, worldBlocks(ctx, t, eng))
					if len(later) == 0 {
						t.Fatal("the write stored no block")
					}
					if n := kept.opens(ctx, t, so, later); n != 0 {
						t.Fatalf("round %d write %d: the removed member opens %d of %d later blocks", round, i, n, len(later))
					}
				}
				requireBlobs(ctx, t, eng, keys...)
			}

			// A member that joins now writes, and everyone reads on.
			joined := addDevice(t, so)
			joined.write(t, so, createOp(t, "joined"), false, false)
			waitObjects(ctx, t, eng, "joined")
			f.collect(t)

			// A remount resumes from the saved cursor.
			_, engRef = f.remount(ctx, t, eng, engRef)
			requireBlobs(ctx, t, eng, keys...)

			// A checkpoint covers the switches, and a remount without a cursor
			// replays from it.
			for i := range sobject.MinCheckpointOperations {
				key := "fill-" + strconv.Itoa(i)
				keys = append(keys, key)
				putBlob(ctx, t, eng, key)
			}
			joined.write(t, so, createOp(t, "joined-ack"), false, false)
			waitCheckpoint(ctx, t, so)
			f.collect(t)
			f.retire(ctx, t, eng, engRef)
			if err := space_world.DeleteSavedCursor(ctx, so); err != nil {
				t.Fatal(err)
			}
			_, engRef = f.start(t)
			defer engRef.Release()
			requireBlobs(ctx, t, eng, keys...)
			putBlob(ctx, t, eng, "last")
			requireBlobs(ctx, t, eng, append(keys, "last")...)
			requireComplete(ctx, t, so, space_world.RootReplayBase)
		})
	}
}

// TestPayloadBuiltBeforeSwitchReads orders a write whose payload its author
// built under the World's earlier block key after, and then ahead of, the
// operation that switched the key. Every member reads the payload either way,
// also after a remount and after a collection.
func TestPayloadBuiltBeforeSwitchReads(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run("first="+strconv.FormatBool(first), func(t *testing.T) {
			// Build a blob under the World's first key, as a member that has not
			// seen the removal does.
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			f := newAdapterFixtureOn(t, fixtureOpts{frees: true})
			_, engRef := f.start(t)
			eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
			so := f.space(t)
			putBlob(ctx, t, eng, "base")

			// Checkpoint the World's start, so the write below may sort first.
			for i := range sobject.MinCheckpointOperations {
				putBlob(ctx, t, eng, "fill-"+strconv.Itoa(i))
			}
			waitCheckpoint(ctx, t, so)
			writer, member := addDevice(t, so), addDevice(t, so)
			xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{}, transform_all.BuildFactorySet(), adapterOf(ctx, t, eng).HeadTransforms().GetTransformConf())
			if err != nil {
				t.Fatal(err)
			}
			store, relStage, err := block.OpenStage(ctx, so.GetBlockStore())
			if err != nil {
				t.Fatal(err)
			}
			defer relStage()
			btx, bcs := block.NewTransaction(store, xfrm, nil, nil)
			if _, err := blob.BuildBlobWithBytes(ctx, blobBytes("staged"), bcs); err != nil {
				t.Fatal(err)
			}
			root, _, err := btx.Write(ctx, true)
			if err != nil {
				t.Fatal(err)
			}

			// Switch the key, then order the write.
			removeDevice(ctx, t, so, member)
			putBlob(ctx, t, eng, "after")
			op, err := (&space_world.WorldOp{Body: &space_world.WorldOp_ApplyTxOp{ApplyTxOp: &space_world.ApplyTxOp{Tx: &world_block_tx.Tx{
				TxType:         world_block_tx.TxType_TxType_CREATE_OBJECT,
				TxCreateObject: &world_block_tx.TxCreateObject{ObjectKey: "staged", RootRef: &bucket.ObjectRef{RootRef: root}},
			}}}}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			writer.write(t, so, op, first, first)
			requireBlobs(ctx, t, eng, "base", "after", "staged")

			// The payload stays readable once other writes replace its pages.
			putBlob(ctx, t, eng, "staged-next")
			f.collect(t)
			_, engRef = f.remount(ctx, t, eng, engRef)
			defer engRef.Release()
			requireBlobs(ctx, t, eng, "base", "after", "staged", "staged-next")
		})
	}
}

// lastOp returns the newest World operation this device wrote on so.
func lastOp(ctx context.Context, t *testing.T, so sobject.SharedObject) *space_world.WorldOp {
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set, err := snap.GetOperationSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var last *sobject.SOOperationInner
	for _, h := range set.Order() {
		inner := set.Get(h)
		if inner.GetPeerId() == so.GetPeerID().String() && !inner.IsAcknowledgment() && inner.GetNonce() > last.GetNonce() {
			last = inner
		}
	}
	if last == nil {
		t.Fatal("no operation above the checkpoint")
	}
	data, err := snap.DecodeOperation(ctx, last)
	if err != nil {
		t.Fatal(err)
	}
	op := &space_world.WorldOp{}
	if err := op.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	return op
}

// TestWritesCarryBlockKeysUntilCheckpoint checks that a write in a Space that
// never replaced its key carries no BlockKeys, which an older build could not
// read, that each write after a switch carries the new transform, so it stands
// without the operation that switched, and that writes stop carrying it once a
// checkpoint covers the switch.
func TestWritesCarryBlockKeysUntilCheckpoint(t *testing.T) {
	// Write before any removal.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	member := addDevice(t, so)
	putBlob(ctx, t, eng, "before")
	if op := lastOp(ctx, t, so); op.GetApplyTxOp().SizeVT() == 0 || op.GetBlockKeys().SizeVT() != 0 {
		t.Fatalf("the first write carries block keys: %v", op.GetBlockKeys())
	}

	// Write after a removal.
	removeDevice(ctx, t, so, member)
	putBlob(ctx, t, eng, "after")
	head := adapterOf(ctx, t, eng).HeadTransforms()
	held := lastOp(ctx, t, so).GetBlockKeys().GetHeld()
	if len(held) != 1 || !held[0].EqualVT(head.GetTransformConf()) {
		t.Fatalf("the write after the switch holds %d transforms, want the World's", len(held))
	}

	// Write once a checkpoint covers the switch.
	height := checkpointHeight(ctx, t, so)
	for i := range 2 * sobject.MinCheckpointOperations {
		putBlob(ctx, t, eng, "fill-"+strconv.Itoa(i))
	}
	waitCheckpointAbove(ctx, t, so, height)
	for i := 0; ; i++ {
		// The adapter installs the checkpoint after the state holds it.
		putBlob(ctx, t, eng, "covered-"+strconv.Itoa(i))
		if lastOp(ctx, t, so).GetBlockKeys().SizeVT() == 0 {
			break
		}
		if ctx.Err() != nil || i > 200 {
			t.Fatal("writes carry the transform after a checkpoint covers the switch")
		}
	}
}

// TestBlockKeySwitchOff checks that a device with the switch turned off keeps
// writing under the World's block key after a removal, as before the switch
// existed, and that it follows a switch another device wrote.
func TestBlockKeySwitchOff(t *testing.T) {
	// Remove a member with the switch off, and write.
	t.Setenv(space_world.BlockKeySwitchEnv, "off")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	eng := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	so := f.space(t)
	member, other := addDevice(t, so), addDevice(t, so)
	putBlob(ctx, t, eng, "before")
	kept := keepKeys(ctx, t, eng, so, member)
	removeDevice(ctx, t, so, member)
	putBlob(ctx, t, eng, "after")
	if blocks := worldBlocks(ctx, t, eng); kept.opens(ctx, t, so, blocks) != len(blocks) {
		t.Fatal("the World left its block key with the switch off")
	}

	// Another device switches the key.
	op, err := (&space_world.WorldOp{BlockKeysPresence: &space_world.WorldOp_BlockKeys{BlockKeys: &space_world.BlockKeys{}}}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	before := worldBlocks(ctx, t, eng)
	other.write(t, so, op, false, false)
	other.write(t, so, createOp(t, "switched"), false, false)
	waitObjects(ctx, t, eng, "switched")
	putBlob(ctx, t, eng, "last")
	if later := newBlocks(before, worldBlocks(ctx, t, eng)); kept.opens(ctx, t, so, later) != 0 {
		t.Fatal("the removed member opens blocks written after the switch")
	}
	requireBlobs(ctx, t, eng, "before", "after", "last")
}
