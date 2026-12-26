package space_world

import (
	"bytes"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
)

// sealed returns op as an operation sealed under the key epoch epoch.
func sealed(op *sobject.OrderedOperation, epoch uint64) *sobject.OrderedOperation {
	op.Inner.KeyEpoch = epoch
	op.BodyKey = bytes.Repeat([]byte{byte(epoch + 1)}, 32)
	return op
}

// switchOp returns the operation name that only moves the block key to epoch.
func (w *floorWorld) switchOp(name string, epoch uint64, held ...*block_transform.Config) *sobject.OrderedOperation {
	return sealed(w.op(name, &WorldOp{BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: &BlockKeys{Held: held}}}), epoch)
}

// putObject stores a blob of data under conf, as a member whose World wrote
// under conf stages it, and returns the operation that creates the object key
// with it, carrying held. The stage stays open until the test ends.
func (w *floorWorld) putObject(key string, data []byte, conf *block_transform.Config, epoch uint64, held ...*block_transform.Config) *sobject.OrderedOperation {
	// Store the blob.
	w.t.Helper()
	ctx := w.t.Context()
	xfrm, err := w.a.cursors.Transformer(conf)
	if err != nil {
		w.t.Fatal(err)
	}
	store, release, err := block.OpenStage(ctx, w.a.pages)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(release)
	btx, bcs := block.NewTransaction(store, xfrm, nil, nil)
	if _, err := blob.BuildBlobWithBytes(ctx, data, bcs); err != nil {
		w.t.Fatal(err)
	}
	root, _, err := btx.Write(ctx, true)
	if err != nil {
		w.t.Fatal(err)
	}

	// Reference it from a create.
	wop := &WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: &world_block_tx.Tx{
		TxType:         world_block_tx.TxType_TxType_CREATE_OBJECT,
		TxCreateObject: &world_block_tx.TxCreateObject{ObjectKey: key, RootRef: &bucket.ObjectRef{RootRef: root}},
	}}}}
	if len(held) != 0 {
		wop.BlockKeysPresence = &WorldOp_BlockKeys{BlockKeys: &BlockKeys{Held: held}}
	}
	return sealed(w.op(key, wop), epoch)
}

// readObject reads the blob of the object key in the World after the last
// position.
func (w *floorWorld) readObject(key string) ([]byte, error) {
	w.t.Helper()
	ctx := w.t.Context()
	state, _ := w.a.replay.head()
	engine, err := w.a.replay.bind(ctx, state.GetHeadRef())
	if err != nil {
		w.t.Fatal(err)
	}
	obj, found, err := world.NewEngineWorldState(engine, false).GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		w.t.Fatalf("object %s: found %v, %v", key, found, err)
	}
	var got []byte
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var err error
		got, err = blob.FetchToBytes(ctx, bcs)
		return err
	})
	return got, err
}

// headEpoch returns the key epoch of the World's block key after n positions.
func (w *floorWorld) headEpoch(n int) uint64 {
	state, _ := w.a.replay.stateBefore(n)
	return blockKeyEpoch(state.GetHeadRef().GetTransformConf(), w.a.blockKeys.spaceID)
}

// epochConf returns the transform a World with the transform of init has after
// it moves to epoch.
func (w *floorWorld) epochConf(init *InitWorldOp, epoch uint64) *block_transform.Config {
	w.t.Helper()
	conf, err := epochTransform(init.GetTransformConf(), w.a.blockKeys.spaceID, epoch, bytes.Repeat([]byte{byte(epoch + 1)}, 32))
	if err != nil {
		w.t.Fatal(err)
	}
	return conf
}

// initOf returns the InitWorldOp op carries.
func initOf(t *testing.T, op *sobject.OrderedOperation) *InitWorldOp {
	t.Helper()
	wop := &WorldOp{}
	if err := wop.UnmarshalVT(op.Data); err != nil {
		t.Fatal(err)
	}
	return wop.GetInitWorld()
}

// TestBlockKeyMovesOnlyForward checks that an operation with BlockKeys moves
// the World to the key of a newer epoch only: an operation without them, one of
// the same epoch and one of an earlier epoch that lands later all leave it, and
// each page the World writes after the switch opens under the new key alone.
func TestBlockKeyMovesOnlyForward(t *testing.T) {
	// Move the World to epoch 2.
	w := newFloorWorld(t)
	w.open(1 << 20)
	defer w.end()
	ops := w.ops(2)
	init := initOf(t, ops[0])
	w.apply(0, ops[0])
	w.apply(1, ops[1])
	w.apply(2, sealed(w.createOp("unmarked"), 2))
	if got := w.headEpoch(3); got != 0 {
		t.Fatalf("an operation without block keys moved the World to epoch %d", got)
	}
	w.apply(3, w.switchOp("switch-2", 2))
	w.apply(4, w.switchOp("switch-1", 1))
	w.apply(5, w.switchOp("switch-2-again", 2))
	w.apply(6, sealed(w.createOp("later"), 2))
	if a, b, c, d := w.headEpoch(4), w.headEpoch(5), w.headEpoch(6), w.headEpoch(7); a != 2 || b != 2 || c != 2 || d != 2 {
		t.Fatalf("block key epochs %d, %d, %d, %d after the switch, want 2", a, b, c, d)
	}

	// The second switch and the late one add nothing.
	after, _ := w.a.replay.stateBefore(4)
	last, _ := w.a.replay.stateBefore(6)
	if !after.EqualVT(last) {
		t.Fatal("a repeated or late switch changed the World")
	}

	// The new root opens under the key of epoch 2, and not under the first or
	// under that of epoch 1.
	state, _ := w.a.replay.head()
	data, found, err := w.a.pages.GetBlock(t.Context(), state.GetHeadRef().GetRootRef())
	if err != nil || !found {
		t.Fatal(found, err)
	}
	for _, c := range []struct {
		conf  *block_transform.Config
		opens bool
	}{{init.GetTransformConf(), false}, {w.epochConf(init, 1), false}, {w.epochConf(init, 2), true}} {
		xfrm, err := w.a.cursors.Transformer(c.conf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := xfrm.DecodeBlock(slices.Clone(data)); (err == nil) != c.opens {
			t.Fatalf("the World root under %v: %v, want opens %v", c.conf, err, c.opens)
		}
	}
	w.requireKeys("the switched World", state, 2, "unmarked", "later")
}

// TestBlockKeysOfRefusedOperation checks that a refused operation moves no key,
// that BlockKeys alone do not start a World, and that a held transform without
// authentication is refused.
func TestBlockKeysOfRefusedOperation(t *testing.T) {
	// BlockKeys before the World is initialized.
	w := newFloorWorld(t)
	w.open(1 << 20)
	defer w.end()
	refused := func(index int, op *sobject.OrderedOperation) {
		t.Helper()
		before, _ := w.a.replay.stateBefore(index)
		reason, err := w.a.Apply(t.Context(), index, op)
		if err != nil || reason == "" {
			t.Fatalf("apply %s = %q, %v; want a refusal", op.Hash, reason, err)
		}
		if after, _ := w.a.replay.stateBefore(index + 1); !after.EqualVT(before) {
			t.Fatalf("the refused %s changed the World", op.Hash)
		}
	}
	refused(0, w.switchOp("early", 1))
	ops := w.ops(2)
	w.apply(1, ops[0])
	w.apply(2, ops[1])

	// A create of an object that exists, sealed under a new epoch.
	again := w.putObject("k1", []byte("again"), initOf(t, ops[0]).GetTransformConf(), 1, w.epochConf(initOf(t, ops[0]), 1))
	again.Hash = []byte("again")
	refused(3, again)

	// A held transform that encrypts nothing.
	refused(4, w.switchOp("plain", 1, &block_transform.Config{}))
}

// TestAuthorCannotClaimKeyEpoch checks that no author can put the World under a
// key of its own that claims a late key epoch, which would hold off the switch
// after the author's removal: neither the operation that initializes the World
// nor one that sets its transform.
func TestAuthorCannotClaimKeyEpoch(t *testing.T) {
	// Forge a transform with a known key that claims the last epoch.
	w := newFloorWorld(t)
	w.open(1 << 20)
	defer w.end()
	ops := w.ops(2)
	forged := w.epochConf(initOf(t, ops[0]), ^uint64(0))
	refused := func(index int, op *sobject.OrderedOperation) {
		t.Helper()
		if reason, err := w.a.Apply(t.Context(), index, op); err != nil || reason == "" {
			t.Fatalf("apply %s = %q, %v; want a refusal", op.Hash, reason, err)
		}
	}

	// Initialize the World with it, then set it on a World.
	init := initOf(t, ops[0]).CloneVT()
	init.TransformConf = forged
	refused(0, w.op("forged-init", &WorldOp{Body: &WorldOp_InitWorld{InitWorld: init}}))
	w.apply(1, ops[0])
	w.apply(2, ops[1])
	refused(3, w.op("forged-set", &WorldOp{Body: &WorldOp_SetTransformConf{SetTransformConf: &SetTransformConfOp{TransformConf: forged}}}))

	// Holding it for reads does not claim the epoch either.
	w.apply(4, w.switchOp("switch-1", 1, forged))
	if got := w.headEpoch(5); got != 1 {
		t.Fatalf("the World is at key epoch %d after the switch, want 1", got)
	}
}

// TestPayloadReadsWithoutTheSwitchItFollowed orders a write built on a World
// under the key of epoch 1, sealed after a second removal, where the operation
// that moved the World to epoch 1 is gone, as when the removal dropped its
// author. The write carries the transform, so the World reads its payload.
// Without it the payload is lost, which shows what the held keys are for.
func TestPayloadReadsWithoutTheSwitchItFollowed(t *testing.T) {
	for _, carries := range []bool{true, false} {
		// Apply the write after a switch to epoch 2 only.
		w := newFloorWorld(t)
		w.open(1 << 20)
		ops := w.ops(2)
		conf := w.epochConf(initOf(t, ops[0]), 1)
		var held []*block_transform.Config
		if carries {
			held = append(held, conf)
		}
		payload := bytes.Repeat([]byte("staged under epoch 1 "), 4096)
		w.apply(0, ops[0])
		w.apply(1, ops[1])
		w.apply(2, w.switchOp("switch-2", 2))
		w.apply(3, w.putObject("staged", payload, conf, 2, held...))
		w.apply(4, sealed(w.createOp("later"), 2))

		// Read it.
		got, err := w.readObject("staged")
		if carries && (err != nil || !bytes.Equal(got, payload)) {
			t.Fatalf("read %d bytes of the payload: %v", len(got), err)
		}
		if !carries && err == nil {
			t.Fatal("the World read a payload under a key it does not list")
		}
		if got := w.headEpoch(5); got != 2 {
			t.Fatalf("the held transform moved the World to epoch %d", got)
		}
		w.end()
	}
}

// TestReplayRunsCandidateUnderNewKey admits a local write built before another
// device's switch that the order places ahead of it. Replay runs the write again
// instead of taking its pages, which are under the earlier key.
func TestReplayRunsCandidateUnderNewKey(t *testing.T) {
	// Build the write's World on the head before the switch.
	w := newFloorWorld(t)
	w.open(1 << 20)
	defer w.end()
	ctx := t.Context()
	ops := w.ops(2)
	w.apply(0, ops[0])
	w.apply(1, ops[1])
	base, _ := w.a.replay.head()
	op := sealed(w.createOp("local"), 1)
	built, err := w.a.replay.apply(ctx, spacePosition{state: base}, op)
	if err != nil || built.reason != "" {
		t.Fatal(built.reason, err)
	}
	candidate := world.Candidate{Base: base.GetHeadRef().GetRootRef(), Root: built.state.GetHeadRef().GetRootRef(), Seqno: built.seqno}

	// Admit it, then order the switch ahead of it.
	adm := w.a.newAdmission(candidate, op.Data, nil, built.handlers)
	w.a.admit(adm)
	if !adm.receipt.Publish(&sobject.SOOperationPosition{PeerId: op.Inner.GetPeerId(), OpHash: op.Hash}) {
		t.Fatal("the receipt did not publish")
	}
	w.apply(2, w.switchOp("switch-1", 1))
	w.apply(3, op)

	// The World is another one, under the new key alone.
	state, _ := w.a.replay.head()
	root := state.GetHeadRef().GetRootRef()
	if root.EqualsRef(candidate.Root) {
		t.Fatal("replay took a World written under the earlier key")
	}
	data, found, err := w.a.pages.GetBlock(ctx, root)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	xfrm, err := w.a.cursors.Transformer(initOf(t, ops[0]).GetTransformConf())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := xfrm.DecodeBlock(data); err == nil {
		t.Fatal("the World root opens under the earlier key")
	}
	w.requireKeys("the World after the switch", state, 2, "local")
}

// TestSavedCursorKeepsEachTransform saves a replay cursor over two switches and
// opens it again. Each restored position has the transforms the World had
// there, so a reorder that resumes at one replays as a device without the
// cursor does.
func TestSavedCursorKeepsEachTransform(t *testing.T) {
	// Switch twice among creates.
	w := newFloorWorld(t)
	w.open(1 << 20)
	ops := w.ops(3)
	all := []*sobject.OrderedOperation{
		ops[0], ops[1], w.switchOp("switch-1", 1), ops[2],
		sealed(w.createOp("mid"), 1), w.switchOp("switch-2", 2), sealed(w.createOp("last"), 2),
	}
	for i, op := range all {
		w.apply(i, op)
	}
	var want []*InnerState
	for i := range all {
		state, _ := w.a.replay.stateBefore(i + 1)
		want = append(want, state.CloneVT())
	}
	_, data, err := w.a.encodeCursor()
	if err != nil {
		t.Fatal(err)
	}

	// Restore the World after each outcome.
	cursor := &ReplayCursor{}
	if err := cursor.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	states, ok := cursor.states()
	if !ok {
		t.Fatal("the cursor does not lead to its head")
	}
	for i, state := range states {
		if !state.EqualVT(want[i]) {
			t.Fatalf("position %d restored as %v, want %v", i, state, want[i])
		}
	}

	// A cursor without the recorded transforms, as an older build saves, does
	// not lead to its head, so an adapter replays instead of following it.
	for _, outcome := range cursor.GetOutcomes()[1:] {
		outcome.Transforms = nil
	}
	if _, ok := cursor.states(); ok {
		t.Fatal("a cursor that lost its transforms still leads to its head")
	}
	w.end()
}
