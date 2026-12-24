package unixfs_s4fs

import "sync/atomic"

// share moves the epoch to word, or back to private memory when word is nil.
// The caller keeps word mapped until it shares another.
func (c *changes) share(word *uint64) {
	// Carry the count over to the new word.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	epoch := atomic.LoadUint64(c.word)
	if word == nil {
		word = newEpoch(epoch)
	}
	atomic.StoreUint64(word, epoch)
	c.word = word
}
