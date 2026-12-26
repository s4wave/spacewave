package space_world

import (
	"errors"
	"slices"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/s4wave/spacewave/net/hash"
)

// vtMessage is a protobuf-go-lite message.
type vtMessage interface {
	MarshalVT() ([]byte, error)
	UnmarshalVT([]byte) error
}

// withUnknownField decodes msg's encoding with field num appended into msg,
// which then keeps the field as unknown, as a build that does not declare it
// decodes a newer build's message. num must stay unassigned in msg's type.
func withUnknownField[T vtMessage](t *testing.T, msg T, num protowire.Number) T {
	// Encode the message, then append a field only a newer build reads.
	t.Helper()
	data, err := msg.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	data = protowire.AppendTag(data, num, protowire.BytesType)
	data = protowire.AppendString(data, "a field only a newer build reads")

	// Decode it back into the message.
	if err := msg.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	return msg
}

// encodeWorldOp encodes wop as an ordered operation's data.
func encodeWorldOp(t *testing.T, wop *WorldOp) []byte {
	// Marshal the WorldOp with any unknown fields it kept.
	t.Helper()
	data, err := wop.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// createTx returns the transaction that creates the object key.
func createTx(key string) *world_block_tx.Tx {
	return &world_block_tx.Tx{
		TxType:         world_block_tx.TxType_TxType_CREATE_OBJECT,
		TxCreateObject: &world_block_tx.TxCreateObject{ObjectKey: key},
	}
}

// TestReadUnknownFieldsNested checks that readUnknownFields finds a field
// this build does not declare wherever the WorldOp holds it, at the top or
// nested in any message of a known body or of ExpectedWrite, and that
// InspectOrder reports every operation as replay decides it: a nested unknown
// field is unreadable with its path, the removed body field is refused
// whatever else the operation holds, and an operation of known fields alone,
// every body kind with every field set, is read as its body.
func TestReadUnknownFieldsNested(t *testing.T) {
	// Build the transform an initialized World carries and a root ref.
	conf, err := buildDefaultTransformConf()
	if err != nil {
		t.Fatal(err)
	}
	h, err := hash.Sum(block.DefaultHashType, []byte("a retained root"))
	if err != nil {
		t.Fatal(err)
	}
	ref := &block.BlockRef{Hash: h}
	initOp := func() *InitWorldOp {
		return &InitWorldOp{LastChangeDisable: true, TransformConf: conf.CloneVT(), GraphSettings: &world_block.GraphSettings{}, Format: world_block.NewestWorldFormat}
	}

	// List the operations with the fields replay must find, as top-level
	// field numbers and dotted nested paths, or the refusal it must decide.
	type opCase struct {
		name   string
		data   []byte
		kind   WorldOpKind
		fields []uint32
		nested []string
		reason string
	}
	cases := []opCase{
		{name: "init", kind: WorldOpKind_WORLD_OP_KIND_INIT_WORLD, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_InitWorld{InitWorld: initOp()}})},
		{name: "apply tx", kind: WorldOpKind_WORLD_OP_KIND_APPLY_TX, data: encodeWorldOp(t, &WorldOp{
			Body:          &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: createTx("k")}},
			ExpectedWrite: &ExpectedWrite{OpHash: []byte("prev")},
		})},
		{name: "set retained root", kind: WorldOpKind_WORLD_OP_KIND_SET_RETAINED_ROOT, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_SetRetainedRoot{SetRetainedRoot: &SetRetainedRootOp{Name: "n", RootRef: ref.Clone()}}})},
		{name: "set transform conf", kind: WorldOpKind_WORLD_OP_KIND_SET_TRANSFORM_CONF, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_SetTransformConf{SetTransformConf: &SetTransformConfOp{TransformConf: conf.CloneVT()}}})},
		{name: "fence", kind: WorldOpKind_WORLD_OP_KIND_FENCE, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_Fence{Fence: &FenceOp{Pass: "p"}}})},
		{name: "block keys", kind: WorldOpKind_WORLD_OP_KIND_BLOCK_KEYS, data: encodeWorldOp(t, &WorldOp{BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: &BlockKeys{}}})},
		{name: "held block keys", kind: WorldOpKind_WORLD_OP_KIND_APPLY_TX, data: encodeWorldOp(t, &WorldOp{
			Body:              &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: createTx("k")}},
			BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: &BlockKeys{Held: []*block_transform.Config{conf.CloneVT()}}},
		})},
		{name: "block keys field", nested: []string{"10.1008"}, data: encodeWorldOp(t, &WorldOp{BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: withUnknownField(t, &BlockKeys{}, 1008)}})},
		{name: "held block key field", nested: []string{"10.1.1009"}, data: encodeWorldOp(t, &WorldOp{
			BlockKeysPresence: &WorldOp_BlockKeys{BlockKeys: &BlockKeys{Held: []*block_transform.Config{withUnknownField(t, conf.CloneVT(), 1009)}}},
		})},
		{name: "init field", nested: []string{"1.1002"}, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_InitWorld{InitWorld: withUnknownField(t, initOp(), 1002)}})},
		{name: "init transform field", nested: []string{"1.2.1003"}, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_InitWorld{InitWorld: &InitWorldOp{TransformConf: withUnknownField(t, conf.CloneVT(), 1003)}}})},
		{name: "apply tx field", nested: []string{"2.1004"}, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: withUnknownField(t, &ApplyTxOp{Tx: createTx("k")}, 1004)}})},
		{name: "create object field", nested: []string{"2.1.4.1005"}, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: &world_block_tx.Tx{
			TxType:         world_block_tx.TxType_TxType_CREATE_OBJECT,
			TxCreateObject: withUnknownField(t, &world_block_tx.TxCreateObject{ObjectKey: "k"}, 1005),
		}}}})},
		{name: "expected write field", nested: []string{"9.1006"}, data: encodeWorldOp(t, &WorldOp{
			Body:          &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: createTx("k")}},
			ExpectedWrite: withUnknownField(t, &ExpectedWrite{OpHash: []byte("prev")}, 1006),
		})},
		{name: "retained root ref field", nested: []string{"4.2.1007"}, data: encodeWorldOp(t, &WorldOp{Body: &WorldOp_SetRetainedRoot{SetRetainedRoot: &SetRetainedRootOp{Name: "n", RootRef: withUnknownField(t, ref.Clone(), 1007)}}})},
		{name: "top and nested", fields: []uint32{1001}, nested: []string{"1.1002", "9.1006"}, data: encodeWorldOp(t, withUnknownField(t, &WorldOp{
			Body:          &WorldOp_InitWorld{InitWorld: withUnknownField(t, initOp(), 1002)},
			ExpectedWrite: withUnknownField(t, &ExpectedWrite{}, 1006),
		}, 1001))},
		{name: "removed beside nested", reason: reasonRemovedOp, data: encodeWorldOp(t, withUnknownField(t, &WorldOp{
			ExpectedWrite: withUnknownField(t, &ExpectedWrite{}, 1006),
		}, removedOpField))},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Decide the operation as replay and the payload hold do.
			wop := &WorldOp{}
			if err := wop.UnmarshalVT(c.data); err != nil {
				t.Fatal(err)
			}
			reason, err := readUnknownFields(wop)
			unreadable := c.fields != nil || c.nested != nil
			if reason != c.reason || errors.Is(err, ErrUnreadableOp) != unreadable || (err != nil) != unreadable {
				t.Fatalf("readUnknownFields = %q, %v; want reason %q, unreadable %v", reason, err, c.reason, unreadable)
			}

			// Inspect it, which must report what replay decided.
			read := readOrderOperation(&sobject.OrderedOperation{Data: c.data})
			switch {
			case unreadable:
				got := read.GetUnreadable()
				if got == nil || !slices.Equal(got.GetFields(), c.fields) || !slices.Equal(got.GetNested(), c.nested) {
					t.Fatalf("inspection = %v, want unreadable fields %v nested %v", read, c.fields, c.nested)
				}
				if !read.Undecodable() {
					t.Fatal("an unreadable operation reads as decodable")
				}
			case c.reason != "":
				if read.GetRefused().GetReason() != c.reason {
					t.Fatalf("inspection = %v, want refused %q", read, c.reason)
				}
			default:
				if read.GetBody().GetKind() != c.kind {
					t.Fatalf("inspection = %v, want body %v", read, c.kind)
				}
			}
		})
	}
}

// TestReplayWaitsAtNestedUnknownField applies operations through the
// Adapter of a Space World. An InitWorldOp with a field this build does not
// declare waits for a newer build instead of initializing the World, as do a
// transaction whose create carries one and one whose ExpectedWrite does; the
// same operations without the fields apply.
func TestReplayWaitsAtNestedUnknownField(t *testing.T) {
	// Open a Space World with no positions.
	ctx := t.Context()
	w := newFloorWorld(t)
	w.open(1 << 20)
	ops := w.ops(2)
	waitsForUpgrade := func(index int, op *sobject.OrderedOperation) {
		// Apply op, which must wait for a newer build.
		t.Helper()
		_, err := w.a.Apply(ctx, index, op)
		var wait *sobject.BodyWait
		if !errors.As(err, &wait) || wait.Wait.GetUpgrade() == nil || !errors.Is(err, ErrUnreadableOp) {
			t.Fatalf("apply %s = %v, want the upgrade wait", op.Hash, err)
		}

		// The wait added no position.
		if len(w.a.replay.positions) != index {
			t.Fatalf("apply %s left %d positions, want %d", op.Hash, len(w.a.replay.positions), index)
		}
	}

	// An init with a newer field waits, and the init without it applies.
	init := &WorldOp{}
	if err := init.UnmarshalVT(ops[0].Data); err != nil {
		t.Fatal(err)
	}
	waitsForUpgrade(0, w.op("init-newer", &WorldOp{Body: &WorldOp_InitWorld{InitWorld: withUnknownField(t, init.GetInitWorld(), 1002)}}))
	w.apply(0, ops[0])

	// A create whose object or ExpectedWrite carries a newer field waits,
	// and the create without one applies.
	waitsForUpgrade(1, w.op("create-newer", &WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: &world_block_tx.Tx{
		TxType:         world_block_tx.TxType_TxType_CREATE_OBJECT,
		TxCreateObject: withUnknownField(t, &world_block_tx.TxCreateObject{ObjectKey: "newer"}, 1005),
	}}}}))
	waitsForUpgrade(1, w.op("expected-newer", &WorldOp{
		Body:          &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: createTx("expected")}},
		ExpectedWrite: withUnknownField(t, &ExpectedWrite{}, 1006),
	}))
	w.apply(1, ops[1])

	// The World holds only the create that applied.
	state := w.root(2)
	if got := hasKeys(ctx, t, w.a.replay, state, "k1", "newer", "expected"); !got[0] || got[1] || got[2] {
		t.Fatalf("the World holds k1, newer, expected = %v, want only k1", got)
	}
}
