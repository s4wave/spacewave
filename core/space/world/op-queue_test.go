package space_world

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// groupRecorder is a SharedObject that signs every operation of a group it can
// encode and then reports the results write sets.
type groupRecorder struct {
	sobject.SharedObject
	// groups are the operations it was passed, by group.
	groups [][]*sobject.GroupedOperation
	// write sets the results of the group's signed operations, or stores all.
	write func(signed []*sobject.GroupedOperation)
}

// QueueOperationWithReceipt is never called while groups are on.
func (g *groupRecorder) QueueOperationWithReceipt(context.Context, []byte, *sobject.SignedOperationReceipt) (string, *sobject.SOOperationPosition, error) {
	return "", nil, errors.New("operation queued outside a group")
}

// QueueOperations signs ops in order and reports their results.
func (g *groupRecorder) QueueOperations(_ context.Context, ops []*sobject.GroupedOperation) {
	// Encode and identify each operation, as AddLocalOperations does.
	g.groups = append(g.groups, ops)
	var signed []*sobject.GroupedOperation
	for _, op := range ops {
		data, err := op.Encode()
		if err != nil {
			op.Fail(err)
			continue
		}
		op.Position = &sobject.SOOperationPosition{OpHash: append([]byte("hash of "), data...)}
		if op.Receipt != nil {
			op.Receipt.Publish(op.Position)
		}
		signed = append(signed, op)
	}
	if g.write != nil {
		g.write(signed)
	}
}

// groupQueue is an opQueue over a groupRecorder with the results it reported.
type groupQueue struct {
	opQueue
	// a is the adapter the admissions belong to.
	a *Adapter
	// so records the groups.
	so *groupRecorder
	// results are the reported errors, by admission.
	results map[*spaceAdmission]error
}

// newGroupQueue returns an empty queue whose admissions record expected writes.
func newGroupQueue(t *testing.T) *groupQueue {
	t.Helper()
	a, _, _, _ := newDropAdapter(t, "payload")
	a.expectWrites = true
	a.settles = newSettleSet()
	so := &groupRecorder{}
	return &groupQueue{opQueue: opQueue{so: so, groups: so}, a: a, so: so, results: make(map[*spaceAdmission]error)}
}

// add queues n operations, each built on the one before it.
func (g *groupQueue) add(t *testing.T, n int) []*spaceAdmission {
	t.Helper()
	root, err := block.BuildBlockRef([]byte("candidate"), nil)
	if err != nil {
		t.Fatal(err)
	}
	adms := make([]*spaceAdmission, n)
	for i := range adms {
		adms[i] = g.a.newAdmission(world.Candidate{Root: root}, []byte(strconv.Itoa(i)), nil, nil)
		if i != 0 {
			adms[i].after = adms[i-1]
		}
		g.push(adms[i])
	}
	return adms
}

// run executes the queue until it reported count results or ended by itself.
func (g *groupQueue) run(t *testing.T, count int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.runContext(ctx, func() {
		if len(g.results) == count {
			cancel()
		}
	})
	if len(g.results) != count {
		t.Fatalf("%d operations have a result, want %d", len(g.results), count)
	}
}

// runContext executes the queue until ctx ends, calling reported after each
// result.
func (g *groupQueue) runContext(ctx context.Context, reported func()) {
	_ = g.execute(ctx, func(adm *spaceAdmission, _ *sobject.SOOperationPosition, err error) {
		g.results[adm] = err
		reported()
	})
}

// TestExecuteGroups checks what executeGroups writes together and which
// operations each failure reaches.
func TestExecuteGroups(t *testing.T) {
	errDropped, errRefused := errors.New("move dropped"), errors.New("write refused")

	// A write takes at most maxOperationGroup waiting operations.
	t.Run("limit", func(t *testing.T) {
		g := newGroupQueue(t)
		g.add(t, maxOperationGroup+6)
		g.run(t, maxOperationGroup+6)
		if len(g.so.groups) != 2 || len(g.so.groups[0]) != maxOperationGroup || len(g.so.groups[1]) != 6 {
			t.Fatalf("%d groups, want one of %d and one of 6", len(g.so.groups), maxOperationGroup)
		}
	})

	// An operation whose moves were dropped is left out, and the ones built on
	// it fail with it. The ones before it are stored.
	t.Run("dropped moves", func(t *testing.T) {
		g := newGroupQueue(t)
		adms := g.add(t, 5)
		adms[2].moves.err = errDropped
		g.run(t, 5)
		if g.results[adms[0]] != nil || g.results[adms[1]] != nil {
			t.Fatalf("operations before the drop: %v, %v", g.results[adms[0]], g.results[adms[1]])
		}
		if !errors.Is(g.results[adms[2]], errDropped) {
			t.Fatalf("dropped operation: %v", g.results[adms[2]])
		}
		for _, adm := range adms[3:] {
			if !errors.Is(g.results[adm], errBaseUnsigned) {
				t.Fatalf("operation built on the dropped one: %v", g.results[adm])
			}
		}
		if len(g.so.groups) != 1 || len(g.so.groups[0]) != 4 {
			t.Fatalf("the dropped operation reached the state write: %d groups", len(g.so.groups))
		}
	})

	// A refused write fails its signed operations, and the operation that
	// waited behind them on the refused base is never signed.
	t.Run("refused base", func(t *testing.T) {
		g := newGroupQueue(t)
		g.so.write = func(signed []*sobject.GroupedOperation) {
			for _, op := range signed {
				op.Fail(errRefused)
			}
		}
		adms := g.add(t, maxOperationGroup+1)
		g.run(t, len(adms))
		for i, adm := range adms[:maxOperationGroup] {
			if !errors.Is(g.results[adm], errRefused) {
				t.Fatalf("operation %d of the refused group: %v", i, g.results[adm])
			}
		}
		last := adms[maxOperationGroup]
		if !errors.Is(g.results[last], errBaseUnsigned) || len(last.receipt.OpHash()) != 0 {
			t.Fatalf("operation built on a refused write: %v, signed %v", g.results[last], len(last.receipt.OpHash()) != 0)
		}
	})

	// An unknown outcome is reported for every operation of the group.
	t.Run("unknown", func(t *testing.T) {
		g := newGroupQueue(t)
		g.so.write = func(signed []*sobject.GroupedOperation) {
			for _, op := range signed {
				op.Fail(sobject.ErrStateWriteUnknown)
			}
		}
		adms := g.add(t, 3)
		g.run(t, 3)
		for i, adm := range adms {
			if !errors.Is(g.results[adm], sobject.ErrStateWriteUnknown) {
				t.Fatalf("operation %d: %v, want an unknown outcome", i, g.results[adm])
			}
		}
	})

	// Once the run ends, a stored operation is still reported and a failed one
	// is left for the run's end to decide.
	t.Run("canceled", func(t *testing.T) {
		g := newGroupQueue(t)
		adms := g.add(t, 3)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		g.so.write = func(signed []*sobject.GroupedOperation) {
			cancel()
			signed[2].Fail(context.Canceled)
		}
		g.runContext(ctx, func() {})
		_, failed := g.results[adms[2]]
		if len(g.results) != 2 || failed {
			t.Fatalf("%d results, want those of the two stored operations", len(g.results))
		}
	})

	// A stopped queue passes nothing on.
	t.Run("stopped", func(t *testing.T) {
		g := newGroupQueue(t)
		adms := g.add(t, 3)
		g.stop(world.ErrEngineRetired)
		g.run(t, 3)
		for i, adm := range adms {
			if !errors.Is(g.results[adm], world.ErrEngineRetired) {
				t.Fatalf("operation %d: %v, want the stop's error", i, g.results[adm])
			}
		}
		if len(g.so.groups) != 0 {
			t.Fatal("a stopped queue wrote a group")
		}
	})

	// One landing covers the group's moves although its newest operation, an
	// acknowledgment, queued none.
	t.Run("one landing", func(t *testing.T) {
		g := newGroupQueue(t)
		adms := g.add(t, 3)
		for i, adm := range adms {
			ref, err := block.BuildBlockRef([]byte("world "+strconv.Itoa(i)), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := addPending(withQueuing(t.Context(), &adm.moves), g.a, ref); err != nil {
				t.Fatal(err)
			}
		}
		g.push(g.a.newAdmission(world.Candidate{}, nil, nil, nil))
		var waited []bool
		defer SetLandHook(func(queued bool) error {
			waited = append(waited, queued)
			return nil
		})()
		g.run(t, 4)
		if !slices.Equal(waited, []bool{true, false, false, false, false}) {
			t.Fatalf("landings with a queued move %v, want only the first", waited)
		}
	})
}
