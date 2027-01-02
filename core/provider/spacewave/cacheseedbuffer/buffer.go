// Package cacheseedbuffer records bounded seed-reason-tagged HTTP requests.
package cacheseedbuffer

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/s4wave/spacewave/core/provider/spacewave/seedreason"
)

// DefaultCapacity is the default ring buffer size for the cache-seed
// inspector. Sized to comfortably cover a cold-mount cascade without growing
// unboundedly in long-running sessions.
const DefaultCapacity = 1024

// Entry is a single recorded HTTP request tagged with a seed reason.
type Entry struct {
	// TimestampMs is the unix timestamp in milliseconds when the request was
	// recorded (at dispatch time, not completion).
	TimestampMs int64
	// Reason is the seed-reason header value. Empty if the request was not
	// tagged.
	Reason seedreason.Reason
	// Path is the URL path the request was sent to.
	Path string
}

type record struct {
	seq   uint64
	entry Entry
}

// New constructs a new Buffer with the given capacity. A capacity of zero or
// less falls back to DefaultCapacity.
func New(capacity int) *Buffer {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Buffer{
		cap:     capacity,
		entries: make([]record, capacity),
	}
}

// Record appends an entry to the buffer in O(1), evicting the oldest entry when
// the buffer is full. Safe to call concurrently from any goroutine.
func (b *Buffer) Record(reason seedreason.Reason, path string) {
	entry := Entry{
		TimestampMs: time.Now().UnixMilli(),
		Reason:      reason,
		Path:        path,
	}
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Write directly into the circular ring slot without shifting elements.
		b.nextSeq++
		rec := record{seq: b.nextSeq, entry: entry}
		if b.count < b.cap {
			idx := (b.head + b.count) % b.cap
			b.entries[idx] = rec
			b.count++
		} else {
			b.entries[b.head] = rec
			b.head = (b.head + 1) % b.cap
		}
		broadcast()
	})
}

// Snapshot returns a copy of the current buffer contents in insertion order
// (oldest first).
func (b *Buffer) Snapshot() []Entry {
	var out []Entry
	b.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = b.snapshotLocked()
	})
	return out
}

// snapshotLocked copies the ring entries in oldest-first order. Caller holds bcast.
func (b *Buffer) snapshotLocked() []Entry {
	out := make([]Entry, b.count)
	for i := range b.count {
		out[i] = b.entries[(b.head+i)%b.cap].entry
	}
	return out
}

// Capacity returns the configured buffer capacity.
func (b *Buffer) Capacity() int {
	return b.cap
}

// Subscribe returns a snapshot of the current buffer plus a channel that
// receives future appends. The caller must invoke the returned release function
// to remove its subscription and close the channel. The channel has a small
// buffer. If a slow consumer falls behind, newer entries are dropped rather
// than blocking the producer.
func (b *Buffer) Subscribe() (snapshot []Entry, updates <-chan Entry, release func()) {
	var seq uint64
	b.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snapshot = b.snapshotLocked()
		seq = b.nextSeq
	})

	sub := b.newSubscription(seq)
	return snapshot, sub.Updates(), sub.Release
}

type subscription struct {
	updates chan Entry
	cancel  context.CancelFunc
	done    chan struct{}
	once    sync.Once
}

func (b *Buffer) newSubscription(seq uint64) *subscription {
	ctx, cancel := context.WithCancel(context.Background())
	sub := &subscription{
		updates: make(chan Entry, b.cap),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(sub.done)
		defer close(sub.updates)
		b.watchUpdates(ctx, seq, sub.updates)
	}()
	return sub
}

// Updates returns the channel of entries appended after the snapshot.
func (s *subscription) Updates() <-chan Entry {
	return s.updates
}

// Release ends the subscription and closes its channel.
func (s *subscription) Release() {
	s.once.Do(func() {
		s.cancel()
		<-s.done
	})
}

func (b *Buffer) watchUpdates(ctx context.Context, seq uint64, ch chan<- Entry) {
	for {
		var records []record
		if err := b.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			// Compute the unread tail directly in O(unread) instead of scanning the ring.
			if b.count == 0 || b.nextSeq <= seq {
				return false, nil
			}
			unread := int(min(b.nextSeq-seq, uint64(b.count))) //nolint:gosec // bounded by b.count which fits in int.
			startOffset := b.count - unread
			records = make([]record, unread)
			for i := range unread {
				records[i] = b.entries[(b.head+startOffset+i)%b.cap]
			}
			return true, nil
		}); err != nil {
			return
		}

		for _, record := range records {
			seq = record.seq
			select {
			case ch <- record.entry:
			default:
			}
		}
	}
}

// NewRecordingTransport wraps base (nil uses http.DefaultTransport) so that
// every request tagged with seedreason.Header is recorded to buf before being
// forwarded.
func NewRecordingTransport(base http.RoundTripper, buf *Buffer) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base, buf: buf}
}

type transport struct {
	base http.RoundTripper
	buf  *Buffer
}

// RoundTrip records req when it carries a seed-reason header and forwards it.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.buf != nil {
		reason := seedreason.Reason(req.Header.Get(seedreason.Header))
		path := ""
		if req.URL != nil {
			path = req.URL.Path
		}
		t.buf.Record(reason, path)
	}
	return t.base.RoundTrip(req)
}
