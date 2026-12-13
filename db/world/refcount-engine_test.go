package world_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestRefCountEngineRevisionReads checks that revision reads follow committed
// changes through the resolved engine without acquiring caller transactions.
func TestRefCountEngineRevisionReads(t *testing.T) {
	// Instrument only the transaction boundary around the real testbed engine.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	counted := &seqnoCountingEngine{Engine: tb.Engine}
	var inner world.Engine = counted
	engine := world.NewRefCountEngine(ctx, true, func(context.Context, func()) (*world.Engine, func(), error) {
		return &inner, func() {}, nil
	})
	t.Cleanup(engine.ClearContext)

	// Read the initial sequence number through the resolved engine.
	before, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Commit through a separate handle to the same engine.
	var createdObject world.ObjectState
	createdObject, _, err = world.CreateWorldObject(ctx, tb.WorldState, "seqno/example", func(cursor *block.Cursor) error {
		cursor.SetBlock(block_mock.NewExample("before"), true)
		return nil
	})
	world.ReleaseObjectState(createdObject)
	if err != nil {
		t.Fatal(err)
	}
	want, _, err := tb.WorldState.ApplyWorldOp(ctx, world_mock.NewMockWorldOp("seqno/example", "after"), "")
	if err != nil {
		t.Fatal(err)
	}
	if want <= before {
		t.Fatalf("committed revision = %d, want greater than %d", want, before)
	}

	// Both revision reads must use the engine's existing read contract.
	got, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("revision = %d, want %d", got, want)
	}
	if counted.transactions != 0 {
		t.Fatalf("revision reads acquired %d caller transactions", counted.transactions)
	}
	if counted.reads != 2 {
		t.Fatalf("engine revision reads = %d, want 2", counted.reads)
	}
}

// seqnoCountingEngine measures wrapper calls while retaining real engine behavior.
// Its counters are accessed only by the synchronous test caller.
type seqnoCountingEngine struct {
	// Engine supplies the real storage and publication behavior.
	world.Engine
	// transactions counts caller-owned transaction acquisitions.
	transactions int
	// reads counts direct engine revision reads.
	reads int
}

// NewTransaction counts and forwards a caller-owned transaction acquisition.
func (e *seqnoCountingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	e.transactions++
	return e.Engine.NewTransaction(ctx, write)
}

// GetSeqno counts and forwards a direct revision read.
func (e *seqnoCountingEngine) GetSeqno(ctx context.Context) (uint64, error) {
	e.reads++
	return e.Engine.GetSeqno(ctx)
}

// TestRefCountEngineReplacedWorld checks that a wait and a durability fence
// parked past the head of an engine that retires return when its successor
// serves a lower World, and that the change feed reports the replacement as an
// unknown change at the successor's seqno before it continues there.
func TestRefCountEngineReplacedWorld(t *testing.T) {
	// Park a wait past the old head, then retire the old engine.
	ctx := t.Context()
	retire := make(chan struct{})
	engine := newReplacedRefCount(t, &replacedEngine{seqno: 5, retire: retire}, &replacedEngine{seqno: 2})
	waited := make(chan error, 1)
	var seqno uint64
	go func() {
		var err error
		seqno, err = engine.WaitSeqno(ctx, 6)
		waited <- err
	}()
	close(retire)
	select {
	case err := <-waited:
		if err != nil || seqno != 2 {
			t.Fatalf("WaitSeqno across the replacement = %d, %v; want 2", seqno, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitSeqno hangs on the replaced World")
	}

	// A fence parked past the old head returns the successor's durable seqno.
	retire = make(chan struct{})
	engine = newReplacedRefCount(t, &replacedEngine{seqno: 5, retire: retire}, &replacedEngine{seqno: 2})
	go func() {
		var err error
		seqno, err = engine.SyncThrough(ctx, 6)
		waited <- err
	}()
	close(retire)
	select {
	case err := <-waited:
		if err != nil || seqno != 2 {
			t.Fatalf("SyncThrough across the replacement = %d, %v; want 2", seqno, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SyncThrough hangs on the replaced World")
	}

	// Watch the feed across the same replacement.
	retire = make(chan struct{})
	next := &replacedEngine{seqno: 2}
	engine = newReplacedRefCount(t, &replacedEngine{seqno: 5, retire: retire}, next)
	close(retire)
	type report struct {
		seqno   uint64
		unknown bool
	}
	var reports []report
	err := engine.WatchIndexedChanges(ctx, 0, nil, func(seqno uint64, changes *world.ChangeSet) error {
		reports = append(reports, report{seqno, changes.Unknown})
		return nil
	})
	if !errors.Is(err, errReplacedWatchEnded) {
		t.Fatalf("WatchIndexedChanges = %v, want the successor's end", err)
	}
	if want := []report{{5, true}, {2, true}}; !slices.Equal(reports, want) {
		t.Fatalf("reports = %v, want %v", reports, want)
	}
	if next.watchedAfter != 2 {
		t.Fatalf("successor watched after %d, want 2", next.watchedAfter)
	}
}

// newReplacedRefCount returns a RefCountEngine resolving old, then next.
func newReplacedRefCount(t *testing.T, old, next *replacedEngine) *world.RefCountEngine {
	engines := []world.Engine{old, next}
	resolved := 0
	engine := world.NewRefCountEngine(t.Context(), true, func(context.Context, func()) (*world.Engine, func(), error) {
		e := &engines[min(resolved, 1)]
		resolved++
		return e, func() {}, nil
	})
	t.Cleanup(engine.ClearContext)
	return engine
}

// errReplacedWatchEnded ends a successor's change feed in the test.
var errReplacedWatchEnded = errors.New("replaced engine watch ended")

// replacedEngine is an engine at a fixed seqno. With retire set, its waits
// and its feed park until retire closes, then report the retirement.
type replacedEngine struct {
	// Engine is nil: the test calls only the methods below.
	world.Engine
	// seqno is the engine's head.
	seqno uint64
	// retire retires the engine when closed, or is nil.
	retire <-chan struct{}
	// watchedAfter is the afterSeqno the feed was last opened with.
	watchedAfter uint64
}

// GetSeqno returns the head.
func (e *replacedEngine) GetSeqno(context.Context) (uint64, error) {
	return e.seqno, nil
}

// WaitSeqno returns at once at or below the head, and parks above it.
func (e *replacedEngine) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	if value <= e.seqno {
		return e.seqno, nil
	}
	return 0, e.park(ctx)
}

// SyncThrough returns the head as durable at or below it, and parks above it.
func (e *replacedEngine) SyncThrough(ctx context.Context, seqno uint64) (uint64, error) {
	return e.WaitSeqno(ctx, seqno)
}

// WatchIndexedChanges reports the head as an unknown change, then parks a
// retiring engine's feed, or ends the successor's.
func (e *replacedEngine) WatchIndexedChanges(ctx context.Context, afterSeqno uint64, _ *world.ChangeInterest, cb func(uint64, *world.ChangeSet) error) error {
	e.watchedAfter = afterSeqno
	if e.retire == nil {
		return errReplacedWatchEnded
	}
	if err := cb(e.seqno, world.NewUnknownChangeSet(world.UnknownReplacedWorld)); err != nil {
		return err
	}
	return e.park(ctx)
}

// park waits for the retirement, or for ctx on an engine that never retires.
func (e *replacedEngine) park(ctx context.Context) error {
	if e.retire == nil {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-e.retire:
		return world.ErrEngineRetired
	case <-ctx.Done():
		return ctx.Err()
	}
}

// _ is a type assertion
var (
	_ world.Engine               = (*seqnoCountingEngine)(nil)
	_ world.IndexedChangeWatcher = (*replacedEngine)(nil)
)
