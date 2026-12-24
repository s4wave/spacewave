package s4db

// Options configures a database.
type Options struct {
	// CacheBytes bounds the block cache of decoded run blocks, index
	// partitions, filters and external values in a cache of the handle's own.
	// Zero shares one 512 MiB cache among every handle in the process opened
	// with zero, so opening more databases never multiplies it. Blocks are
	// allocated only as read. The memtable has its own budget, a constant of
	// the file.
	CacheBytes int
	// BackgroundSnapshotCacheBytes bounds the per-handle cache of verified
	// immutable run data blocks shared across background transactions.
	// Zero selects defaultBackgroundSnapshotCacheBytes; a negative
	// value disables the cache.
	BackgroundSnapshotCacheBytes int
	// DisableValueCache disables caching of verified foreground external values
	// in blockCache, forcing every external value read to read from storage.
	DisableValueCache bool
	// Families are key prefixes whose values Stats counts apart. A key
	// counts under the first family it starts with.
	Families [][]byte
	// ReadOnly takes a reader slot and never the writer lock: no write
	// transactions and no background jobs. For tools beside a running daemon
	// and for checking a converted file.
	ReadOnly bool
	// WritePartialPages writes each record and value at its own extent,
	// leaving the filesystem to read a partial page it no longer caches
	// before the write, under the writer lock. By default the writer keeps
	// the partial pages it wrote last and writes whole pages, and the flush
	// and merge jobs pad each run chunk and manifest write to a page
	// boundary, since the filesystem reads their partial last page under the
	// inode lock the writer's next write waits on. Set it to go back to the
	// earlier writes.
	WritePartialPages bool
	// MoveLongValues lets the cleaner move a value longer than a chunk off
	// the end of the file, so the file can shrink past it. Without it, such a
	// value keeps every free chunk below it in the file until the value is
	// deleted. A value over longMoveMax stays in place either way.
	MoveLongValues bool
	// FoldLevel0 lets the merger combine the newest level 0 runs into one
	// level 0 run while they are small beside the level 1 runs they overlap.
	// Without it, every merge of level 0 rewrites those level 1 runs, however
	// little level 0 holds. Either way the file has the same format.
	FoldLevel0 bool
	// RetireStrayLog lets a flush free log chunks that the log does not use,
	// which earlier versions left behind. Without it they keep their space, and
	// one at the end of the file keeps every free chunk below it in the file.
	RetireStrayLog bool
	// OnRecovery is called, when set, once from a writable open that cut a
	// torn log tail, after the cut is durable and before the open returns.
	// It is never called for a clean log, a new file or a read-only open,
	// and does not change what recovery cuts or replays. It must not call
	// the database being opened.
	OnRecovery func(TornTailRecovery)

	// memtable is the memtable budget written into a new file's header, a
	// constant of the file every process flushes at. Zero selects 64 MiB.
	// Tests set the budget small.
	memtable int64
}

// minMemtable is the smallest memtable budget a file may carry, so a flush
// writes at least a few blocks.
const minMemtable = 64 << 10

// defaultMemtable is the memtable budget of a new file.
const defaultMemtable = 64 << 20

// bgSnapshotCacheBudget returns the resolved byte budget for a background
// cache, returning 0 when disabled.
func (o Options) bgSnapshotCacheBudget() int64 {
	switch {
	case o.BackgroundSnapshotCacheBytes < 0:
		return 0
	case o.BackgroundSnapshotCacheBytes == 0:
		return defaultBackgroundSnapshotCacheBytes
	default:
		return int64(o.BackgroundSnapshotCacheBytes)
	}
}

// withDefaults returns o with zero fields set to their defaults.
func (o Options) withDefaults() Options {
	if o.memtable <= 0 {
		o.memtable = defaultMemtable
	}
	o.memtable = max(o.memtable, minMemtable)
	return o
}
