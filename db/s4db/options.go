package s4db

// Options configures a database.
type Options struct {
	// CacheBytes bounds the block cache of decoded run blocks, index
	// partitions and filters. The memtable has its own budget, a constant of
	// the file. Zero selects 192 MiB.
	CacheBytes int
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
	// WriteThrough writes each commit's values and record to the file
	// under the writer lock, so a commit holds the writer while the
	// filesystem takes its writes. By default a writable handle on a
	// filesystem that can back space ahead (fallocate) queues those writes
	// in order and writes them behind the lock (writeBehind). Set it to go
	// back to writing under the lock.
	WriteThrough bool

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

// withDefaults returns o with zero fields set to their defaults.
func (o Options) withDefaults() Options {
	if o.CacheBytes <= 0 {
		o.CacheBytes = 192 << 20
	}
	if o.memtable <= 0 {
		o.memtable = defaultMemtable
	}
	o.memtable = max(o.memtable, minMemtable)
	return o
}
