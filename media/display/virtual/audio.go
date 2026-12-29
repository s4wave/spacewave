package virtual

import (
	"sync"

	"github.com/s4wave/spacewave/media/frametrack"
)

// audioSubscriberBuffer bounds queued PCM chunks per viewer (~80 ms at 10 ms/chunk)
// so a slow viewer drops old audio instead of stalling QEMU or video delivery.
const audioSubscriberBuffer = 8

// AudioHub fans out live PCM audio chunks non-blockingly to connected display
// viewers without ever backpressuring the virtual audio source.
type AudioHub struct {
	// mtx guards closed and subscribers.
	mtx sync.Mutex
	// closed prevents future subscriptions once the session stops.
	closed bool
	// subscribers holds each active viewer's bounded drop-oldest channel.
	subscribers map[chan *frametrack.AudioFrame]struct{}
}

// NewAudioHub creates a non-blocking live audio fanout hub.
func NewAudioHub() *AudioHub {
	return &AudioHub{
		subscribers: make(map[chan *frametrack.AudioFrame]struct{}),
	}
}

// Publish fans out frame to every subscribed viewer without blocking. When a
// viewer's bounded queue is full, the oldest chunk is dropped to keep playback live.
func (h *AudioHub) Publish(frame *frametrack.AudioFrame) {
	// Ignore empty or malformed PCM frames before locking.
	if frame == nil || frame.GetSampleRate() == 0 || frame.GetChannels() == 0 || len(frame.GetPcmS16Le()) == 0 {
		return
	}

	// Enqueue into each subscriber's bounded ring, dropping oldest on overflow.
	h.mtx.Lock()
	if h.closed {
		h.mtx.Unlock()
		return
	}
	for ch := range h.subscribers {
		select {
		case ch <- frame:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frame:
			default:
			}
		}
	}
	h.mtx.Unlock()
}

// Subscribe registers a viewer channel that receives subsequent live audio
// chunks until release is called or the hub closes.
func (h *AudioHub) Subscribe() (<-chan *frametrack.AudioFrame, func()) {
	// Allocate a bounded channel and register it while the hub is open.
	ch := make(chan *frametrack.AudioFrame, audioSubscriberBuffer)
	h.mtx.Lock()
	if h.closed {
		h.mtx.Unlock()
		close(ch)
		return ch, func() {}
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
func (h *AudioHub) Close() {
	// Mark closed and close all subscriber channels under the lock.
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
