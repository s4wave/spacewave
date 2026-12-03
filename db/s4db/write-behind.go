package s4db

import (
	"context"
	"errors"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/broadcast"
)

// behindLimit bounds the bytes the write-behind queue holds. A writer that
// would pass it waits for the drain, so a disk that cannot keep up slows the
// writer instead of growing memory and the acknowledged but unwritten tail.
const behindLimit = 32 << 20

// reserveAhead is how far past the furthest queued write the reserver keeps
// the file's space backed. A write past the backed space goes straight to the
// file under the writer, so the reserve must stay ahead of the writer's
// allocations between two reserver turns.
const reserveAhead = 64 << 20

// reserveStep bounds one call that backs space, so the inode lock it takes
// never holds the drain for long.
const reserveStep = 64 << 20

// reserveRetry is how long the reserver waits after a failed call before it
// tries again.
const reserveRetry = time.Second

// backer backs a file's space: it allocates the blocks of [off, off+n) on the
// drive without changing the file's length, so a later write to them cannot
// fail for lack of space. A storage that cannot do so does not implement it,
// and its handle writes through.
type backer interface {
	back(off, n int64) error
}

// writeBehind is the storage of a writable handle that writes the writer's
// appends behind the writer lock. The writer queues its value, link, record
// and log-backing writes in program order (queue), publishes and releases the
// lock; one drain goroutine writes the queue to the file in order. Every
// other write goes straight to the file. Options.WriteThrough turns it off.
//
// Invariants, checked in WriteBehind.tla:
//   - the drain writes the queue in order, so a commit's values reach the
//     file before its record, and a reader in another process, which tails
//     without checking values, never reads a record whose values the file
//     lacks (FileRecordsHaveValues);
//   - an entry leaves the queue only after its write returns, and ReadAt
//     lays the entries queued when it starts over the file's bytes, so the
//     handle reads its own writes (ReadsOwnWrites);
//   - flushDurable flushes only after the drain wrote every entry queued
//     before it began, so a durable mark never covers a commit the file
//     lacks (DurableDrained), and entries queued later never hold it;
//   - the first failed drain write fails the handle through failStop: no
//     later entry is written, no flush is accepted, and the handle refuses
//     transactions;
//   - the queue holds at most behindLimit bytes beyond one entry
//     (QueueBounded);
//   - a queued write lies wholly in backed space, so the drain never meets a
//     full filesystem: a write past the backed space first waits for the
//     queue to drain and then goes to the file under the writer, where a
//     full filesystem fails the commit before it is published, as without
//     the queue;
//   - a direct write waits for the queued writes it overlaps, so no queued
//     write lands over a newer direct one.
//
// A crash loses the queue. That loss is a suffix of the writes, in program
// order, which a power loss could already lose, so recovery sees no state it
// did not see before; the torn-record erase at open (cutTorn) keeps a cut
// record from being revived by a later handle's lost record write.
type writeBehind struct {
	*failStop
	// back backs the file's space.
	back backer

	// mu guards q and chunks. Readers take it shared.
	mu sync.RWMutex
	// q is the queued writes, oldest first. The head is in flight while the
	// drain writes it.
	q []pendingWrite
	// chunks counts the queued writes touching each chunk, so a read of a
	// chunk with none skips the scan.
	chunks map[uint64]int

	// queued is the ticket of the last queued write, assigned under mu.
	queued atomic.Uint64
	// landed is the ticket of the last write the drain finished.
	landed atomic.Uint64
	// bytes is the queued bytes.
	bytes atomic.Int64

	// bcast wakes the drain and the callers waiting for it.
	bcast broadcast.Broadcast
	// closing stops the drain once the queue is empty. Guarded by bcast.
	closing bool
	// drained is closed when the drain goroutine returns.
	drained chan struct{}

	// backMtx orders backing the space against truncation, which frees the
	// backed space past the new end.
	backMtx sync.Mutex
	// backed is the end of the space known backed: every byte before it is
	// allocated on the drive.
	backed atomic.Int64
	// want is the furthest end the writer asked the reserver to back.
	want atomic.Int64
	// kick wakes the reserver.
	kick chan struct{}
	// stop ends the reserver.
	stop chan struct{}
	// reserved is closed when the reserver returns.
	reserved chan struct{}

	// highWater is the most bytes the queue held.
	highWater atomic.Int64
	// lagMax is the longest a write waited in the queue, in nanoseconds.
	lagMax atomic.Int64
	// direct counts the writer's writes past the backed space.
	direct atomic.Uint64
}

// pendingWrite is one queued write.
type pendingWrite struct {
	// off is the file offset.
	off int64
	// p is the bytes, owned by the queue.
	p []byte
	// ticket orders the write among the queued ones.
	ticket uint64
	// at is when the write was queued.
	at time.Time
}

// end returns the file offset past the write.
func (w *pendingWrite) end() int64 {
	return w.off + int64(len(w.p))
}

// WriteBehindStats describes the write-behind queue of a writable handle.
type WriteBehindStats struct {
	// On reports that the handle writes its appends behind the writer lock.
	On bool
	// QueueBytesMax is the most bytes the queue held.
	QueueBytesMax int64
	// DrainLagMax is the longest a write waited in the queue.
	DrainLagMax time.Duration
	// Direct counts the writer's writes past the backed space, written
	// under the writer lock.
	Direct uint64
	// Backed is the end of the space known backed.
	Backed int64
}

// newWriteBehind starts the drain and the reserver over fs, backing space
// with back as the writer asks for it.
func newWriteBehind(fs *failStop, back backer) *writeBehind {
	// Build the queue.
	b := &writeBehind{
		failStop: fs,
		back:     back,
		chunks:   make(map[uint64]int),
		drained:  make(chan struct{}),
		kick:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
		reserved: make(chan struct{}),
	}

	// Back the file's space and the reserve past it from the start, so the
	// first commits already find it backed, then back it as the writer
	// asks, and drain.
	if n, err := fs.size(); err == nil {
		b.ask(n)
	}
	go b.reserve()
	go b.drain()
	return b
}

// stats reports the queue's counters.
func (b *writeBehind) stats() WriteBehindStats {
	return WriteBehindStats{
		On:            true,
		QueueBytesMax: b.highWater.Load(),
		DrainLagMax:   time.Duration(b.lagMax.Load()),
		Direct:        b.direct.Load(),
		Backed:        b.backed.Load(),
	}
}

// pending reports whether any write is queued.
func (b *writeBehind) pending() bool {
	return b.queued.Load() != b.landed.Load()
}

// queue writes p at off behind the writer lock, taking ownership of p. The
// caller holds the writer lock. A write past the backed space waits for the
// queue to drain and goes to the file at once.
func (b *writeBehind) queue(p []byte, off int64) (int, error) {
	// Ask the reserver to stay ahead of this write. A write past the
	// backed space could meet a full filesystem, so it goes to the file
	// here, after every queued write, keeping the order.
	end := off + int64(len(p))
	b.ask(end)
	if end > b.backed.Load() {
		b.direct.Add(1)
		if err := b.wait(b.drainedAll); err != nil {
			return 0, err
		}
		return b.failStop.WriteAt(p, off)
	}

	// Wait for room: a write passing the limit waits for the drain, unless
	// the queue is empty.
	n := int64(len(p))
	if err := b.wait(func() bool { return b.bytes.Load()+n <= behindLimit || !b.pending() }); err != nil {
		return 0, err
	}

	// Queue the write with the next ticket, and count its chunks.
	b.mu.Lock()
	t := b.queued.Load() + 1
	b.q = append(b.q, pendingWrite{off: off, p: p, ticket: t, at: time.Now()})
	for c := chunkOf(uint64(off)); c <= chunkOf(uint64(end-1)); c++ { // #nosec G115 -- offsets are nonnegative.
		b.chunks[c]++
	}
	b.queued.Store(t)
	b.mu.Unlock()

	// Count its bytes, and wake the drain.
	raise(&b.highWater, b.bytes.Add(n))
	b.wake()
	return len(p), nil
}

// drain writes the queue to the file in order until close, or until a write
// fails, which fails the handle.
func (b *writeBehind) drain() {
	defer close(b.drained)
	for {
		// Wait for a write, or for close with the queue empty.
		var stop bool
		_ = b.bcast.Wait(context.Background(), func(func(), func() <-chan struct{}) (bool, error) {
			stop = b.closing && !b.pending()
			return stop || b.pending(), nil
		})
		if stop {
			return
		}
		if b.failed() != nil {
			b.wake()
			return
		}

		// Write the head. It stays queued until the write returns, so a
		// read meanwhile still finds its bytes.
		b.mu.RLock()
		w := b.q[0]
		b.mu.RUnlock()
		if _, err := b.failStop.WriteAt(w.p, w.off); err != nil {
			b.fail(err)
			return
		}

		// Remove it, and wake the callers waiting for it.
		b.mu.Lock()
		b.q[0] = pendingWrite{}
		b.q = b.q[1:]
		for c := chunkOf(uint64(w.off)); c <= chunkOf(uint64(w.end()-1)); c++ { // #nosec G115 -- offsets are nonnegative.
			if b.chunks[c]--; b.chunks[c] == 0 {
				delete(b.chunks, c)
			}
		}
		b.landed.Store(w.ticket)
		b.mu.Unlock()
		b.bytes.Add(-int64(len(w.p)))
		raise(&b.lagMax, int64(time.Since(w.at)))
		b.wake()
	}
}

// fail records the drain's failed write in the fail-stop storage, which
// then refuses every flush, write and commit, and wakes the waiters.
func (b *writeBehind) fail(err error) {
	_ = b.flush(func() error { return err })
	b.wake()
}

// wake wakes the drain and every waiter.
func (b *writeBehind) wake() {
	l := b.bcast.Lock()
	l.Broadcast()
	l.Unlock()
}

// wait returns once done reports true, or with the handle's failure.
func (b *writeBehind) wait(done func() bool) error {
	return b.bcast.Wait(context.Background(), func(func(), func() <-chan struct{}) (bool, error) {
		if err := b.failed(); err != nil {
			return false, err
		}
		return done(), nil
	})
}

// drainedAll reports whether every queued write landed.
func (b *writeBehind) drainedAll() bool {
	return !b.pending()
}

// untouched reports whether no queued write touches [off, end).
func (b *writeBehind) untouched(off, end int64) bool {
	// With nothing queued, nothing touches it.
	if !b.pending() {
		return true
	}

	// Scan the queue.
	b.mu.RLock()
	defer b.mu.RUnlock()
	for i := range b.q {
		if b.q[i].off < end && b.q[i].end() > off {
			return false
		}
	}
	return true
}

// ReadAt reads p at off: the file's bytes with the writes queued when the
// read starts laid over them, oldest first. A queued write is immutable, and
// one that left the queue before the read started is in the file.
func (b *writeBehind) ReadAt(p []byte, off int64) (int, error) {
	// With nothing queued, read the file.
	if !b.pending() {
		return b.failStop.ReadAt(p, off)
	}

	// Take the queued writes the read touches, then read the file.
	end := off + int64(len(p))
	over := b.overlapping(off, end)
	n, err := b.failStop.ReadAt(p, off)
	if len(over) == 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return n, err
	}

	// Lay the writes over the file's bytes. Bytes past the file's end that
	// a queued write covers read as the write left them; a gap before such
	// a write reads as zeros, as the file will hold it.
	clear(p[n:])
	for _, w := range over {
		lo, hi := max(w.off, off), min(w.end(), end)
		copy(p[lo-off:hi-off], w.p[lo-w.off:])
		n = max(n, int(hi-off))
	}
	if n == len(p) {
		err = nil
	}
	return n, err
}

// overlapping returns the queued writes touching [off, end), oldest first.
func (b *writeBehind) overlapping(off, end int64) []pendingWrite {
	// Skip the scan when no queued write touches the read's chunks.
	b.mu.RLock()
	defer b.mu.RUnlock()
	hit := false
	for c := chunkOf(uint64(off)); c <= chunkOf(uint64(max(end-1, off))) && !hit; c++ { // #nosec G115 -- offsets are nonnegative.
		hit = b.chunks[c] != 0
	}
	if !hit {
		return nil
	}

	// Collect the writes in order.
	var over []pendingWrite
	for i := range b.q {
		if b.q[i].off < end && b.q[i].end() > off {
			over = append(over, b.q[i])
		}
	}
	return over
}

// WriteAt writes p at off straight to the file once the queued writes it
// overlaps have landed.
func (b *writeBehind) WriteAt(p []byte, off int64) (int, error) {
	end := off + int64(len(p))
	if err := b.wait(func() bool { return b.untouched(off, end) }); err != nil {
		return 0, err
	}
	return b.failStop.WriteAt(p, off)
}

// flushDurable flushes the file once the drain wrote every write queued
// before the call. Writes queued after it do not hold it.
func (b *writeBehind) flushDurable() error {
	ticket := b.queued.Load()
	if err := b.wait(func() bool { return b.landed.Load() >= ticket }); err != nil {
		return err
	}
	return b.failStop.flushDurable()
}

// truncate sets the file length once no queued write lies past it, and
// forgets the backed space and the wanted end past it, so the reserver does
// not back again the space the filesystem frees.
func (b *writeBehind) truncate(n int64) error {
	// Wait for the writes past n.
	if err := b.wait(func() bool { return b.untouched(n, math.MaxInt64) }); err != nil {
		return err
	}

	// Truncate, ordered against the reserver, and lower the backed and
	// wanted ends.
	b.backMtx.Lock()
	defer b.backMtx.Unlock()
	if err := b.failStop.truncate(n); err != nil {
		return err
	}
	if b.backed.Load() > n {
		b.backed.Store(n)
	}
	lower(&b.want, n)
	return nil
}

// size returns the file length the queued writes leave.
func (b *writeBehind) size() (int64, error) {
	// Measure the file.
	n, err := b.failStop.size()
	if err != nil {
		return 0, err
	}

	// Extend it to the end of the furthest queued write.
	b.mu.RLock()
	defer b.mu.RUnlock()
	for i := range b.q {
		n = max(n, b.q[i].end())
	}
	return n, nil
}

// evict drops the file's clean cached pages once the queue is empty.
func (b *writeBehind) evict() error {
	if err := b.wait(b.drainedAll); err != nil {
		return err
	}
	return b.failStop.evict()
}

// close drains the queue, or drops it once the handle failed, stops the
// reserver and closes the file.
func (b *writeBehind) close() error {
	// Stop the drain once the queue is empty or a write failed.
	l := b.bcast.Lock()
	b.closing = true
	l.Broadcast()
	l.Unlock()
	<-b.drained

	// Stop the reserver, then close.
	close(b.stop)
	<-b.reserved
	return b.failStop.close()
}

// ask asks the reserver to keep the space backed past end.
func (b *writeBehind) ask(end int64) {
	// Raise the wanted end, and wake the reserver when the backed space
	// falls within half the reserve of it.
	raise(&b.want, end)
	if end+reserveAhead/2 <= b.backed.Load() {
		return
	}
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// reserve backs the file's space ahead of the writer, in steps of at most
// reserveStep, from the start of the file on the first turn, so space a
// write could reach is backed whatever holes the file holds. A failed call
// is retried after reserveRetry. A filesystem that cannot back space
// (errors.ErrUnsupported) stops the reserver, so the writer writes past the
// backed end directly, as without the queue.
func (b *writeBehind) reserve() {
	defer close(b.reserved)
	for {
		// Wait for a request.
		select {
		case <-b.kick:
		case <-b.stop:
			return
		}

		// Back the space up to the reserve past the wanted end, reading the
		// end at each step, which a truncate may lower, and stopping at
		// once on close.
		for {
			select {
			case <-b.stop:
				return
			default:
			}
			b.backMtx.Lock()
			at := b.backed.Load()
			target := roundChunk(b.want.Load() + reserveAhead)
			if at >= target {
				b.backMtx.Unlock()
				break
			}
			step := min(target-at, reserveStep)
			err := b.back.back(at, step)
			if err == nil {
				b.backed.Store(at + step)
			}
			b.backMtx.Unlock()

			// Stop on a filesystem that cannot back space, and try again
			// later after another failure.
			if errors.Is(err, errors.ErrUnsupported) {
				return
			}
			if err != nil {
				select {
				case <-time.After(reserveRetry): //gostyle:timer backoff
				case <-b.stop:
					return
				}
				break
			}
		}
	}
}

// roundChunk rounds n up to a chunk boundary.
func roundChunk(n int64) int64 {
	return (n + chunkSize - 1) &^ (chunkSize - 1)
}

// raise sets v to n when n is larger.
func raise(v *atomic.Int64, n int64) {
	for {
		cur := v.Load()
		if n <= cur || v.CompareAndSwap(cur, n) {
			return
		}
	}
}

// lower sets v to n when n is smaller.
func lower(v *atomic.Int64, n int64) {
	for {
		cur := v.Load()
		if cur <= n || v.CompareAndSwap(cur, n) {
			return
		}
	}
}

// behind is the writer's view of a writeBehind: its writes queue behind the
// writer lock, and its reads see them.
type behind struct {
	*writeBehind
}

// WriteAt queues p at off, taking ownership of p.
func (b behind) WriteAt(p []byte, off int64) (int, error) {
	return b.queue(p, off)
}
