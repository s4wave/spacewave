package inmem

import (
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/coord"
)

// watch is one open watch of a scope.
type watch struct {
	// c is the coordinator whose mutex guards sends and the close.
	c *Coordinator
	// scope is the watched scope, and id the watch's key in it.
	scope coord.Scope
	id    uint64
	// ch buffers the events the reader has not taken.
	ch chan coord.Event
	// done is closed by Close.
	done chan struct{}
}

// Events returns the channel receiving coordination events.
func (w *watch) Events() <-chan coord.Event {
	return w.ch
}

// Close detaches the watcher and closes its event channel.
func (w *watch) Close() error {
	// Hold the coordinator lock while detaching the scope watcher.
	w.c.mu.Lock()
	defer w.c.mu.Unlock()

	// Close the watcher's lifecycle once before removing its event channel.
	select {
	case <-w.done:
		return nil
	default:
		close(w.done)
	}

	// Remove the watcher from the scope and finish its event stream.
	if state := w.c.scopes[newScopeKey(w.scope)]; state != nil {
		delete(state.watchers, w.id)
		w.c.dropIdleLocked(w.scope, state)
	}
	close(w.ch)
	return nil
}

// sendLocked queues event without waiting for the reader.
//
// A full buffer drops its oldest event and never the newest, because the
// newest may be the last one: a reader that missed it would hold an old
// generation until the next publish. The newest event then carries what the
// dropped one reported, as mergeDropped describes. root is the scope's
// published root.
func (w *watch) sendLocked(event coord.Event, root *bucket.ObjectRef) {
	// A closed watch takes no more events.
	select {
	case <-w.done:
		return
	default:
	}

	// Only this method sends, under the coordinator lock, so taking one event
	// from a full buffer makes room for this one.
	for {
		select {
		case w.ch <- event:
			return
		default:
		}
		select {
		case dropped := <-w.ch:
			event = mergeDropped(dropped, event, root)
		default:
		}
	}
}

// mergeDropped returns event, the newest of a scope whose published root is
// root, with what a reader needs of dropped, an older event it will not see.
func mergeDropped(dropped, event coord.Event, root *bucket.ObjectRef) coord.Event {
	// Report the published root rather than the dropped one: events still
	// buffered between the two may carry newer roots, which the reader must not
	// see replaced by an older one.
	if event.RootChanged == nil && dropped.RootChanged != nil {
		event.RootChanged = root.Clone()
	}

	// A waiter asks each holder once, so its request must outlive a full
	// buffer until the holder releases.
	event.WantLock = event.WantLock || (dropped.WantLock && !event.Unlocked)

	// Cover the key prefixes of both events with the longest prefix they share.
	// An empty one covers every key.
	switch {
	case dropped.KeyPrefixChanged == nil:
	case event.KeyPrefixChanged == nil:
		event.KeyPrefixChanged = dropped.KeyPrefixChanged
	default:
		n := 0
		for n < len(dropped.KeyPrefixChanged) && n < len(event.KeyPrefixChanged) &&
			dropped.KeyPrefixChanged[n] == event.KeyPrefixChanged[n] {
			n++
		}
		event.KeyPrefixChanged = event.KeyPrefixChanged[:n]
	}
	return event
}

// _ is a type assertion
var _ coord.Watch = (*watch)(nil)
