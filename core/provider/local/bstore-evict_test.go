package provider_local

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
)

// evictTestBackend fails the first remote confirmation, then delegates.
type evictTestBackend struct {
	backendStore
	// failed records whether the one transient failure has been returned.
	failed bool
}

// GetBlockExistsBatch returns a sentinel failure before confirming any block.
func (b *evictTestBackend) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Fail before any local value can be dropped.
	if !b.failed {
		b.failed = true
		return nil, block.ErrUnavailable
	}

	// Confirm only the actual backend's blocks on subsequent attempts.
	return b.backendStore.GetBlockExistsBatch(ctx, refs)
}

// TestEvictionRetriesTransientBackend uses the production routine backoff to
// retry a backend error without a restart and logs only the successful work.
func TestEvictionRetriesTransientBackend(t *testing.T) {
	// Upload through the real test backend and fail its first eviction probe.
	f := newFallbackTest(t)
	if _, _, err := f.wb.PutBlock(f.ctx, []byte("retry the backend probe"), &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}
	f.upload()
	f.p.remote = new(atomic.Pointer[openBackend])
	f.p.remote.Store(&openBackend{store: &evictTestBackend{backendStore: f.packs}})
	f.p.evictGate = new(csync.Mutex)
	f.wb.SetPolicy(block_store_writeback.Policy{ResidentHigh: 1})
	logger, hook := logrustest.NewNullLogger()
	le := logrus.NewEntry(logger).WithFields(logrus.Fields{
		"bstore-id": "test-store", "account-id": "test-account", "routine": "storage-evict",
	})
	exits := make(chan error, 2)
	rc := routine.NewRoutineContainer(routine.WithRetry(providerBackoff), routine.WithExitCb(func(err error) { exits <- err }))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer rc.ClearContext()
	rc.SetRoutine(func(ctx context.Context) error { return f.p.runEviction(ctx, le) })
	rc.SetContext(ctx, true)

	// The first pass returns the exact backend error, and its successor
	// drains the preserved queue through the routine's existing retry path.
	select {
	case err := <-exits:
		if !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("first pass error = %v, want unavailable", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first pass never returned")
	}
	deadline := time.After(10 * time.Second)
	for {
		status, changed := f.wb.GetStatus()
		if status.EvictableBytes == 0 {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("transient backend error was not retried")
		}
	}

	// Join the routine to flush the successful pass before its minute ends.
	cancel()
	select {
	case err := <-exits:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("routine exit = %v, want canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("eviction routine never stopped")
	}
	// Each run of the routine says its first pass starts, and only the pass
	// that evicted logs counts.
	var entries []*logrus.Entry
	starts := 0
	for _, entry := range hook.AllEntries() {
		if entry.Message == "eviction pass starting" {
			if entry.Data["cause"] != "start" {
				t.Fatalf("pass start = %+v, want cause start", entry.Data)
			}
			starts++
			continue
		}
		entries = append(entries, entry)
	}
	if starts != 2 {
		t.Fatalf("logged %d pass starts, want 2", starts)
	}
	if len(entries) != 1 {
		t.Fatalf("logged %d summaries, want 1", len(entries))
	}
	for _, entry := range entries {
		if entry.Data["refused"] != 0 || entry.Data["requeued"] != 0 {
			t.Fatalf("pass counters = %v", entry.Data)
		}
		if entry.Message != "eviction pass" || len(entry.Data) != len(le.Data)+4 {
			t.Fatalf("pass log adds fields or text beyond counters: %+v", entry)
		}
		for key, value := range le.Data {
			if entry.Data[key] != value {
				t.Fatalf("pass log changed inherited field %s: %v", key, entry.Data)
			}
		}
		if _, ok := entry.Data["evicted"].(int); !ok {
			t.Fatalf("pass eviction count = %v", entry.Data)
		}
		if _, ok := entry.Data["evicted-bytes"].(int64); !ok {
			t.Fatalf("pass byte count = %v", entry.Data)
		}
	}
	if entries[0].Data["evicted"] != 1 {
		t.Fatalf("successful pass counters = %v", entries[0].Data)
	}
}

// TestEvictionPassLogIntervals checks silence for zero passes, minute totals,
// and the final partial interval through the real provider routine.
func TestEvictionPassLogIntervals(t *testing.T) {
	for _, name := range []string{"zero", "accumulate"} {
		t.Run(name, func(t *testing.T) {
			// The Store watches process-wide policy outside synthetic time. Its
			// worker must not become an external-channel waiter inside the bubble.
			ownerCtx, stopOwner := context.WithCancel(t.Context())
			defer stopOwner()
			local := newLeafStore()
			wb, err := block_store_writeback.NewStore(ownerCtx, local, local, store_kvtx_inmem.NewStore(), "test/log", true)
			if err != nil {
				t.Fatal(err)
			}

			// Keep eviction timers, work and cancellation inside synthetic time.
			synctest.Test(t, func(t *testing.T) {
				// Open a placement over in-memory stores without external services.
				zero := name == "zero"
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				remote := newLeafStore()
				p := &placementState{wb: wb, evictGate: new(csync.Mutex), remote: new(atomic.Pointer[openBackend])}
				if !zero {
					p.remote.Store(&openBackend{store: openedBackend{StoreOps: remote}})
				}
				wb.SetPolicy(block_store_writeback.Policy{ResidentHigh: 1})
				logger, hook := logrustest.NewNullLogger()
				// Count the minute summaries, not the pass start lines.
				summaries := func() []*logrus.Entry {
					var out []*logrus.Entry
					for _, entry := range hook.AllEntries() {
						if entry.Message == "eviction pass" {
							out = append(out, entry)
						}
					}
					return out
				}
				done := make(chan error, 1)
				go func() { done <- p.runEviction(ctx, logrus.NewEntry(logger)) }()

				// Fill actual eviction entries and let every runnable pass finish.
				fill := func(data string) {
					// Confirm the remote copy before making it resident locally.
					ref, _, err := remote.PutBlock(ctx, []byte(data), &block.PutOpts{RefsKnown: true})
					if err != nil {
						t.Fatal(err)
					}
					wb.Refill(ref, &block.StoredBlock{Data: []byte(data), RefsSource: block.RefsAsserted})
					synctest.Wait()
				}
				fill("first")
				if entries := summaries(); len(entries) != 0 {
					t.Fatalf("logged before the interval ended: %+v", entries)
				}

				// An unopened backend returns zero even across repeated shortfalls.
				if zero {
					time.Sleep(2 * evictShortWait)
					synctest.Wait()
					if status, _ := wb.GetStatus(); status.EvictableBytes != 5 {
						t.Fatalf("zero pass changed eviction bytes: %+v", status)
					}
				} else {
					// A second completed pass joins the first minute's totals.
					time.Sleep(evictLogInterval / 2)
					fill("second")
					if entries := summaries(); len(entries) != 0 {
						t.Fatalf("logged before the interval ended: %+v", entries)
					}

					// Hold the next pass across the first interval's deadline.
					release, err := p.evictGate.Lock(ctx)
					if err != nil {
						t.Fatal(err)
					}
					fill("third")
					time.Sleep(evictLogInterval / 2)
					synctest.Wait()
					entries := summaries()
					if len(entries) != 1 || entries[0].Data["evicted"] != 2 || entries[0].Data["evicted-bytes"] != int64(11) {
						t.Fatalf("first minute totals = %+v", entries)
					}

					// Complete the blocked pass.
					// Cancellation must flush its interval.
					release()
					synctest.Wait()
					if entries := summaries(); len(entries) != 1 {
						t.Fatalf("new interval logged early: %+v", entries)
					}
				}

				// Join the routine and check that shutdown flushes only real work.
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("routine exit = %v, want canceled", err)
				}
				entries := summaries()
				if zero {
					if len(entries) != 0 {
						t.Fatalf("zero passes logged: %+v", entries)
					}
				} else if len(entries) != 2 || entries[1].Data["evicted"] != 1 || entries[1].Data["evicted-bytes"] != int64(5) {
					t.Fatalf("shutdown totals = %+v", entries)
				}
			})
		})
	}
}

// evictWakeTest runs the eviction loop in synthetic time over a store at its
// budget's high mark, with a remote that denies chosen blocks and counts how
// often each pass asks.
type evictWakeTest struct {
	block.StoreOps
	// wb is the store under test.
	wb *block_store_writeback.Store
	// mtx guards denied and asks, which the loop and the test share.
	mtx sync.Mutex
	// denied holds the blocks the remote does not report holding.
	denied map[string]bool
	// asks counts the existence checks, one per pass over a short queue.
	asks int
}

// GetBlockExistsBatch counts the check and answers from the remote, less the
// denied blocks.
func (e *evictWakeTest) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Deny the chosen blocks whatever the remote holds.
	held, err := e.StoreOps.GetBlockExistsBatch(ctx, refs)
	e.mtx.Lock()
	defer e.mtx.Unlock()
	e.asks++
	for i, ref := range refs {
		if err == nil && e.denied[ref.MarshalString()] {
			held[i] = false
		}
	}
	return held, err
}

// fill makes an uploaded block of size bytes resident and lets the loop settle.
func (e *evictWakeTest) fill(t *testing.T, name string, size int, denied bool) {
	// Store the remote copy, then queue the local one for eviction.
	t.Helper()
	data := make([]byte, size)
	copy(data, name)
	ref, _, err := e.PutBlock(t.Context(), data, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	e.mtx.Lock()
	e.denied[ref.MarshalString()] = denied
	e.mtx.Unlock()
	e.wb.Refill(ref, &block.StoredBlock{Data: data, RefsSource: block.RefsAsserted})
	synctest.Wait()
}

// check fails unless want evictable bytes are left after asks checks.
func (e *evictWakeTest) check(t *testing.T, when string, want int64, asks int) {
	t.Helper()
	status, _ := e.wb.GetStatus()
	e.mtx.Lock()
	defer e.mtx.Unlock()
	if status.EvictableBytes != want || e.asks != asks {
		t.Fatalf("%s: %d evictable bytes after %d checks, want %d after %d", when, status.EvictableBytes, e.asks, want, asks)
	}
}

// runEvictWakeTest runs fn beside the eviction loop with refusal retry on.
func runEvictWakeTest(t *testing.T, fn func(t *testing.T, e *evictWakeTest)) {
	// Open the store outside synthetic time, since its worker waits on the
	// process-wide switches.
	block_store_writeback.SetEvictRefusedRetry(true)
	t.Cleanup(func() { block_store_writeback.SetEvictRefusedRetry(false) })
	local := newLeafStore()
	wb, err := block_store_writeback.NewStore(t.Context(), local, local, store_kvtx_inmem.NewStore(), "test/wake", true)
	if err != nil {
		t.Fatal(err)
	}

	// Run the loop past its budget until fn returns.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		e := &evictWakeTest{StoreOps: newLeafStore(), wb: wb, denied: make(map[string]bool)}
		p := &placementState{wb: wb, evictGate: new(csync.Mutex), remote: new(atomic.Pointer[openBackend])}
		p.remote.Store(&openBackend{store: openedBackend{StoreOps: e}})
		wb.SetPolicy(block_store_writeback.Policy{ResidentHigh: 1})
		done := make(chan error, 1)
		go func() { done <- p.runEviction(ctx, logrus.NewEntry(logrus.New())) }()
		defer func() {
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("routine exit = %v, want canceled", err)
			}
		}()
		fn(t, e)
	})
}

// TestEvictionContinuesPastRefusedBlock checks that one small block the remote
// never confirms does not make eviction wait evictShortWait between uploads.
func TestEvictionContinuesPastRefusedBlock(t *testing.T) {
	runEvictWakeTest(t, func(t *testing.T, e *evictWakeTest) {
		// The refused block leaves the first pass short.
		e.fill(t, "refused", 10, true)
		e.check(t, "refused block", 10, 1)

		// Every larger upload after it is evicted without time passing.
		for i := range 5 {
			e.fill(t, fmt.Sprintf("uploaded-%d", i), 100, false)
			e.check(t, "upload past a refused block", 10, 2+i)
		}
	})
}

// TestEvictionBoundsRefusedRechecks checks that a large refused backlog is
// asked about again only once as many new bytes arrive or evictShortWait
// passes, never at each upload, and goes once the remote confirms it.
func TestEvictionBoundsRefusedRechecks(t *testing.T) {
	runEvictWakeTest(t, func(t *testing.T, e *evictWakeTest) {
		// Uploads smaller than the backlog wait beside it.
		e.fill(t, "backlog", 1000, true)
		e.check(t, "refused backlog", 1000, 1)
		for i := range 9 {
			e.fill(t, fmt.Sprintf("small-%d", i), 100, false)
		}
		e.check(t, "uploads short of the backlog", 1900, 1)

		// The upload that matches the backlog starts one pass for them all.
		e.fill(t, "small-9", 100, false)
		e.check(t, "uploads matching the backlog", 1000, 2)

		// An idle store asks once per wait.
		time.Sleep(6*evictShortWait + time.Second)
		synctest.Wait()
		e.check(t, "an idle hour", 1000, 8)

		// The backlog goes at the next wait once the remote confirms it.
		e.mtx.Lock()
		clear(e.denied)
		e.mtx.Unlock()
		time.Sleep(evictShortWait)
		synctest.Wait()
		e.check(t, "confirmed backlog", 0, 9)
		time.Sleep(6 * evictShortWait)
		synctest.Wait()
		e.check(t, "empty queue", 0, 9)
	})
}

// TestEvictionPassLogCounts preserves every counter when multiple passes join
// an interval, suppresses empty intervals, and flushes a partial result on stop.
func TestEvictionPassLogCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start the same worker the provider joins on exit.
		logger, hook := logrustest.NewNullLogger()
		passes := make(chan block_store_writeback.EvictResult)
		done := make(chan struct{})
		go func() {
			defer close(done)
			logEvictionPasses(logrus.NewEntry(logger), passes)
		}()

		// Empty results leave the worker idle even after a minute.
		passes <- block_store_writeback.EvictResult{}
		time.Sleep(evictLogInterval)
		synctest.Wait()
		if entries := hook.AllEntries(); len(entries) != 0 {
			t.Fatalf("empty interval logged: %+v", entries)
		}

		// Add all four counts from several passes in the first active minute.
		passes <- block_store_writeback.EvictResult{Evicted: 1, EvictedBytes: 7, Requeued: 2, Refused: 3}
		time.Sleep(evictLogInterval / 2)
		passes <- block_store_writeback.EvictResult{Evicted: 4, EvictedBytes: 11, Requeued: 5, Refused: 6}
		time.Sleep(evictLogInterval / 2)
		synctest.Wait()
		entries := hook.AllEntries()
		want := logrus.Fields{"evicted": 5, "evicted-bytes": int64(18), "requeued": 7, "refused": 9}
		if len(entries) != 1 {
			t.Fatalf("logged %d intervals, want 1", len(entries))
		}
		for key, value := range want {
			if entries[0].Data[key] != value {
				t.Fatalf("interval counts = %v, want %v", entries[0].Data, want)
			}
		}

		// Closing the producer flushes a nonempty partial interval exactly once.
		passes <- block_store_writeback.EvictResult{Refused: 1}
		close(passes)
		<-done
		entries = hook.AllEntries()
		if len(entries) != 2 || entries[1].Data["refused"] != 1 {
			t.Fatalf("partial interval = %+v", entries)
		}
	})
}

// TestReadSetKeepsRecentReads checks that eviction keeps a read block across
// passes until two generations of readKeepAge have turned.
func TestReadSetKeepsRecentReads(t *testing.T) {
	// Record a read.
	ctx := t.Context()
	now := time.Now()
	r := readSet{clock: func() time.Time { return now }}
	r.enabled.Store(true)
	read, other := hash.NewHash(hash.HashType_HashType_SHA256, []byte("read")), hash.NewHash(hash.HashType_HashType_SHA256, []byte("other"))
	r.add(read)

	// Passes in quick succession keep it.
	take := func() func(*hash.Hash) bool {
		keep, err := r.take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return keep
	}
	for range 3 {
		if keep := take(); !keep(read) || keep(other) {
			t.Fatal("pass did not keep exactly the read block")
		}
	}

	// One turn keeps it in the previous generation, the second drops it.
	now = now.Add(readKeepAge)
	if !take()(read) {
		t.Fatal("first turn dropped the read block")
	}
	now = now.Add(readKeepAge)
	if take()(read) {
		t.Fatal("second turn kept the read block")
	}

	// A generation idle for two ages drops both at once.
	r.add(read)
	take()
	now = now.Add(2 * readKeepAge)
	if take()(read) {
		t.Fatal("pass after two idle ages kept the read block")
	}

	// A block read a second before a pass that follows a two-age gap stays
	// kept for readKeepAge after the read: the generation is old, the read
	// is not.
	now = now.Add(2*readKeepAge - time.Second)
	r.add(other)
	now = now.Add(time.Second)
	if !take()(other) {
		t.Fatal("pass after a two-age gap dropped a block read a second before")
	}
	now = now.Add(readKeepAge - 2*time.Second)
	if !take()(other) {
		t.Fatal("block read within readKeepAge was dropped")
	}

	// A block read again a second before such a pass stays kept too, though
	// its key was recorded two ages before.
	now = now.Add(2 * readKeepAge)
	take()
	r.add(read)
	now = now.Add(2*readKeepAge - time.Second)
	r.add(read)
	now = now.Add(time.Second)
	if !take()(read) {
		t.Fatal("pass after a two-age gap dropped a block read again a second before")
	}
}

// TestReadSetTurnsUnderBudget checks that the save ticks turn the generations
// while the store stays under its budget and no pass runs, so a full
// generation does not keep a later read from being recorded: a block read
// minutes before the first pass after two turns stays on the disk.
func TestReadSetTurnsUnderBudget(t *testing.T) {
	// Fill a set that holds one key.
	ctx := t.Context()
	now := time.Now()
	r := &readSet{clock: func() time.Time { return now }, max: 1}
	r.enabled.Store(true)
	old, fresh := hash.NewHash(hash.HashType_HashType_SHA256, []byte("old")), hash.NewHash(hash.HashType_HashType_SHA256, []byte("fresh"))
	r.add(old)

	// Tick for two and a half ages with no pass, reading a new block five
	// minutes before the end.
	for i := range 150 {
		now = now.Add(time.Minute)
		if i == 145 {
			r.add(fresh)
		}
		if err := r.turn(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// The first pass keeps the new block and drops the one read two turns
	// ago.
	keep, err := r.take(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !keep(fresh) {
		t.Fatal("pass under budget past two turns dropped a block read five minutes before")
	}
	if keep(old) {
		t.Fatal("pass kept a block read two turns before")
	}
}

// TestReadSetKeepsReadsAcrossRestart checks that the saved reads keep their
// blocks after a restart, through one turn, and that the second turn drops
// them from the store too.
func TestReadSetKeepsReadsAcrossRestart(t *testing.T) {
	// Open a writeback store to save the reads to.
	ctx := t.Context()
	local := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
	wb, err := block_store_writeback.NewStore(ctx, local, local, store_kvtx_inmem.NewStore(), "test/markers", true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	restart := func() *readSet {
		r := &readSet{clock: func() time.Time { return now }}
		r.enabled.Store(true)
		if err := r.load(ctx, wb); err != nil {
			t.Fatal(err)
		}
		return r
	}
	take := func(r *readSet) func(*hash.Hash) bool {
		keep, err := r.take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return keep
	}

	// A read saved before a restart keeps its block after it.
	read, later, other := hash.NewHash(hash.HashType_HashType_SHA256, []byte("read")), hash.NewHash(hash.HashType_HashType_SHA256, []byte("later")), hash.NewHash(hash.HashType_HashType_SHA256, []byte("other"))
	r := restart()
	r.add(read)
	if err := r.save(ctx); err != nil {
		t.Fatal(err)
	}
	r = restart()
	if keep := take(r); !keep(read) || keep(other) {
		t.Fatal("restart did not keep exactly the saved read")
	}

	// After one turn and a restart, the previous generation still keeps it,
	// and a read since the turn is kept too.
	now = now.Add(readKeepAge)
	take(r)
	r.add(later)
	if err := r.save(ctx); err != nil {
		t.Fatal(err)
	}
	r = restart()
	if keep := take(r); !keep(read) || !keep(later) {
		t.Fatal("restart after a turn dropped a saved read")
	}

	// The second turn drops the first read, and the store forgets it.
	now = now.Add(readKeepAge)
	if keep := take(r); keep(read) || !keep(later) {
		t.Fatal("second turn did not drop only the first read")
	}
	r = restart()
	if keep := take(r); keep(read) || !keep(later) {
		t.Fatal("store kept the dropped generation")
	}

	// A load beside serving keeps a read recorded while it runs, and a pass
	// waits for it rather than evicting on a partial set.
	gate := &gatedReads{readStore: wb, release: make(chan struct{})}
	r = &readSet{clock: func() time.Time { return now }}
	r.enabled.Store(true)
	r.startLoad(ctx, gate, func(err error) { t.Error(err) })
	defer r.stopLoad()
	r.add(other)
	taken := make(chan func(*hash.Hash) bool, 1)
	go func() {
		keep, err := r.take(ctx)
		if err != nil {
			t.Error(err)
		}
		taken <- keep
	}()
	select {
	case <-taken:
		t.Fatal("pass ran before the saved reads loaded")
	case <-time.After(50 * time.Millisecond):
	}
	close(gate.release)
	if keep := <-taken; keep(read) || !keep(later) || !keep(other) {
		t.Fatal("background load did not keep the saved and new reads")
	}

	// A read recorded while a generation saved three ages ago loads is kept
	// by the first pass after the load.
	recent := hash.NewHash(hash.HashType_HashType_SHA256, []byte("recent"))
	now = now.Add(3 * readKeepAge)
	gate = &gatedReads{readStore: wb, release: make(chan struct{})}
	r = &readSet{clock: func() time.Time { return now }}
	r.enabled.Store(true)
	r.startLoad(ctx, gate, func(err error) { t.Error(err) })
	defer r.stopLoad()
	r.add(recent)
	close(gate.release)
	if keep := take(r); !keep(recent) {
		t.Fatal("first pass after loading an old generation dropped a new read")
	}

	// A save that fails at a turn keeps the ended generation's unsaved reads
	// for the next save, so a restart after it still keeps their blocks.
	ended := hash.NewHash(hash.HashType_HashType_SHA256, []byte("ended"))
	now = now.Add(3 * readKeepAge)
	failing := &failingReads{readStore: wb}
	r = &readSet{clock: func() time.Time { return now }, store: failing}
	r.enabled.Store(true)
	r.add(ended)
	now = now.Add(readKeepAge)
	failing.fail.Store(1)
	if err := r.turn(ctx); err == nil {
		t.Fatal("turn saved through a failing store")
	}
	if err := r.turn(ctx); err != nil {
		t.Fatal(err)
	}
	r = restart()
	if keep := take(r); !keep(ended) {
		t.Fatal("restart after a failed save at a turn dropped the ended generation's read")
	}

	// The set reads wall time alone, the time the store orders generations
	// by, so a monotonic reading cannot turn it after a wall clock step back.
	if now := (&readSet{}).now(); now != now.Round(0) {
		t.Fatal("the read set's clock carries a monotonic reading")
	}

	// A wall clock step back delays the turn until the clock is readKeepAge
	// past the current start again, and the turn then keeps the generation
	// it ends across a restart.
	back := hash.NewHash(hash.HashType_HashType_SHA256, []byte("back"))
	start := now
	now = now.Add(-2 * readKeepAge)
	r = restart()
	r.add(back)
	if keep := take(r); !keep(ended) || !keep(back) {
		t.Fatal("a wall clock step back turned the read set")
	}
	now = start
	take(r)
	r = restart()
	if keep := take(r); !keep(ended) || !keep(back) {
		t.Fatal("the turn after a wall clock step back dropped a saved read")
	}
}

// failingReads fails the next fail saves with a busy database, and signals
// saved after each save that goes through.
type failingReads struct {
	readStore
	// fail counts the saves left to fail.
	fail atomic.Int32
	// saved receives after a save goes through, nil to skip.
	saved chan struct{}
}

// SaveReads fails while fail is positive, then saves and signals saved.
func (f *failingReads) SaveReads(ctx context.Context, generation time.Time, keys []byte) error {
	// Fail with a busy database while failures are left.
	if f.fail.Add(-1) >= 0 {
		return errors.New("database is locked")
	}

	// Save, then signal without blocking.
	if err := f.readStore.SaveReads(ctx, generation, keys); err != nil {
		return err
	}
	if f.saved != nil {
		select {
		case f.saved <- struct{}{}:
		default:
		}
	}
	return nil
}

// gatedReads holds LoadReads until release closes.
type gatedReads struct {
	readStore
	// release lets LoadReads through.
	release chan struct{}
}

// LoadReads waits for release, then loads.
func (g *gatedReads) LoadReads(ctx context.Context) ([]block_store_writeback.ReadChunk, error) {
	<-g.release
	return g.readStore.LoadReads(ctx)
}

// TestEvictionKeepsCacheHits checks that a block served from a decoded-block
// cache is kept for readKeepAge on the hit set's own clock, without changing
// what the read set keeps: a hit never starts or turns its generations.
func TestEvictionKeepsCacheHits(t *testing.T) {
	// Start a read set and a hit set on one clock.
	ctx := t.Context()
	now := time.Now()
	clock := func() time.Time { return now }
	r := &readSet{clock: clock}
	r.enabled.Store(true)
	hits := &hitSet{clock: clock}
	newRef := func(name string) *block.BlockRef {
		return block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, []byte(name)))
	}
	take := func() func(*hash.Hash) bool {
		keep, err := r.take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return func(h *hash.Hash) bool { return keep(h) || hits.has(h) }
	}

	// A hit leaves the read set's clock alone: a block read from the store
	// 59 minutes after the hit is still kept by the pass an hour after that,
	// as it was without hits.
	cached, unread, stored := newRef("cached"), newRef("unread"), newRef("stored")
	hitAt := now
	hits.add(cached.GetHash())
	if !r.turned.IsZero() {
		t.Fatal("a cache hit started the read set's generation")
	}
	now = now.Add(59 * time.Minute)
	r.add(stored.GetHash())
	now = now.Add(61 * time.Minute)
	if keep := take(); !keep(stored.GetHash()) || keep(unread.GetHash()) {
		t.Fatal("pass did not keep the stored block alone")
	}

	// The hit is kept for at least readKeepAge on its own clock, and dropped
	// two generations later. A block never hit is not kept.
	now = hitAt.Add(readKeepAge)
	if !hits.has(cached.GetHash()) || hits.has(unread.GetHash()) {
		t.Fatal("hit set dropped the hit within readKeepAge or kept an unread block")
	}
	now = hitAt.Add(2 * readKeepAge)
	if hits.has(cached.GetHash()) {
		t.Fatal("hit set kept the hit past two generations")
	}
}

// TestEvictionTickTurnsReads checks that the eviction routine turns and saves
// the read set on its save tick while the store is under its budget and no
// pass runs, and that a busy database on a tick only moves the save to the
// next tick.
func TestEvictionTickTurnsReads(t *testing.T) {
	// Record a read on a fast-ticking set whose first save meets a busy
	// database.
	f := newFallbackTest(t)
	f.p.policyWake = make(chan struct{}, 1)
	start := time.Now()
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	store := &failingReads{readStore: f.wb, saved: make(chan struct{}, 1)}
	store.fail.Store(1)
	f.p.reads.clock = func() time.Time { return time.Unix(0, clock.Load()) }
	f.p.reads.saveEvery = time.Millisecond
	f.p.reads.store = store
	f.p.reads.enabled.Store(true)
	read := hash.NewHash(hash.HashType_HashType_SHA256, []byte("read"))
	f.p.reads.add(read)

	// Age the generation past readKeepAge and run the routine with no pass.
	clock.Store(start.Add(readKeepAge).UnixNano())
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.p.runEviction(ctx, logrus.NewEntry(logrus.New())) }()

	// The ticks save the read to its ended generation after the busy save.
	select {
	case <-store.saved:
	case err := <-done:
		t.Fatalf("eviction routine ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("ticks did not save the read")
	}
	cancel()
	<-done
	chunks, err := f.wb.LoadReads(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := newReadKey(read)
	if len(chunks) != 1 || !chunks[0].Generation.Equal(start) || string(chunks[0].Keys) != string(key[:]) {
		t.Fatalf("saved chunks = %v, want the read in the generation started at the read", chunks)
	}

	// The ticks turned the generation the read started.
	f.p.reads.mtx.Lock()
	prevTurned := f.p.reads.prevTurned
	f.p.reads.mtx.Unlock()
	if !prevTurned.Equal(start) {
		t.Fatalf("previous generation started at %v, want the turned one at %v", prevTurned, start)
	}
}

// TestEvictionResumesToLowMark checks that a pass the high mark started, cut
// short with the resident bytes back at the high mark, is carried on to the
// low mark by the next run of the eviction loop, as the routine's restart
// runs it, though the resident bytes no longer exceed the high mark: on be-7 a
// pass that ended 4.6 GB into its target at 01:14:33Z waited for the high mark
// to be crossed again.
func TestEvictionResumesToLowMark(t *testing.T) {
	// Batch ten blocks at a time, so a pass can stop after one batch.
	block_store_writeback.SetEvictBatch(block_store_writeback.EvictBatch{MinBlocks: 10, MaxBlocks: 10})
	t.Cleanup(func() { block_store_writeback.SetEvictBatch(block_store_writeback.EvictBatch{}) })

	// Write and upload 100 blocks of 1 KiB to the packs.
	f := newFallbackTest(t)
	const total, size = 100, 1 << 10
	for i := range total {
		data := make([]byte, size)
		copy(data, fmt.Appendf(nil, "block-%05d", i))
		if _, _, err := f.wb.PutBlock(f.ctx, data, &block.PutOpts{RefsKnown: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.upload()

	// Open the packs as the backend, and refuse the pass's second batch once.
	f.p.remote = &atomic.Pointer[openBackend]{}
	f.p.remote.Store(&openBackend{backend: f.p.backend.Load(), store: f.packs})
	f.p.evictGate, f.p.policyWake = &csync.Mutex{}, make(chan struct{}, 1)
	f.p.evictAdmit = &atomic.Pointer[block_store_writeback.EvictAdmit]{}
	stop := errors.New("paused")
	var batches atomic.Int32
	admit := block_store_writeback.EvictAdmit(func(context.Context, int64) error {
		if batches.Add(1) == 2 {
			return stop
		}
		return nil
	})
	f.p.evictAdmit.Store(&admit)

	// Put the store past a high mark of 90 blocks, to a low mark of 20.
	const high, low = 90 * size, 20 * size
	resident := func() int64 {
		status, _ := f.wb.GetStatus()
		return status.ResidentBytes()
	}
	if got := resident(); got != total*size {
		t.Fatalf("resident = %d before eviction, want %d", got, total*size)
	}
	f.wb.SetPolicy(block_store_writeback.Policy{ResidentHigh: high, ResidentLow: low})

	// The first run drops one batch, back to the high mark, and ends on the
	// refused batch.
	le := logrus.NewEntry(logrus.New())
	if err := f.p.runEviction(f.ctx, le); !errors.Is(err, stop) {
		t.Fatalf("first run = %v, want the refused batch", err)
	}
	if got := resident(); got != high {
		t.Fatalf("resident = %d after the cut-short pass, want the high mark %d", got, high)
	}

	// The next run carries the pass on to the low mark.
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	go func() { done <- f.p.runEviction(ctx, le) }()
	deadline := time.After(5 * time.Second)
	for {
		status, changed := f.wb.GetStatus()
		if status.ResidentBytes() <= low {
			break
		}
		select {
		case <-changed:
		case err := <-done:
			t.Fatalf("eviction loop ended: %v", err)
		case <-deadline:
			cancel()
			t.Fatalf("resident = %d, want the loop to evict to the low mark %d", status.ResidentBytes(), low)
		}
	}
	cancel()
	<-done
	if got := resident(); got != low {
		t.Fatalf("resident = %d after the loop, want the low mark %d", got, low)
	}
}
