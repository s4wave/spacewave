package s4db

// CacheStats is a snapshot of a block cache: its budget and holdings now, and
// its lookups, admissions and evictions since it was made. Data means run data
// blocks; meta means filter and index partitions.
type CacheStats struct {
	// BudgetBytes is the byte limit.
	BudgetBytes int64
	// Bytes is the bytes held.
	Bytes int64
	// SmallBytes is the part of Bytes in the small queue.
	SmallBytes int64
	// Entries is the blocks held.
	Entries int64
	// Ghosts is the keys in the ghost set.
	Ghosts int64
	// DataHits counts data block lookups the cache answered.
	DataHits uint64
	// DataMisses counts data block lookups it did not. A miss of a background
	// pass reads around the cache and is also counted in
	// ReadStats.BypassReads.
	DataMisses uint64
	// MetaHits counts filter and index partition lookups the cache answered.
	MetaHits uint64
	// MetaMisses counts filter and index partition lookups it did not.
	MetaMisses uint64
	// ValueHits counts external value lookups the cache answered with bytes
	// whose length and CRC-32C match the reference.
	ValueHits uint64
	// ValueMisses counts external value lookups it did not. A miss reads the
	// value from the file, and a foreground miss then admits it.
	ValueMisses uint64
	// DataInserts counts admitted data blocks and external values.
	DataInserts uint64
	// MetaInserts counts admitted filter and index partitions.
	MetaInserts uint64
	// DataInsertBytes is the bytes of DataInserts.
	DataInsertBytes uint64
	// MetaInsertBytes is the bytes of MetaInserts.
	MetaInsertBytes uint64
	// Duplicates counts inserts of a block already held, each one a
	// concurrent miss that read the block again.
	Duplicates uint64
	// Oversize counts blocks refused for exceeding a quarter of the budget.
	Oversize uint64
	// GhostAdmits counts data blocks admitted straight to main because their
	// key was in the ghost set.
	GhostAdmits uint64
	// Promotions counts small items moved to main for being read.
	Promotions uint64
	// SmallDrops counts small items evicted unread.
	SmallDrops uint64
	// MainKeeps counts main items reinserted for being read.
	MainKeeps uint64
	// MainDrops counts main items evicted.
	MainDrops uint64
	// RunDrops counts items dropped with their run by a merge or a close.
	RunDrops uint64
	// EvictedBytes counts the bytes of every eviction and run drop.
	EvictedBytes uint64
}

// SharedCacheStats returns a snapshot of the process-wide shared block cache,
// the cache of every DB opened without a budget of its own.
func SharedCacheStats() CacheStats {
	return sharedCache().stats()
}

// stats returns a snapshot of c. The lookup counters are read without the
// lock, so they may run a few lookups ahead of the rest.
func (c *blockCache) stats() CacheStats {
	// Sum the shard lookup counters and holdings.
	var st CacheStats
	for i := range c.shards {
		s := &c.shards[i]
		st.DataMisses += s.reads[0][0].Load()
		st.DataHits += s.reads[0][1].Load()
		st.MetaMisses += s.reads[1][0].Load()
		st.MetaHits += s.reads[1][1].Load()
		st.ValueMisses += s.values[0].Load()
		st.ValueHits += s.values[1].Load()
		s.mtx.RLock()
		st.Entries += int64(len(s.blocks))
		s.mtx.RUnlock()
	}

	// Copy the holdings under the cache lock.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	st.BudgetBytes = c.budget
	st.Bytes = c.bytes
	st.SmallBytes = c.smallBytes
	st.Ghosts = int64(len(c.ghost))

	// Copy the admission counts.
	ev := c.events
	st.DataInserts, st.MetaInserts = ev.inserts[0], ev.inserts[1]
	st.DataInsertBytes, st.MetaInsertBytes = ev.insertBytes[0], ev.insertBytes[1]
	st.Duplicates = ev.duplicates
	st.Oversize = ev.oversize
	st.GhostAdmits = ev.ghostAdmits

	// Copy the eviction counts.
	st.Promotions = ev.promotions
	st.SmallDrops = ev.smallDrops
	st.MainKeeps = ev.mainKeeps
	st.MainDrops = ev.mainDrops
	st.RunDrops = ev.runDrops
	st.EvictedBytes = ev.evictedBytes
	return st
}
