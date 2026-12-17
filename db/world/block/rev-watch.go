package world_block

import "sync"

// closedCh is a channel that is always closed.
var closedCh = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// revWatch wakes the waiters of one object key when a change references it.
//
// A waiter takes its key's channel with wait before it reads the object, then
// waits on the channel, so a change between the read and the wait still wakes
// it. A writer wakes while it holds the transaction's write lock, which the
// waiter's read takes, so a woken waiter reads the finished change. A change
// to key K closes only K's channel. A create wakes the waiters for a missing
// K the same way. Rebuilding the state wakes every waiter, and closing it
// wakes every waiter and every later one.
//
// The map holds one entry per key with a waiter, counting its waiters. The
// last waiter to leave deletes the entry, so a waiter that gives up on a key
// that never changes leaves nothing behind, and the map is bounded by the keys
// being waited on now.
type revWatch struct {
	mtx    sync.Mutex
	keys   map[string]*revKey
	closed bool
}

// revKey is the wake of one key and the waiters sharing it.
type revKey struct {
	// ch is closed by the next change to the key.
	ch chan struct{}
	// waiters counts the waits that have not left.
	waiters int
}

// revWait is one waiter's hold on its key's wake. Leave it once.
type revWait struct {
	// w is the watch that issued the wait.
	w *revWatch
	// key is the key waited on.
	key string
	// entry is the key's entry when the wait began, or nil for a closed watch.
	entry *revKey
	// Woken is closed by the next change to the key.
	Woken <-chan struct{}
}

// wait returns the wait for the next change to key. The caller calls Leave
// when it stops waiting, whether the wake fired or not.
func (w *revWatch) wait(key string) *revWait {
	// A closed watch never wakes again, so its waiters return at once.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.closed {
		return &revWait{Woken: closedCh}
	}

	// Share the key's open entry, or open one for its first waiter.
	entry, ok := w.keys[key]
	if !ok {
		if w.keys == nil {
			w.keys = make(map[string]*revKey)
		}
		entry = &revKey{ch: make(chan struct{})}
		w.keys[key] = entry
	}
	entry.waiters++
	return &revWait{w: w, key: key, entry: entry, Woken: entry.ch}
}

// Leave ends the wait, deleting the key's entry when no other waiter holds it.
// It does nothing for a nil wait, or one whose key changed or whose watch
// closed or rebuilt, which already removed the entry.
func (r *revWait) Leave() {
	// Ignore a wait with no entry to release.
	if r == nil || r.entry == nil {
		return
	}

	// Drop this waiter, and the entry with the last one.
	r.w.mtx.Lock()
	defer r.w.mtx.Unlock()
	r.entry.waiters--
	if r.entry.waiters == 0 && r.w.keys[r.key] == r.entry {
		delete(r.w.keys, r.key)
	}
	r.entry = nil
}

// keyCount returns how many keys have waiters, for tests.
func (w *revWatch) keyCount() int {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	return len(w.keys)
}

// wake wakes the waiters of each key. An empty key, as a graph change has,
// wakes no one.
func (w *revWatch) wake(keys ...string) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	for _, key := range keys {
		if entry, ok := w.keys[key]; ok {
			close(entry.ch)
			delete(w.keys, key)
		}
	}
}

// wakeAll wakes every waiter, as when the state moves to another root.
func (w *revWatch) wakeAll() {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	w.wakeAllLocked()
}

// close wakes every waiter, and makes every later wait return at once.
func (w *revWatch) close() {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	w.closed = true
	w.wakeAllLocked()
}

// wakeAllLocked closes every key's channel. Expects mtx to be held.
func (w *revWatch) wakeAllLocked() {
	for _, entry := range w.keys {
		close(entry.ch)
	}
	w.keys = nil
}
