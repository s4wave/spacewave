package virtual

import (
	"encoding/binary"
	"hash/fnv"
	"sync"

	"github.com/s4wave/spacewave/media/frametrack"
)

// CursorHub deduplicates guest cursor-shape bitmaps by content hash and fans
// out updates non-blockingly to connected display viewers so native OS cursors
// switch shapes at 0 ms pointer lag with zero redundant wire traffic.
type CursorHub struct {
	// mtx guards lastHash, lastCursor, closed, and subscribers.
	mtx sync.Mutex
	// lastHash is the FNV-1a 64-bit hash of the most recently published cursor.
	lastHash uint64
	// hasCursor records whether at least one cursor has been published.
	hasCursor bool
	// lastCursor retains the most recently published immutable CursorImage.
	lastCursor *frametrack.CursorImage
	// closed prevents future subscriptions once the session stops.
	closed bool
	// subscribers holds each active viewer's 1-slot coalescing channel.
	subscribers map[chan *frametrack.CursorImage]struct{}
}

// NewCursorHub creates a cursor-plane fanout hub.
func NewCursorHub() *CursorHub {
	return &CursorHub{
		subscribers: make(map[chan *frametrack.CursorImage]struct{}),
	}
}

// Publish deduplicates img by content hash and fans out changed cursor shapes
// to every subscribed viewer without blocking the caller. Returns true when
// the cursor changed and was published.
func (h *CursorHub) Publish(img *frametrack.CursorImage) bool {
	// Reject nil cursors and compute a fast content hash outside the lock.
	if img == nil {
		return false
	}
	sum := hashCursorImage(img)

	// Deduplicate unchanged cursor bitmaps and fan out latest-wins updates.
	h.mtx.Lock()
	if h.closed || (h.hasCursor && h.lastHash == sum) {
		h.mtx.Unlock()
		return false
	}
	h.hasCursor = true
	h.lastHash = sum
	h.lastCursor = img
	for ch := range h.subscribers {
		select {
		case ch <- img:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- img:
			default:
			}
		}
	}
	h.mtx.Unlock()
	return true
}

// Subscribe registers a viewer channel that receives the latest cursor
// immediately (if one exists) and subsequent changes until release is called.
func (h *CursorHub) Subscribe() (<-chan *frametrack.CursorImage, func()) {
	// Allocate a single-slot coalescing channel seeded with the latest cursor.
	ch := make(chan *frametrack.CursorImage, 1)
	h.mtx.Lock()
	if h.closed {
		h.mtx.Unlock()
		close(ch)
		return ch, func() {}
	}
	if h.hasCursor && h.lastCursor != nil {
		ch <- h.lastCursor
	}
	h.subscribers[ch] = struct{}{}
	h.mtx.Unlock()

	// Return an idempotent unsubscribe function that removes and closes ch.
	var once sync.Once
	release := func() {
		once.Do(func() {
			h.mtx.Lock()
			if _, ok := h.subscribers[ch]; ok {
				delete(h.subscribers, ch)
				close(ch)
			}
			h.mtx.Unlock()
		})
	}
	return ch, release
}

// Close closes every active subscriber channel and rejects future publishes.
func (h *CursorHub) Close() {
	// Mark closed and drain all active subscriber channels under the lock.
	h.mtx.Lock()
	if h.closed {
		h.mtx.Unlock()
		return
	}
	h.closed = true
	for ch := range h.subscribers {
		delete(h.subscribers, ch)
		close(ch)
	}
	h.mtx.Unlock()
}

// hashCursorImage computes a 64-bit FNV-1a digest over all CursorImage fields.
func hashCursorImage(img *frametrack.CursorImage) uint64 {
	// Pack cursor geometry and visibility flags into a fixed header.
	var hdr [18]byte
	binary.LittleEndian.PutUint32(hdr[0:4], img.GetWidth())
	binary.LittleEndian.PutUint32(hdr[4:8], img.GetHeight())
	binary.LittleEndian.PutUint32(hdr[8:12], img.GetHotspotX())
	binary.LittleEndian.PutUint32(hdr[12:16], img.GetHotspotY())
	if img.GetHidden() {
		hdr[16] = 1
	}
	if img.GetSystemDefault() {
		hdr[17] = 1
	}

	// Hash the fixed header followed by raw RGBA pixel bytes.
	hasher := fnv.New64a()
	_, _ = hasher.Write(hdr[:])
	_, _ = hasher.Write(img.GetRgba())
	return hasher.Sum64()
}
