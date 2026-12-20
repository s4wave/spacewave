package s4db

import "sync/atomic"

// readCounters counts the reads of every DB in the process that leave the
// block cache alone: data blocks read into a background pass's scratch, and
// out-of-line values that missed or bypassed the block cache. Each counter
// changes once per such read, never on a cache hit.
var readCounters struct {
	// bypassReads and bypassBytes count data blocks read into scratch.
	bypassReads, bypassBytes atomic.Uint64
	// valueReads and valueBytes count out-of-line value reads from storage.
	valueReads, valueBytes atomic.Uint64
}

// ReadStats counts the process's s4db reads that leave the block cache alone,
// since the process started.
type ReadStats struct {
	// BypassReads counts data blocks a background pass read around the cache
	// into its scratch buffer.
	BypassReads uint64
	// BypassBytes is the bytes of those reads.
	BypassBytes uint64
	// ValueReads counts out-of-line values read from the file.
	ValueReads uint64
	// ValueBytes is the bytes of those reads.
	ValueBytes uint64
}

// ProcessReadStats returns the read counters of every DB in the process.
func ProcessReadStats() ReadStats {
	return ReadStats{
		BypassReads: readCounters.bypassReads.Load(),
		BypassBytes: readCounters.bypassBytes.Load(),
		ValueReads:  readCounters.valueReads.Load(),
		ValueBytes:  readCounters.valueBytes.Load(),
	}
}

// HandleReadStats reports checked storage reads and cache outcomes for one DB
// handle.
type HandleReadStats struct {
	// CheckedBlockReads counts verified run/metadata reads in readChecked.
	CheckedBlockReads uint64
	// CheckedBlockBytes counts verified run/metadata bytes read from storage.
	CheckedBlockBytes uint64
	// DataCacheHits counts run data block cache hits.
	DataCacheHits uint64
	// DataCacheMisses counts run data block cache misses.
	DataCacheMisses uint64
	// CheckedValueReads counts verified external value reads from storage.
	CheckedValueReads uint64
	// CheckedValueBytes counts verified external value bytes read from storage.
	CheckedValueBytes uint64
	// ValueCacheHits counts external value reads answered from blockCache.
	ValueCacheHits uint64
	// ValueCacheMisses counts external value reads that missed blockCache.
	ValueCacheMisses uint64
}
