package sobject_stateindex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// testObjectID is the shared object every test state belongs to.
const testObjectID = "stateindex-test"

// testState returns a state with ops operations and a few records of every
// other indexed list, each list in its index order. Records are unsigned: the
// index names records and never verifies them.
func testState(t *testing.T, ops int) *sobject.SOState {
	// Name the config and checkpoint, with key epochs and control messages.
	state := &sobject.SOState{
		Config:     &sobject.SharedObjectConfig{ConfigChainSeqno: 7},
		Checkpoint: &sobject.SOCheckpoint{Inner: []byte("checkpoint")},
	}
	for i := range 3 {
		state.KeyEpochs = append(state.KeyEpochs, &sobject.SOKeyEpoch{Epoch: uint64(i)})
		state.ControlMessages = append(state.ControlMessages, &sobject.SOControlMessage{Inner: []byte{'c', byte(i)}})
	}
	slices.SortFunc(state.ControlMessages, func(a, b *sobject.SOControlMessage) int { return bytes.Compare(a.Hash(), b.Hash()) })

	// Place the operations, and a position for each of the first few.
	for i := range ops {
		state.Ops = append(state.Ops, testOp(i))
	}
	slices.SortFunc(state.Ops, func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) })
	for i := range min(ops, 40) {
		inner, err := (&sobject.SOSequenceInner{SharedObjectId: testObjectID, Height: uint64(i + 1)}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		state.Sequence = append(state.Sequence, &sobject.SOSequence{Inner: inner})
	}
	return state
}

// testOp returns the unsigned operation numbered i.
func testOp(i int) *sobject.SOOperation {
	return &sobject.SOOperation{Inner: binary.BigEndian.AppendUint64([]byte("op"), uint64(i))}
}

// mustBuild indexes state.
func mustBuild(t *testing.T, state *sobject.SOState) *Index {
	x, err := Build(testObjectID, state)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// fetch completes w from src and returns how many pieces it fetched.
func fetch(t *testing.T, w *Walk, src *Index) int {
	n := 0
	for !w.Done() {
		for _, h := range w.Wants() {
			data, ok, err := src.Get(h)
			if err != nil || !ok {
				t.Fatalf("source lacks wanted piece: %v", err)
			}
			if err := w.Add(h, data); err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	return n
}

// TestWalkRoundTrip checks that a receiver holding an unrelated state fetches
// and assembles an indexed state exactly, and refuses pieces that do not match
// their hash or a well-formed tree.
func TestWalkRoundTrip(t *testing.T) {
	// Fetch a multi-level state into an unrelated one and assemble it.
	state := testState(t, 3000)
	src := mustBuild(t, state)
	held := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 2}})
	w, err := NewWalk(src.Root(), held, NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	fetch(t, w, src)
	got, err := w.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(state) {
		t.Fatal("assembled state differs from the source")
	}

	// Refuse a piece altered in transit and a piece nobody asked for.
	w, err = NewWalk(src.Root(), held, NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	data, _, _ := src.Get(src.Root())
	if err := w.Add(src.Root(), append(slices.Clone(data), 0)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("altered descriptor: got %v", err)
	}
	if err := w.Add(held.Root(), data); !errors.Is(err, ErrMalformed) {
		t.Fatalf("unrequested piece: got %v", err)
	}
	if len(w.Wants()) != 1 || w.Wants()[0] != src.Root() {
		t.Fatal("refused pieces changed the walk")
	}

	// Refuse a node whose keys are out of order, though it matches its hash.
	bad := testState(t, 3)
	bad.Ops[0], bad.Ops[1] = bad.Ops[1], bad.Ops[0]
	badSrc := mustBuild(t, bad)
	w, err = NewWalk(badSrc.Root(), held, NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Add(badSrc.Root(), mustGet(t, badSrc, badSrc.Root())); err != nil {
		t.Fatal(err)
	}
	opsRoot := Hash(badSrc.Descriptor().GetOps())
	if err := w.Add(opsRoot, mustGet(t, badSrc, opsRoot)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("unordered node: got %v", err)
	}

	// Refuse at assembly a record whose leaf states another key.
	rekeyed := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 1}})
	h, err := rekeyed.addRecord(testOp(1))
	if err != nil {
		t.Fatal(err)
	}
	setTree(t, rekeyed, ListOps, []*Entry{{Key: []byte("not the op hash"), Hash: h[:]}})
	w, err = NewWalk(rekeyed.Root(), held, NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	fetch(t, w, rekeyed)
	if _, err := w.Assemble(); !errors.Is(err, ErrMalformed) {
		t.Fatalf("rekeyed record: got %v", err)
	}

	// Accept a control message whose encoding is a held operation's.
	collide := testState(t, 3)
	collide.ControlMessages = []*sobject.SOControlMessage{{Inner: collide.Ops[0].GetInner()}}
	collide.Ops = collide.Ops[1:]
	w, err = NewWalk(mustBuild(t, collide).Root(), mustBuild(t, testState(t, 3)), NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	fetch(t, w, mustBuild(t, collide))
	if got, err := w.Assemble(); err != nil || !got.EqualVT(collide) {
		t.Fatalf("shared encoding across lists: %v", err)
	}
}

// setTree replaces list's tree in x with one over entries, as a hostile sender
// could.
func setTree(t *testing.T, x *Index, list List, entries []*Entry) {
	root, err := x.buildTree(Empty(x.sharedObjectID), entries)
	if err != nil {
		t.Fatal(err)
	}
	setRoot(t, x, list, root)
}

// setRoot points list's tree in x at root and renames x by its new descriptor.
func setRoot(t *testing.T, x *Index, list List, root Hash) {
	list.setRoot(x.descriptor, root)
	data, err := x.descriptor.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	x.root = DescriptorHash(x.sharedObjectID, data)
	x.encoded[x.root] = data
}

// mustNode adds a node of level over entries to x, unchecked.
func mustNode(t *testing.T, x *Index, level uint32, entries ...*Entry) Hash {
	h, err := x.addNode(&Node{Level: level, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestWalkRefusesMalformedTrees checks that a receiver refuses each tree a
// hostile sender can build whose pieces all match their hashes.
func TestWalkRefusesMalformedTrees(t *testing.T) {
	// Each case builds a hostile ops tree over records the sender holds.
	entry := func(key string, h Hash) *Entry { return &Entry{Key: []byte(key), Hash: h[:]} }
	cases := []struct {
		name string
		root func(x *Index, rec Hash) Hash
	}{{
		name: "oversized node",
		root: func(x *Index, rec Hash) Hash {
			entries := make([]*Entry, MaxNodeEntries+1)
			for i := range entries {
				entries[i] = &Entry{Key: binary.BigEndian.AppendUint32(nil, uint32(i+1)), Hash: rec[:]}
			}
			return mustNode(t, x, 0, entries...)
		},
	}, {
		name: "child at the wrong level",
		root: func(x *Index, rec Hash) Hash {
			leaf := mustNode(t, x, 0, entry("a", rec))
			mid := mustNode(t, x, 1, entry("a", leaf))
			return mustNode(t, x, 1, entry("a", mid))
		},
	}, {
		name: "child beyond its parent's range",
		root: func(x *Index, rec Hash) Hash {
			left := mustNode(t, x, 0, entry("a", rec), entry("c", rec))
			right := mustNode(t, x, 0, entry("b", rec))
			return mustNode(t, x, 1, entry("a", left), entry("b", right))
		},
	}, {
		name: "child not starting at its parent's key",
		root: func(x *Index, rec Hash) Hash {
			return mustNode(t, x, 1, entry("a", mustNode(t, x, 0, entry("b", rec))))
		},
	}, {
		name: "empty inner node",
		root: func(x *Index, rec Hash) Hash { return mustNode(t, x, 1) },
	}}

	// Fetch what the walk accepts; the walk or the assembly must refuse.
	held := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 2}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 1}})
			rec, err := x.addRecord(testOp(1))
			if err != nil {
				t.Fatal(err)
			}
			setRoot(t, x, ListOps, tc.root(x, rec))
			w, err := NewWalk(x.Root(), held, NewStaging(64<<20))
			if err != nil {
				t.Fatal(err)
			}
			for err == nil && !w.Done() {
				for _, h := range w.Wants() {
					if err = w.Add(h, mustGet(t, x, h)); err != nil {
						break
					}
				}
			}
			if err == nil {
				_, err = w.Assemble()
			}
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// mustGet returns the encoding of the piece h names in x.
func mustGet(t *testing.T, x *Index, h Hash) []byte {
	data, ok, err := x.Get(h)
	if err != nil || !ok {
		t.Fatalf("index lacks piece: %v", err)
	}
	return data
}

// TestWalkFetchesOnlyDifference checks that a receiver one operation behind
// fetches the new operation and only the nodes on its path, and nothing at all
// when it holds the state.
func TestWalkFetchesOnlyDifference(t *testing.T) {
	// Hold 65536 operations; the source has one more.
	held := testState(t, 65536)
	heldIndex := mustBuild(t, held)
	next := held.CloneVT()
	next.Ops = append(next.Ops, testOp(65536))
	slices.SortFunc(next.Ops, func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) })
	src := mustBuild(t, next)

	// Fetch the descriptor, the changed nodes and the one record.
	w, err := NewWalk(src.Root(), heldIndex, NewStaging(64<<20))
	if err != nil {
		t.Fatal(err)
	}
	if n := fetch(t, w, src); n > 2+2*MaxLevel {
		t.Fatalf("fetched %d pieces for one new operation", n)
	}
	got, err := w.Assemble()
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(next) {
		t.Fatal("assembled state differs from the source")
	}

	// A receiver holding the state wants nothing.
	w, err = NewWalk(heldIndex.Root(), heldIndex, NewStaging(0))
	if err != nil {
		t.Fatal(err)
	}
	if !w.Done() {
		t.Fatal("walk of the held state wants pieces")
	}
	if got, err = w.Assemble(); err != nil || !got.EqualVT(held) {
		t.Fatalf("assembled held state differs: %v", err)
	}
}

// TestNextMatchesBuild walks an object through random writes, checkpoints that
// drop records, signature changes and trims, and checks after each that Next
// names and holds exactly what Build does, whichever earlier state it starts
// from.
func TestNextMatchesBuild(t *testing.T) {
	// Start from a multi-level state and its index.
	rng := rand.New(rand.NewPCG(1, 2))
	state := testState(t, 3000)
	x := mustBuild(t, state)
	first := x
	added := len(state.Ops)
	byHash := func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) }
	for step := range 120 {
		// Change a clone the way a host does, sharing the other records.
		state = state.Clone()
		switch rng.IntN(6) {
		case 0, 1:
			for range 1 + rng.IntN(4) {
				state.Ops = append(state.Ops, testOp(added))
				added++
			}
			slices.SortFunc(state.Ops, byHash)
		case 2:
			drop := rng.IntN(4)
			state.Ops = slices.DeleteFunc(state.Ops, func(*sobject.SOOperation) bool { return rng.IntN(8) < drop })
			state.Sequence = state.Sequence[min(len(state.Sequence), rng.IntN(3)):]
			state.Checkpoint = &sobject.SOCheckpoint{Inner: []byte{'k', byte(step)}}
		case 3:
			if n := len(state.Ops); n != 0 {
				i := rng.IntN(n)
				state.Ops[i] = &sobject.SOOperation{Inner: state.Ops[i].GetInner(), Signature: &peer.Signature{SigData: []byte{byte(step)}}}
			}
		case 4:
			state.Ops = state.Ops[:len(state.Ops)-min(len(state.Ops), rng.IntN(80))]
			state.KeyEpochs = append(state.KeyEpochs, &sobject.SOKeyEpoch{Epoch: uint64(3 + step)})
		case 5:
			for range 200 {
				state.Ops = append(state.Ops, testOp(added))
				added++
			}
			slices.SortFunc(state.Ops, byHash)
		}

		// Compare the next index with one built from nothing.
		want := mustBuild(t, state)
		next, err := x.Next(state)
		if err != nil {
			t.Fatal(err)
		}
		checkSameIndex(t, step, next, want)

		// An index several states back gives the same result.
		if next, err = first.Next(state); err != nil {
			t.Fatal(err)
		}
		checkSameIndex(t, step, next, want)
		x = next
	}
}

// checkSameIndex checks that two indexes hold the same pieces under the same
// hashes, and that got's nodes own their entries.
func checkSameIndex(t *testing.T, step int, got, want *Index) {
	// Compare the names, then every piece.
	t.Helper()
	if got.Root() != want.Root() {
		t.Fatalf("step %d: root differs", step)
	}
	if !maps.EqualFunc(got.encoded, want.encoded, bytes.Equal) {
		t.Fatalf("step %d: encoded nodes differ", step)
	}
	if !maps.EqualFunc(got.nodes, want.nodes, (*Node).EqualVT) {
		t.Fatalf("step %d: nodes differ", step)
	}
	if !maps.EqualFunc(got.records, want.records, func(a, b Record) bool { return a == b }) {
		t.Fatalf("step %d: records differ", step)
	}
	for _, list := range lists {
		if !slices.EqualFunc(got.RecordHashes(list), want.RecordHashes(list), bytes.Equal) {
			t.Fatalf("step %d: record hashes of list %d differ", step, list)
		}
	}

	// A node that kept its level's array would retain it across states.
	for _, n := range got.nodes {
		if cap(n.Entries) > 2*MaxNodeEntries {
			t.Fatalf("step %d: node of %d entries retains %d", step, len(n.Entries), cap(n.Entries))
		}
	}
}

// TestNextEncodesOnlyDifference checks that indexing one new operation builds
// only the nodes above it, at two state sizes.
func TestNextEncodesOnlyDifference(t *testing.T) {
	// Count the nodes a one operation change builds at two sizes.
	for _, n := range []int{8192, 65536} {
		held := testState(t, n)
		x := mustBuild(t, held)
		next := held.Clone()
		next.Ops = append(next.Ops, testOp(n))
		slices.SortFunc(next.Ops, func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) })
		y, err := x.Next(next)
		if err != nil {
			t.Fatal(err)
		}

		// Only the nodes above the change are new. The lists copied with
		// each state rebuild their one small node.
		built := 0
		for h, node := range y.nodes {
			if x.nodes[h] != node {
				built++
			}
		}
		if built > 2+2*MaxLevel {
			t.Fatalf("%d operations: built %d nodes for one new operation", n, built)
		}
	}
}

// TestStagingLimit checks that a full Staging refuses a piece without changing
// the walk, that Retain frees room, and that a resumed walk reuses what was
// staged.
func TestStagingLimit(t *testing.T) {
	// Stage until the limit refuses a piece.
	src := mustBuild(t, testState(t, 3000))
	held := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 2}})
	staging := NewStaging(4096)
	w, err := NewWalk(src.Root(), held, staging)
	if err != nil {
		t.Fatal(err)
	}
	var refused Hash
	for refused == (Hash{}) {
		for _, h := range w.Wants() {
			if err := w.Add(h, mustGet(t, src, h)); errors.Is(err, ErrStagingFull) {
				refused = h
				break
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Contains(w.Wants(), refused) || staging.Room() < 0 {
		t.Fatal("refused piece left the walk or overfilled the staging")
	}

	// Resume with room: the new walk fetches only what was not staged.
	staged := 4096 - staging.Room()
	staging.limit = 64 << 20
	resumed, err := NewWalk(src.Root(), held, staging)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(resumed.Wants(), refused) || len(resumed.Wants()) == 0 {
		t.Fatal("resumed walk does not want the refused piece")
	}
	fetch(t, resumed, src)
	if _, err := resumed.Assemble(); err != nil {
		t.Fatal(err)
	}

	// Retain frees what it drops.
	staging.Retain(func(Hash) bool { return false })
	if staging.Room() != staging.limit || staged == 0 {
		t.Fatalf("retain left %d bytes", staging.limit-staging.Room())
	}
}

// TestRangeRefusesBrokenRanges assembles a piece from ranges, and checks that a
// range that does not continue the piece, or changes its size, is refused
// without changing the Range, and that an altered range yields bytes that do
// not match the piece's hash.
func TestRangeRefusesBrokenRanges(t *testing.T) {
	// A piece of three ranges assembles to its bytes.
	piece := bytes.Repeat([]byte("abcdefgh"), 4)
	total := uint64(len(piece))
	var r Range
	for _, at := range []uint64{0, 12, 24} {
		end := min(at+12, total)
		done, err := r.Add(at, total, piece[at:end], total)
		if err != nil || done != (end == total) {
			t.Fatalf("range at %d: done %v, err %v", at, done, err)
		}
	}
	if !bytes.Equal(r.Bytes(), piece) {
		t.Fatal("assembled bytes differ from the piece")
	}

	// A piece over the limit, a gap, a duplicate, an overlap, a range past
	// the piece, an empty range before the end and a changed size are each
	// refused, and leave the Range where it was.
	if _, err := (&Range{}).Add(0, total, piece[:12], total-1); !errors.Is(err, ErrMalformed) {
		t.Fatalf("oversized piece: %v", err)
	}
	var partial Range
	if _, err := partial.Add(0, total, piece[:12], total); err != nil {
		t.Fatal(err)
	}
	for name, add := range map[string]func() (bool, error){
		"gap":       func() (bool, error) { return partial.Add(16, total, piece[16:20], total) },
		"duplicate": func() (bool, error) { return partial.Add(0, total, piece[:12], total) },
		"overlap":   func() (bool, error) { return partial.Add(8, total, piece[8:16], total) },
		"past end":  func() (bool, error) { return partial.Add(12, total, bytes.Repeat([]byte("x"), 24), total) },
		"empty":     func() (bool, error) { return partial.Add(12, total, nil, total) },
		"resized":   func() (bool, error) { return partial.Add(12, total+1, piece[12:24], total+1) },
	} {
		if _, err := add(); !errors.Is(err, ErrMalformed) || partial.Next() != 12 || partial.Total() != total {
			t.Fatalf("%s: err %v, next %d, total %d", name, err, partial.Next(), partial.Total())
		}
	}

	// An altered range completes the Range, but the walk refuses the bytes
	// as the piece its hash names.
	src := mustBuild(t, testState(t, 4))
	held := mustBuild(t, &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 2}})
	w, err := NewWalk(src.Root(), held, NewStaging(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	h, ok := w.Next()
	if !ok {
		t.Fatal("walk wants nothing")
	}
	data := slices.Clone(mustGet(t, src, h))
	var altered Range
	half := uint64(len(data) / 2)
	if _, err := altered.Add(0, uint64(len(data)), data[:half], uint64(len(data))); err != nil {
		t.Fatal(err)
	}
	tail := slices.Clone(data[half:])
	tail[0] ^= 1
	if done, err := altered.Add(half, uint64(len(data)), tail, 0); !done || err != nil {
		t.Fatalf("altered range: done %v, err %v", done, err)
	}
	if err := w.Add(h, altered.Bytes()); !errors.Is(err, ErrMalformed) {
		t.Fatalf("altered piece: %v", err)
	}
}
