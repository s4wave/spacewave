package space_world

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/sirupsen/logrus"
)

// absentPeerOps serves no block: a foreground read reports the block
// unavailable at once, and a waiting read blocks until release closes, as a
// read of a block only an offline member holds does until the member connects.
type absentPeerOps struct {
	block.StoreOps
	// waiting receives the ref of each waiting read.
	waiting chan *block.BlockRef
	// release ends the waiting reads.
	release chan struct{}
}

// GetBlock reports the block unavailable, or waits under a waiting read.
func (s *absentPeerOps) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Report a foreground read unavailable at once.
	if !block.IsWaitingRead(ctx) {
		return nil, false, &block.UnavailableError{Ref: ref, Unanswered: []string{"offline-member"}}
	}

	// Hold a waiting read until the member connects.
	s.waiting <- ref
	select {
	case <-s.release:
		return nil, false, nil
	case <-ctx.Done():
		return nil, false, context.Cause(ctx)
	}
}

// TestWriteAtReplayGapReturnsAtOnce checks that replay stopped at a block an
// offline member holds refuses a World write at once, while a background
// waiting read of that block wakes the driver when the read returns, and that
// a second stop at the same block falls back to the driver's backoff.
func TestWriteAtReplayGapReturnsAtOnce(t *testing.T) {
	// Open an adapter whose SharedObject store serves no block.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ops := &absentPeerOps{waiting: make(chan *block.BlockRef, 1), release: make(chan struct{})}
	a := &Adapter{
		le:          logrus.NewEntry(logrus.New()),
		so:          &bucketObject{store: &bucketStore{StoreOps: ops}},
		replayState: newReplayOpening(),
		runCtx:      ctx,
	}
	defer a.endGapFetch()

	// Replay's read of the operation's block reports it unavailable at once.
	ref := testGapRef(t)
	_, _, rerr := a.so.GetBlockStore().GetBlock(ctx, ref)
	if !block.UnavailableRef(rerr).EqualsRef(ref) {
		t.Fatalf("replay read = %v; want unavailable %s", rerr, ref.MarshalString())
	}

	// The gap wait carries a Wake and fetches the block with a waiting read.
	wait := a.waitForGap(rerr)
	if wait.Wake == nil || wait.Wait.GetGap() == nil || !errors.Is(wait, block.ErrUnavailable) {
		t.Fatalf("gap wait = %+v; want a gap with a Wake", wait)
	}
	select {
	case got := <-ops.waiting:
		if !got.EqualsRef(ref) {
			t.Fatalf("waiting read of %s; want %s", got.MarshalString(), ref.MarshalString())
		}
	case <-ctx.Done():
		t.Fatal("replay started no waiting read of its stop block")
	}

	// A write while replay waits at the gap returns at once.
	a.ObserveReplay(&sobject.SOReplayState{State: &sobject.SOReplayState_Waiting{Waiting: wait.Wait}})
	werr := a.gateWrite(ctx, nil)
	var writeWait *sobject.WriteWait
	if !errors.As(werr, &writeWait) || writeWait.Wait.GetGap() == nil || ctx.Err() != nil {
		t.Fatalf("write at a replay gap = %v; want a gap write wait at once", werr)
	}

	// The Wake stays open until the waiting read returns.
	select {
	case <-wait.Wake:
		t.Fatal("the gap wait woke before the block's read returned")
	default:
	}
	if again := a.waitForGap(rerr); again.Wake != wait.Wake {
		t.Fatal("a second stop at the block started another fetch")
	}
	close(ops.release)
	select {
	case <-wait.Wake:
	case <-ctx.Done():
		t.Fatal("the gap wait never woke after the block's read returned")
	}

	// Another stop at the same block after its fetch returned backs off, and
	// a gap that names no block always does.
	if again := a.waitForGap(rerr); again.Wake != nil {
		t.Fatal("a stop after the fetch returned did not back off")
	}
	if plain := a.waitForGap(block.ErrUnavailable); plain.Wake != nil || a.gapFetch != nil {
		t.Fatal("a gap with no block started a fetch")
	}
}

// testGapRef returns a block ref for the gap tests.
func testGapRef(t *testing.T) *block.BlockRef {
	// Build the ref of a fixed block body.
	t.Helper()
	ref, err := block.BuildBlockRef([]byte("replay stop block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
