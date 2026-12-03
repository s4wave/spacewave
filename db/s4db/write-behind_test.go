package s4db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume/device"
)

// errDiskCrash is the failure heldDisk returns once crashed.
var errDiskCrash = errors.New("injected disk crash")

// heldDisk is a storage over a device that backs space without allocating,
// so its handle writes behind the writer lock, and that can hold every
// write, truncate and flush, as a stalled disk does, or fail them all, as a
// crashed process leaves them.
type heldDisk struct {
	storage
	// unbacked makes back report that the file cannot back space.
	unbacked bool
	// mu guards gate.
	mu sync.Mutex
	// gate is open (nil) or a channel closed when the hold ends.
	gate chan struct{}
	// crashed fails every later write, truncate and flush.
	crashed atomic.Bool
}

// back backs nothing: the device needs no allocation.
func (d *heldDisk) back(int64, int64) error {
	if d.unbacked {
		return errors.ErrUnsupported
	}
	return nil
}

// hold stalls every later write, truncate and flush until release.
func (d *heldDisk) hold() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gate == nil {
		d.gate = make(chan struct{})
	}
}

// release lets the stalled calls go on.
func (d *heldDisk) release() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gate != nil {
		close(d.gate)
		d.gate = nil
	}
}

// crash fails every stalled and later call.
func (d *heldDisk) crash() {
	d.crashed.Store(true)
	d.release()
}

// pass waits out a hold, and reports the crash.
func (d *heldDisk) pass() error {
	d.mu.Lock()
	gate := d.gate
	d.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if d.crashed.Load() {
		return errDiskCrash
	}
	return nil
}

// WriteAt writes p at off after the hold.
func (d *heldDisk) WriteAt(p []byte, off int64) (int, error) {
	if err := d.pass(); err != nil {
		return 0, err
	}
	return d.storage.WriteAt(p, off)
}

// truncate sets the length after the hold.
func (d *heldDisk) truncate(n int64) error {
	if err := d.pass(); err != nil {
		return err
	}
	return d.storage.truncate(n)
}

// flushDurable flushes after the hold.
func (d *heldDisk) flushDurable() error {
	if err := d.pass(); err != nil {
		return err
	}
	return d.storage.flushDurable()
}

// openHeld opens the database file of dev through a heldDisk, and checks
// that the handle writes behind its writer lock.
func openHeld(t *testing.T, dev device.Device, opts Options) (*DB, *heldDisk) {
	t.Helper()
	d := &heldDisk{}
	db := openStorageOpts(t, dev, opts, func(s storage) storage {
		d.storage = s
		return d
	})
	if db.wb == nil {
		_ = db.Close()
		t.Fatal("the handle writes through")
	}
	return db, d
}

// backAhead waits until the reserver backed n bytes past the file's end, so
// commits adding fewer bytes queue every write.
func backAhead(t *testing.T, db *DB, n int64) {
	t.Helper()
	size, err := db.wb.size()
	if err != nil {
		t.Fatal(err)
	}
	db.wb.ask(size + n)
	for db.wb.backed.Load() < size+n {
		runtime.Gosched()
	}
}

// commitHeld commits up to eight keys of k/ with values long enough to be
// stored apart from their records, ordered, to db and m. The first key is
// always set, since the writer skips a delete of an absent key, and a commit
// of only such deletes writes nothing.
func commitHeld(r *rand.Rand, db *DB, m model, keys int) error {
	// Set or delete the keys.
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	for i := range 1 + r.IntN(8) {
		k := fmt.Sprintf("k/%06d", r.IntN(keys))
		if i != 0 && r.IntN(4) == 0 {
			delete(m, k)
			if err := tx.Delete(ctx, []byte(k)); err != nil {
				tx.Discard()
				return err
			}
			continue
		}
		v := make([]byte, 600+r.IntN(3000))
		for i := range v {
			v[i] = byte(r.Uint32())
		}
		m[k] = v
		if err := tx.Set(ctx, []byte(k), v); err != nil {
			tx.Discard()
			return err
		}
	}

	// Commit without waiting for the disk.
	return kvtx.CommitOrdered(ctx, tx)
}

// TestWriteBehindCrash tries to lose an acknowledged commit to the queue: it
// stalls the disk while ordered commits and one durable commit queue,
// checks that the handle reads its queued commits and that the durable one
// waits, crashes with the queue full, and checks that the durable commit
// failed, the handle refuses work, and recovery after a power loss lands on
// an allowed state without the failed commit, then keeps committing and
// reopens cleanly.
func TestWriteBehindCrash(t *testing.T) {
	opts := Options{CacheBytes: 4 << 20, memtable: 1 << 20}
	seeds := uint64(24)
	if testing.Short() {
		seeds = 4
	}
	for seed := range seeds {
		// Commit a history with flushes and merges behind it.
		r := rand.New(rand.NewPCG(seed, 21))
		mem := device.NewMemory()
		db, disk := openHeld(t, mem, opts)
		m := make(model)
		allowed := []model{maps.Clone(m)}
		for range 20 + r.IntN(40) {
			durable, err := commitRandom(r, db, m, 2000)
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			if durable {
				allowed = allowed[:0]
			}
			allowed = append(allowed, maps.Clone(m))
		}

		// Stall the disk and queue ordered commits: each is acknowledged at
		// once, and the handle reads it from the queue.
		backAhead(t, db, 16<<20)
		disk.hold()
		for range 1 + r.IntN(24) {
			if err := commitHeld(r, db, m, 2000); err != nil {
				t.Fatalf("seed %d: held commit: %v", seed, err)
			}
			allowed = append(allowed, maps.Clone(m))
		}
		if !db.wb.pending() {
			t.Fatalf("seed %d: no write queued", seed)
		}
		m.check(t, db)

		// Queue a durable commit: it publishes, but waits for the disk.
		probe := make(chan error, 1)
		go func() { probe <- putKey(db, "probe") }()
		for {
			if found, err := hasKey(db, "probe"); err != nil {
				t.Fatal(err)
			} else if found {
				break
			}
			runtime.Gosched()
		}
		select {
		case err := <-probe:
			t.Fatalf("seed %d: durable commit returned before its writes landed: %v", seed, err)
		case <-time.After(10 * time.Millisecond):
		}

		// Crash with the queue full. The durable commit fails, and the
		// handle refuses new work.
		disk.crash()
		if err := <-probe; err == nil {
			t.Fatalf("seed %d: durable commit acknowledged after its writes failed", seed)
		}
		if tx, err := db.NewTransaction(context.Background(), true); err == nil {
			tx.Discard()
			t.Fatalf("seed %d: failed handle opened a write transaction", seed)
		}
		_ = db.Close()
		mem.PowerLoss(r)

		// Recover to an allowed state without the failed commit.
		db, _ = openHeld(t, mem, opts)
		got := contents(t, db)
		if _, ok := got["probe"]; ok {
			t.Fatalf("seed %d: recovered the failed durable commit", seed)
		}
		i := len(allowed) - 1
		for i >= 0 && !maps.EqualFunc(got, allowed[i], bytes.Equal) {
			i--
		}
		if i < 0 {
			t.Fatalf("seed %d: recovered %d keys, matching none of %d allowed states", seed, len(got), len(allowed))
		}

		// Keep committing, and reopen cleanly.
		for range 30 {
			randomCommit(t, r, db, got, 2000)
		}
		got.check(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db, _ = openHeld(t, mem, opts)
		got.check(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestWriteBehindBound stalls the disk under commits larger than the queue
// holds, and checks that the writer waits once the queue is full instead of
// passing its limit, and that every commit lands once the disk goes on.
func TestWriteBehindBound(t *testing.T) {
	// Back the space the commits need, and stall the disk.
	ctx := context.Background()
	mem := device.NewMemory()
	db, disk := openHeld(t, mem, Options{})
	defer db.Close()
	backAhead(t, db, 80<<20)
	disk.hold()

	// Commit five 10 MiB batches; the fourth cannot fit.
	const batches = 5
	done := make(chan error, batches)
	go func() {
		for i := range batches {
			tx, err := db.NewTransaction(ctx, true)
			if err == nil {
				for j := range 10 {
					v := bytes.Repeat([]byte{byte(i), byte(j)}, 512<<10)
					if err = tx.Set(ctx, fmt.Appendf(nil, "big/%d/%d", i, j), v); err != nil {
						break
					}
				}
			}
			if err == nil {
				err = kvtx.CommitOrdered(ctx, tx)
			} else {
				tx.Discard()
			}
			done <- err
		}
	}()
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("a commit passed the queue limit: %v, %d bytes queued", err, db.wb.bytes.Load())
	case <-time.After(50 * time.Millisecond):
	}
	if n := db.wb.bytes.Load(); n > behindLimit {
		t.Fatalf("queue holds %d bytes, over its limit", n)
	}

	// Let the disk go on: every commit lands, within the limit.
	disk.release()
	for range batches - 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	st := db.wb.stats()
	if st.QueueBytesMax > behindLimit || st.Direct != 0 {
		t.Fatalf("queue held %d bytes at most, %d writes went direct", st.QueueBytesMax, st.Direct)
	}
}

// TestWriteBehindUnbacked opens a file that cannot back space and checks
// that the writer writes its appends directly, in order with nothing
// queued, and that they survive a reopen.
func TestWriteBehindUnbacked(t *testing.T) {
	mem := device.NewMemory()
	d := &heldDisk{unbacked: true}
	db := openStorageOpts(t, mem, Options{}, func(s storage) storage {
		d.storage = s
		return d
	})
	r := rand.New(rand.NewPCG(3, 3))
	m := make(model)
	for range 40 {
		randomCommit(t, r, db, m, 500)
	}
	st, err := db.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st := st.WriteBehind; st.Direct == 0 || st.QueueBytesMax != 0 {
		t.Fatalf("unbacked file: %d direct writes, %d bytes queued at most", st.Direct, st.QueueBytesMax)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openDevice(t, mem, Options{})
	m.check(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// steppedBacker backs nothing, and once armed blocks each call until the
// test lets it return, reporting each call it takes.
type steppedBacker struct {
	// armed makes each call report itself and wait.
	armed atomic.Bool
	// calls receives the start of each armed call.
	calls chan int64
	// next lets one blocked call return.
	next chan struct{}
}

// back reports and waits out an armed call.
func (s *steppedBacker) back(at, _ int64) error {
	if s.armed.Load() {
		s.calls <- at
		<-s.next
	}
	return nil
}

// TestWriteBehindReserveStops checks the reserver against truncation and
// close: a truncate lowers the end the reserver backs to, so the space it
// frees is not backed again, and a close during a long reserve returns once
// the call in flight ends instead of after the reserve.
func TestWriteBehindReserveStops(t *testing.T) {
	// Open a queue over an empty file, ask for 1 GiB backed and truncate to
	// 200 MiB: the wanted end falls to the cut.
	h, err := device.OpenHandle(context.Background(), device.NewMemory(), deviceName)
	if err != nil {
		t.Fatal(err)
	}
	sb := &steppedBacker{calls: make(chan int64), next: make(chan struct{})}
	b := newWriteBehind(newFailStop(deviceFile{h}, &broadcast.Broadcast{}), sb)
	b.ask(1 << 30)
	const cut = 200 << 20
	if err := b.truncate(cut); err != nil {
		t.Fatal(err)
	}
	if want := b.want.Load(); want > cut {
		t.Fatalf("truncate to %d left the wanted end at %d", cut, want)
	}

	// Ask for 4 GiB and hold the next call in flight.
	sb.armed.Store(true)
	b.ask(4 << 30)
	at := <-sb.calls

	// Close while it is in flight: once it returns, the reserver stops
	// without another call.
	closed := make(chan error, 1)
	go func() { closed <- b.close() }()
	<-b.stop
	sb.next <- struct{}{}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case at2 := <-sb.calls:
		t.Fatalf("reserver backed at %d after close, following the call at %d", at2, at)
	case <-time.After(10 * time.Second): //gostyle:timer test deadline
		t.Fatal("close did not return")
	}
}
