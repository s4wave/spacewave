package block_store_writeback

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// putSpaced writes each body in order, a millisecond apart so the queue holds
// them in that write order, and returns their refs.
func putSpaced(t *testing.T, ctx context.Context, s *Store, bodies ...string) []*block.BlockRef {
	t.Helper()

	// Write each body, then wait for the clock to move past it.
	refs := make([]*block.BlockRef, 0, len(bodies))
	for _, body := range bodies {
		ref, _, err := s.PutBlock(ctx, []byte(body), leafOpts)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
		time.Sleep(time.Millisecond)
	}
	return refs
}

// watchHeldSteady records a failure when the status stops showing the held
// state after it first did, or when a failure text replaces it. It returns the
// failures once ctx ends.
func watchHeldSteady(ctx context.Context, s *Store) <-chan []string {
	out := make(chan []string, 1)
	go func() {
		var bad []string
		seen := false
		for {
			status, changed := s.GetStatus()
			switch {
			case status.Held != nil:
				seen = true
				if status.Err != nil {
					bad = append(bad, "held status carries a push error: "+status.Err.Error())
				}
			case seen && status.Pending > 0:
				bad = append(bad, "held state cleared while the block stays queued")
			}
			select {
			case <-ctx.Done():
				out <- bad
				return
			case <-changed:
			}
		}
	}()
	return out
}

// TestUploadCorruptHeadHealthySuccessors checks a queue whose oldest block
// fails its hash, ahead of two healthy blocks: both healthy blocks upload and
// clear their markers, the corrupt block uploads nothing and keeps its marker
// and local copy, and the held state shows once and does not flicker.
func TestUploadCorruptHeadHealthySuccessors(t *testing.T) {
	// Queue the corrupt block first, then two healthy blocks behind it.
	ctx := t.Context()
	env := newTestEnv(t)
	s := env.newStore(t, true)
	refs := putSpaced(t, ctx, s, "corrupt head", "healthy one", "healthy two")
	local := &corruptLocal{StoreOps: s.local}
	local.bad.Store(refs[0].GetHash())
	s.local = local
	written := time.Now()

	// Upload until only the corrupt block is pending, watching the status.
	remote := newInmemBlockStore()
	upCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	steady := watchHeldSteady(upCtx, s)
	done := make(chan error, 1)
	go func() { done <- s.Upload(upCtx, remote) }()
	waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil })

	// Both healthy blocks reached the remote and lost their markers.
	for _, ref := range refs[1:] {
		if found, err := remote.GetBlockExists(ctx, ref); err != nil || !found {
			t.Fatalf("healthy block %s on remote: found = %v, err = %v", ref.MarshalString(), found, err)
		}
		if env.isMarked(t, ref) {
			t.Fatalf("uploaded block %s kept its marker", ref.MarshalString())
		}
	}

	// The corrupt block never reached the remote and keeps its marker, local
	// copy and place at the head of the queue.
	if found, err := remote.GetBlockExists(ctx, refs[0]); err != nil || found {
		t.Fatalf("corrupt block on remote: found = %v, err = %v", found, err)
	}
	if !env.isMarked(t, refs[0]) {
		t.Fatal("corrupt block lost its marker")
	}
	if found, err := s.local.GetBlockExists(ctx, refs[0]); err != nil || !found {
		t.Fatalf("corrupt block local copy: found = %v, err = %v", found, err)
	}
	if uploaded, err := s.UploadedBefore(ctx, written.Add(time.Second)); err != nil || uploaded {
		t.Fatalf("uploaded before = %v, %v; want false while held", uploaded, err)
	}

	// The status names the held block and shows no push error.
	status, _ := s.GetStatus()
	if status.Held.Count != 1 || status.Err != nil || !errors.Is(status.Failure(), block.ErrBlockCorrupt) {
		t.Fatalf("held = %+v, err = %v, failure = %v", status.Held, status.Err, status.Failure())
	}

	// The upload kept running: the status never flickered.
	cancel()
	<-done
	if bad := <-steady; len(bad) != 0 {
		t.Fatalf("status flickered: %v", bad)
	}
}

// TestUploadCorruptRetryNeverStarvesHealthy checks the slow re-read of a block
// that stays corrupt: the upload reads it again on each recheck, a healthy
// block written after it uploads while it stays corrupt, and once it is repaired
// the next recheck uploads it and ends the held state.
func TestUploadCorruptRetryNeverStarvesHealthy(t *testing.T) {
	// Shorten the recheck, then queue a corrupt block and one healthy block.
	oldMin, oldMax := heldRecheckMin, heldRecheckMax
	heldRecheckMin, heldRecheckMax = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { heldRecheckMin, heldRecheckMax = oldMin, oldMax })
	ctx := t.Context()
	env := newTestEnv(t)
	s := env.newStore(t, true)
	refs := putSpaced(t, ctx, s, "stays corrupt", "healthy before")

	// Read the older block as corrupt.
	local := &corruptLocal{StoreOps: s.local}
	local.bad.Store(refs[0].GetHash())
	s.local = local

	// Upload until the corrupt block is held.
	remote := newInmemBlockStore()
	upCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Upload(upCtx, remote) }()
	waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil })

	// The recheck reads the block again, and it fails again.
	for local.reads.Load() < 3 {
		select {
		case <-upCtx.Done():
			t.Fatalf("the corrupt block was read %d times, want a recheck read each", local.reads.Load())
		case <-time.After(time.Millisecond):
		}
	}

	// A healthy block written behind it uploads while it stays corrupt.
	after := putSpaced(t, ctx, s, "healthy after")[0]
	waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil && !env.isMarked(t, after) })
	if found, err := remote.GetBlockExists(ctx, after); err != nil || !found {
		t.Fatalf("healthy block behind the corrupt one: found = %v, err = %v", found, err)
	}
	if found, err := remote.GetBlockExists(ctx, refs[0]); err != nil || found {
		t.Fatalf("corrupt block on remote: found = %v, err = %v", found, err)
	}

	// Repair the block: the next recheck uploads it and ends the held state.
	local.bad.Store(nil)
	waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 0 && st.Held == nil })
	if found, err := remote.GetBlockExists(ctx, refs[0]); err != nil || !found {
		t.Fatalf("repaired block on remote: found = %v, err = %v", found, err)
	}
	if env.isMarked(t, refs[0]) {
		t.Fatal("repaired block kept its marker")
	}
	if status, _ := s.GetStatus(); status.Failure() != nil {
		t.Fatalf("failure after repair: %v", status.Failure())
	}
	cancel()
	<-done
}

// sizedRemote is a remote that sets its batch limits.
type sizedRemote struct {
	block.StoreOps
	limits block.BatchLimits
}

// GetBatchLimits returns the limits the remote sets.
func (r sizedRemote) GetBatchLimits() block.BatchLimits { return r.limits }

// TestWaitFillIdleWhileHeldFillBatch checks that held blocks whose count or
// bytes reach the remote's batch limits do not make the upload read the queue
// again and again: waitFill sleeps until a write arrives, and a healthy block
// written then still uploads.
func TestWaitFillIdleWhileHeldFillBatch(t *testing.T) {
	cases := []struct {
		name   string
		limits block.BatchLimits
	}{
		{"blocks", block.BatchLimits{Blocks: 1, Bytes: 1 << 20, Workers: 2}},
		{"bytes", block.BatchLimits{Blocks: 100, Bytes: 1, Workers: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Queue one corrupt block that alone fills a batch, and hold it.
			ctx := t.Context()
			env := newTestEnv(t)
			s := env.newStore(t, true)
			refs := putSpaced(t, ctx, s, "corrupt fills the batch")
			local := &corruptLocal{StoreOps: s.local}
			local.bad.Store(refs[0].GetHash())
			s.local = local
			remote := sizedRemote{StoreOps: newInmemBlockStore(), limits: tc.limits}
			upCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Upload(upCtx, remote) }()
			waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil })

			// Read the queue as the upload does: the held block is skipped, so
			// no batch closes, and waitFill must sleep rather than return.
			limits := batchLimitsOf(remote)
			head, err := s.scanHead(upCtx, limits, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(head.entries) != 0 || len(head.ends) != 0 {
				t.Fatalf("head holds %d entries and %d batches, want the held block skipped", len(head.entries), len(head.ends))
			}
			idleCtx, idleCancel := context.WithTimeout(upCtx, 200*time.Millisecond)
			defer idleCancel()
			if err := s.waitFill(idleCtx, head, limits, time.Time{}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("waitFill returned %v with only held blocks queued, want it to sleep", err)
			}

			// A healthy block written now wakes the upload and uploads.
			healthy := putSpaced(t, ctx, s, "healthy wakes it")[0]
			waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil && !env.isMarked(t, healthy) })
			if found, err := remote.GetBlockExists(ctx, healthy); err != nil || !found {
				t.Fatalf("healthy block on remote: found = %v, err = %v", found, err)
			}
			cancel()
			<-done
		})
	}
}

// heldTimer returns whether the recheck timer is armed, its generation and
// the number of held entries.
func heldTimer(s *Store) (armed bool, gen uint64, held int) {
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		armed, gen, held = s.heldArmed && s.heldTimer != nil, s.heldTimerGen, len(s.held)
	})
	return armed, gen, held
}

// TestDisableStopsHeldRecheckTimer checks that disabling the store stops its
// recheck timer, that a callback of the stopped timer does nothing, and that
// enabling it again arms a new timer at the minimum delay.
func TestDisableStopsHeldRecheckTimer(t *testing.T) {
	// Hold a corrupt block with a recheck an hour away.
	oldMin, oldMax := heldRecheckMin, heldRecheckMax
	heldRecheckMin, heldRecheckMax = time.Hour, time.Hour
	t.Cleanup(func() { heldRecheckMin, heldRecheckMax = oldMin, oldMax })
	ctx := t.Context()
	env := newTestEnv(t)
	s := env.newStore(t, true)
	refs := putSpaced(t, ctx, s, "corrupt before disable")
	local := &corruptLocal{StoreOps: s.local}
	local.bad.Store(refs[0].GetHash())
	s.local = local
	remote := newInmemBlockStore()
	upCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Upload(upCtx, remote) }()
	waitCorruptStatus(t, upCtx, s, func(st Status) bool { return st.Pending == 1 && st.Held != nil })
	armed, oldGen, _ := heldTimer(s)
	if !armed {
		t.Fatal("recheck timer not armed while a block is held")
	}

	// Disable the store: the hold, the timer and its generation end.
	cancel()
	<-done
	if err := s.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	armed, gen, held := heldTimer(s)
	if armed || held != 0 || gen == oldGen {
		t.Fatalf("after disable: armed = %v, held = %d, generation %d -> %d", armed, held, oldGen, gen)
	}

	// A callback of the stopped timer neither wakes the upload nor counts a
	// recheck.
	s.recheckHeld(oldGen)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.heldGen != 0 {
			t.Errorf("stale recheck counted: heldGen = %d", s.heldGen)
		}
	})

	// Enable it again with a short recheck and hold another corrupt block: the
	// new timer arms at the minimum and reads the block again.
	heldRecheckMin, heldRecheckMax = 20*time.Millisecond, 20*time.Millisecond
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	again := putSpaced(t, ctx, s, "corrupt after enable")[0]
	local.bad.Store(again.GetHash())
	reads := local.reads.Load()
	upCtx2, cancel2 := context.WithTimeout(ctx, 20*time.Second)
	defer cancel2()
	go func() { done <- s.Upload(upCtx2, remote) }()
	waitCorruptStatus(t, upCtx2, s, func(st Status) bool { return st.Held != nil })
	for local.reads.Load() < reads+3 {
		select {
		case <-upCtx2.Done():
			t.Fatalf("recheck did not re-arm after enable: %d reads", local.reads.Load()-reads)
		case <-time.After(time.Millisecond):
		}
	}
	cancel2()
	<-done
}
