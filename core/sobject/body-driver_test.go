package sobject

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// errTestBodyBlock stands in for a block the body cannot read yet.
var errTestBodyBlock = errors.New("block not available")

// testBody is a Body whose state is the data of the applied operations joined
// in order, or with hashed the hex SHA-256 of the previous state and the data,
// which keeps each state small for long chains. It refuses "solo" unless it is
// the first operation applied above the checkpoint, and fails "missing" while
// missing is set.
type testBody struct {
	// base is the state of the installed checkpoint.
	base string
	// states are the states after each applied operation.
	states []string
	// applies records the index of every Apply call.
	applies []int
	// installs records the covered count of every Install call.
	installs []int
	// missing makes Apply fail the "missing" operation.
	missing bool
	// gap makes the failure of "missing" a gap wait with no Wake.
	gap bool
	// storeGate holds each store Root returns until storeGate closes,
	// when set.
	storeGate chan struct{}
	// storeErr fails each store Root returns, when set.
	storeErr error
	// hashed chains each state as a hash instead of joining the data.
	hashed bool
}

// stateAt returns the state after the first n operations.
func (b *testBody) stateAt(n int) string {
	if n == 0 {
		return b.base
	}
	return b.states[n-1]
}

// Root returns the state after the first n operations.
func (b *testBody) Root(_ context.Context, n int) ([]byte, func(context.Context) error, error) {
	if n > len(b.states) {
		return nil, nil, nil
	}
	gate, storeErr := b.storeGate, b.storeErr
	return []byte(b.stateAt(n)), func(ctx context.Context) error {
		if gate == nil {
			return storeErr
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}, nil
}

// Apply appends the operation's data to the state before index.
func (b *testBody) Apply(_ context.Context, index int, op *OrderedOperation) (string, error) {
	// Continue from the state before index.
	b.applies = append(b.applies, index)
	if index > len(b.states) {
		return "", errors.New("apply past the applied operations")
	}
	b.states = b.states[:index]
	prev := b.stateAt(index)

	// Refuse or fail by the operation's data.
	data := string(op.Data)
	reason := op.Refused
	switch {
	case data == "missing" && b.missing && b.gap:
		gap := &SOReplayWait{State: &SOReplayWait_Gap{Gap: &SOReplayWaitGap{}}}
		return "", &BodyWait{Wait: gap, Err: errTestBodyBlock}
	case data == "missing" && b.missing:
		return "", errTestBodyBlock
	case data == "solo" && prev != b.base:
		reason = "solo follows another operation"
	}
	next := prev
	if reason == "" && b.hashed {
		sum := sha256.Sum256([]byte(prev + data))
		next = hex.EncodeToString(sum[:])
	} else if reason == "" {
		next = prev + data
	}
	b.states = append(b.states, next)
	return reason, nil
}

// Hold holds nothing: the test body's states are in memory.
func (b *testBody) Hold(context.Context, *OrderEvent) error {
	return nil
}

// Install resets the state to the checkpoint's, keeping the later states
// when the state after covered equals it.
func (b *testBody) Install(_ context.Context, ev *OrderEvent, covered int, _ *SOOperationSet) (bool, error) {
	b.installs = append(b.installs, covered)
	data := string(ev.Checkpoint.GetStateData())
	kept := covered >= 0 && covered <= len(b.states) && b.stateAt(covered) == data
	if kept {
		b.states = slices.Clone(b.states[covered:])
	} else {
		b.states = nil
	}
	b.base = data
	return kept, nil
}

// testCheckpoint adopts the stable checkpoint of state covering prefix with
// the state data data, signed by the owner priv.
func testCheckpoint(t *testing.T, state *SOState, priv crypto.PrivKey, prefix [][]byte, data string) {
	t.Helper()
	xfrm, err := testHandle(t, state, priv).GetTransformer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	enc, err := xfrm.EncodeBlock([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := state.BuildStableCheckpoint(mockSharedObjectID, priv, prefix, enc)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AdoptCheckpoint(mockSharedObjectID, checkpoint); err != nil {
		t.Fatal(err)
	}
}

// writeConcurrentOp writes data as priv's next operation referencing no other
// author's operation, so it is concurrent with every operation it does not
// follow in its own chain.
func writeConcurrentOp(t *testing.T, state *SOState, priv crypto.PrivKey, data string) *SOOperation {
	// Link only to the author's own chain.
	t.Helper()
	set, err := state.OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	handle := testHandle(t, state, priv)
	link := state.NextOperationLink(set, handle.peerID.String())
	link.Parents = nil

	// Encrypt, sign and add it.
	xfrm, err := handle.GetTransformer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	enc, err := xfrm.EncodeBlock([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	op, err := BuildSOOperation(mockSharedObjectID, priv, enc, link, NewSOOperationLocalID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.AddOperation(mockSharedObjectID, op); err != nil {
		t.Fatal(err)
	}
	return op
}

// TestBodyDriverRunThrough drives a body through an order that grows, a late
// operation that sorts ahead of every applied one, a body error, a checkpoint
// the body agrees with and one it does not.
func TestBodyDriverRunThrough(t *testing.T) {
	// Hold an owner and two writers. The driver runs as the owner.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	body := &testBody{}
	var reports []*BodyReport
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	le := logrus.New().WithField("test", t.Name())
	d := NewBodyDriver(le, so, body, func(r *BodyReport) { reports = append(reports, r) }, nil)
	step := func() *OrderEvent {
		t.Helper()
		snap := testHandle(t, state, keys[0])
		if err := d.Step(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		ev, err := ReadOrder(t.Context(), snap)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}

	// The first step installs the genesis checkpoint and applies the order.
	solo := writeTestOp(t, state, keys[0], "solo")
	writeTestOp(t, state, keys[0], "a")
	step()
	if got := body.stateAt(len(body.states)); got != "soloa" {
		t.Fatalf("state %q; want soloa", got)
	}
	if !slices.Equal(body.installs, []int{-1}) || !slices.Equal(body.applies, []int{0, 1}) {
		t.Fatalf("installs %v applies %v; want [-1] and [0 1]", body.installs, body.applies)
	}

	// A step with nothing new applies nothing.
	body.applies = nil
	step()
	if len(body.applies) != 0 {
		t.Fatalf("an unchanged order applied %v", body.applies)
	}

	// A concurrent operation from another writer that sorts ahead of every
	// applied operation makes the driver apply from the first index, and the
	// owner's "solo" edit, applied before, is now refused: a revocation.
	for {
		op := writeConcurrentOp(t, state, keys[1], "b")
		if strings.Compare(string(op.Hash()), string(solo.Hash())) < 0 {
			break
		}
		state.Ops = slices.DeleteFunc(state.Ops, func(o *SOOperation) bool { return o == op })
	}
	step()
	if body.applies[0] != 0 {
		t.Fatalf("late operation applied from index %d; want 0", body.applies[0])
	}
	if got := body.stateAt(len(body.states)); got != "ba" {
		t.Fatalf("state %q; want ba", got)
	}
	last := reports[len(reports)-1]
	if len(last.RejectedEdits) != 1 || string(last.RejectedEdits[0].GetOpHash()) != string(solo.Hash()) {
		t.Fatalf("rejected edits %v; want the solo edit", last.RejectedEdits)
	}
	if !slices.Equal(last.RejectedEdits[0].GetLostToPeerIds(), []string{peers[1].GetPeerID().String()}) {
		t.Fatalf("solo lost to %v; want the late writer", last.RejectedEdits[0].GetLostToPeerIds())
	}

	// A body error stops the step at its operation, and replay waits to
	// retry at the deadline of the first backoff.
	body.missing = true
	writeTestOp(t, state, keys[2], "missing")
	snap := testHandle(t, state, keys[0])
	before := time.Now()
	if err := d.Step(t.Context(), snap); !errors.Is(err, errTestBodyBlock) {
		t.Fatalf("step error %v; want the missing block", err)
	}
	deadline := time.UnixMilli(int64(d.replay.GetWaiting().GetRetry().GetDeadlineUnixMs())) //nolint:gosec // a time after the epoch.
	if d.backoff != bodyRetryMin || deadline.Before(before.Add(bodyRetryMin).Truncate(time.Millisecond)) || deadline.After(time.Now().Add(bodyRetryMin)) {
		t.Fatalf("replay %v backoff %v; want a retry at now+%v", d.replay, d.backoff, bodyRetryMin)
	}

	// A gap waits with no Wake: replay shows the gap, and the backoff
	// grows, as only a retry can tell when the block arrives.
	body.gap = true
	var wait *BodyWait
	if err := d.Step(t.Context(), snap); !errors.As(err, &wait) || wait.Wake != nil || !errors.Is(err, errTestBodyBlock) {
		t.Fatalf("step error %v; want a gap wait over the missing block", err)
	}
	if d.replay.GetWaiting().GetGap() == nil || d.backoff != 2*bodyRetryMin {
		t.Fatalf("replay %v backoff %v; want the gap and %v", d.replay, d.backoff, 2*bodyRetryMin)
	}

	// The next step resumes at the operation, catches up, and resets the
	// backoff.
	body.missing, body.gap = false, false
	body.applies = nil
	ev := step()
	if !slices.Equal(body.applies, []int{len(ev.Order) - 1}) {
		t.Fatalf("resumed at %v; want [%d]", body.applies, len(ev.Order)-1)
	}
	if d.replay.GetCaughtUp() == nil || d.backoff != 0 {
		t.Fatalf("replay %v backoff %v; want caught up and no backoff", d.replay, d.backoff)
	}

	// A checkpoint over the first two operations with the state the body
	// reached there keeps the operations after them.
	prefix := ev.Order[:2]
	testCheckpoint(t, state, keys[0], prefix, body.stateAt(2))
	body.applies = nil
	step()
	if !slices.Equal(body.installs[len(body.installs)-1:], []int{2}) || len(body.applies) != 0 {
		t.Fatalf("install %v applies %v; want covered 2 and nothing applied", body.installs, body.applies)
	}
	if last := reports[len(reports)-1]; last.CheckpointMismatch != nil {
		t.Fatalf("matching checkpoint reported a mismatch at %d", last.CheckpointMismatch.GetHeight())
	}

	// A checkpoint with another state is a mismatch: the body applies every
	// operation above it again.
	writeTestOp(t, state, keys[0], "c")
	ev = step()
	testCheckpoint(t, state, keys[0], ev.Order[:1], "other")
	body.applies = nil
	ev = step()
	if last := reports[len(reports)-1]; last.CheckpointMismatch == nil {
		t.Fatal("differing checkpoint reported no mismatch")
	}
	if got := body.stateAt(len(body.states)); len(body.applies) != len(ev.Order) || !strings.HasPrefix(got, "other") || !strings.HasSuffix(got, "c") {
		t.Fatalf("applies %v state %q; want every operation over other", body.applies, body.stateAt(len(body.states)))
	}

	// Over 10 and 100 operations above the checkpoint, a step after one new
	// operation applies only it and installs nothing, as the Phase 3 path
	// walk says: the apply loop is proportional to the new positions.
	for _, n := range []int{10, 100} {
		state, _ := newTestSOState(t, peers)
		body := &testBody{}
		d := NewBodyDriver(le, so, body, nil, nil)
		for i := range n {
			writeTestOp(t, state, keys[i%len(keys)], "x")
		}
		if err := d.Step(t.Context(), testHandle(t, state, keys[0])); err != nil {
			t.Fatal(err)
		}
		body.applies, body.installs = nil, nil
		writeTestOp(t, state, keys[0], "y")
		if err := d.Step(t.Context(), testHandle(t, state, keys[0])); err != nil {
			t.Fatal(err)
		}
		if len(body.applies) != 1 || len(body.installs) != 0 {
			t.Fatalf("over %d operations a new one applied %v and installed %v; want one apply", n, body.applies, body.installs)
		}
	}
}

// TestBodyDriverDropsOperationsACutRemoves checks that a driver whose body
// applied a writer's operations, then sees a removal that cuts the writer
// through its first one, applies again from the first cut operation and
// reaches the state of a driver that starts after the cut. It fails when the
// driver keeps every applied position the order still lists.
func TestBodyDriverDropsOperationsACutRemoves(t *testing.T) {
	// The writer writes two operations and the owner one.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	removedID := peers[1].GetPeerID().String()
	state, genesis := newTestSOState(t, peers)
	writeTestOp(t, state, keys[1], "w1")
	writeTestOp(t, state, keys[1], "w2")
	writeTestOp(t, state, keys[0], "a")

	// The warm driver applies all three.
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	le := logrus.New().WithField("test", t.Name())
	warm := &testBody{}
	dw := NewBodyDriver(le, so, warm, nil, nil)
	if err := dw.Step(t.Context(), testHandle(t, state, keys[0], genesis)); err != nil {
		t.Fatal(err)
	}
	if got := warm.stateAt(len(warm.states)); !strings.Contains(got, "w2") {
		t.Fatalf("state %q before the cut; want w2 applied", got)
	}

	// The owner removes the writer through its first operation.
	next := state.GetConfig().CloneVT()
	next.Participants = next.Participants[:1]
	if err := pinRemovedAuthors(mockSharedObjectID, state, next, []string{removedID}, map[string]uint64{removedID: 1}); err != nil {
		t.Fatal(err)
	}
	removal, err := BuildSOConfigChange(mockSharedObjectID, state.GetConfig(), next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	state.Config, err = VerifyConfigChange(mockSharedObjectID, state.GetConfig(), removal)
	if err != nil {
		t.Fatal(err)
	}

	// Both drivers step under the cut and reach the same state, without w2.
	cold := &testBody{}
	dc := NewBodyDriver(le, so, cold, nil, nil)
	for _, d := range []*BodyDriver{dw, dc} {
		if err := d.Step(t.Context(), testHandle(t, state, keys[0], genesis)); err != nil {
			t.Fatal(err)
		}
	}
	got, want := warm.stateAt(len(warm.states)), cold.stateAt(len(cold.states))
	if got != want || strings.Contains(got, "w2") || !strings.Contains(got, "w1") {
		t.Fatalf("after the cut the warm state is %q and the cold one %q; want them equal, with w1 and without w2", got, want)
	}
}

// TestBodyDriverCheckpoints checks that an owner's driver signs a checkpoint
// over the stable prefix once MinCheckpointOperations operations are stable,
// with the state the body's Root holds, once the store Root returns finished
// in the background while the driver applied a later operation, and that the
// next step installs it keeping nothing to apply again. With a deadline it
// checkpoints a lone stable operation once that waited the deadline.
func TestBodyDriverCheckpoints(t *testing.T) {
	// Host a Space whose only writer is the owner.
	peers := createMockPeers(t, 1)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	g := newGroupHost(t.Context(), state)
	body := &testBody{}
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	le := logrus.New().WithField("test", t.Name())
	d := NewBodyDriver(le, so, body, nil, NewBodyCheckpointer(g.host, keys[0], testStepFactorySet(), 0))

	// Below the threshold the driver signs nothing.
	held := g.ctr.GetValue().Clone()
	for range MinCheckpointOperations - 1 {
		writeTestOp(t, held, keys[0], "x")
	}
	g.ctr.SetValue(held)
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if h := mustHeight(t, g.ctr.GetValue()); h != 0 {
		t.Fatalf("checkpointed below the threshold at height %d", h)
	}

	// At the threshold a store that fails backs off: the step it wakes signs
	// nothing and arms its wake for the backoff, rather than failing again
	// at once.
	body.storeErr = errTestBodyBlock
	held = g.ctr.GetValue().Clone()
	writeTestOp(t, held, keys[0], "y")
	g.ctr.SetValue(held)
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	<-d.wake
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if d.storing || d.checkpointRetryAt.Before(time.Now()) || !d.checkpointAt.Equal(d.checkpointRetryAt) {
		t.Fatalf("storing %v retry at %v wake at %v after a failed store", d.storing, d.checkpointRetryAt, d.checkpointAt)
	}
	body.storeErr = nil
	d.checkpointRetryAt = time.Time{}

	// Past the backoff it takes the body's state there and stores it in the
	// background: while the store runs the driver applies a later operation
	// and signs nothing, and once the store returns it signs a checkpoint
	// over every stable operation it took, carrying that state.
	body.storeGate = make(chan struct{})
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	held = g.ctr.GetValue().Clone()
	writeTestOp(t, held, keys[0], "z")
	g.ctr.SetValue(held)
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if n := len(body.states); n != MinCheckpointOperations+1 {
		t.Fatalf("applied %d operations while the checkpoint stored; want %d", n, MinCheckpointOperations+1)
	}
	if h := mustHeight(t, g.ctr.GetValue()); h != 0 {
		t.Fatalf("checkpointed at height %d before its store returned", h)
	}
	close(body.storeGate)
	if _, err := g.ctr.WaitValueWithValidator(t.Context(), func(state *SOState) (bool, error) {
		return mustHeight(t, state) == 1, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(g.ctr.GetValue().GetOps()); n != 1 {
		t.Fatalf("the checkpoint left %d operations; want the later one", n)
	}
	first := mustPrevAuthors(t, g.ctr.GetValue(), nil)

	// The next step installs it: the body reached its state, so it keeps the
	// later operation and applies nothing again.
	body.applies = nil
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if got := body.installs[len(body.installs)-1]; got != MinCheckpointOperations {
		t.Fatalf("installed covering %d; want %d", got, MinCheckpointOperations)
	}
	if len(body.applies) != 0 || body.base != strings.Repeat("x", MinCheckpointOperations-1)+"y" {
		t.Fatalf("applies %v base %q after the checkpoint", body.applies, body.base)
	}

	// With a deadline, the step that finds the later operation stable signs
	// nothing yet and arms its wake for the deadline. Once the operation has
	// waited the deadline, the next step checkpoints it alone.
	d.checkpointer.deadline = time.Hour
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if h := mustHeight(t, g.ctr.GetValue()); h != 1 || d.checkpointAt.IsZero() {
		t.Fatalf("height %d and deadline %v before the deadline", h, d.checkpointAt)
	}
	d.stableSince = time.Now().Add(-time.Hour)
	if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ctr.WaitValueWithValidator(t.Context(), func(state *SOState) (bool, error) {
		return mustHeight(t, state) == 2, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(g.ctr.GetValue().GetOps()); n != 0 {
		t.Fatalf("the deadline checkpoint left %d operations", n)
	}
	mustPrevAuthors(t, g.ctr.GetValue(), first)
}

// TestBodyDriverCheckpointsLargeOperations checks that an owner's driver with
// no deadline signs a checkpoint once its stable operations reach
// CheckpointBytes, well before MinCheckpointOperations, so a run of large
// writes is checkpointed before AddOperation refuses the author at
// MaxPeerPendingBytes.
func TestBodyDriverCheckpointsLargeOperations(t *testing.T) {
	// Host a Space whose only writer is the owner.
	peers := createMockPeers(t, 1)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	g := newGroupHost(t.Context(), state)
	body := &testBody{}
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	le := logrus.New().WithField("test", t.Name())
	d := NewBodyDriver(le, so, body, nil, NewBodyCheckpointer(g.host, keys[0], testStepFactorySet(), 0))

	// Each operation is an eighth of CheckpointBytes: below it the driver
	// signs nothing, and the eighth stable operation is due.
	data := strings.Repeat("l", CheckpointBytes/8)
	for i := range 8 {
		held := g.ctr.GetValue().Clone()
		writeTestOp(t, held, keys[0], data)
		g.ctr.SetValue(held)
		if err := d.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
			t.Fatal(err)
		}
		if i < 7 && d.storing {
			t.Fatalf("checkpointing after %d operations below CheckpointBytes", i+1)
		}
	}
	if _, err := g.ctr.WaitValueWithValidator(t.Context(), func(state *SOState) (bool, error) {
		return mustHeight(t, state) == 1, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(g.ctr.GetValue().GetOps()); n != 0 {
		t.Fatalf("the byte checkpoint left %d operations", n)
	}
}

// mustPrevAuthors checks that state's checkpoint records prev, the Authors of
// the checkpoint before it, as its PrevAuthors, present even when empty, and
// returns its own Authors.
func mustPrevAuthors(t *testing.T, state *SOState, prev []*SOOperationPosition) []*SOOperationPosition {
	t.Helper()
	inner, err := state.GetCheckpointInner()
	if err != nil {
		t.Fatal(err)
	}
	got := inner.GetOutcomes().GetPrevAuthors()
	if got == nil || !(&SOCheckpointAuthors{Authors: prev}).EqualVT(got) {
		t.Fatalf("height %d prev authors %v, want %v", inner.GetHeight(), got, prev)
	}
	return inner.GetAuthors()
}

// mustHeight returns the height of state's checkpoint.
func mustHeight(t *testing.T, state *SOState) uint64 {
	t.Helper()
	inner, err := state.GetCheckpointInner()
	if err != nil {
		t.Fatal(err)
	}
	return inner.GetHeight()
}
