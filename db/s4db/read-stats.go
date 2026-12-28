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

// bgReadCounters counts lock-free process-wide background point-read and
// snapshot-cache outcomes for Stage 2 collector observability.
var bgReadCounters struct {
	// consecHits counts consecutive worker block reuses within a batch.
	consecHits atomic.Uint64
	// fgCacheHits counts background lookups answered by foreground blockCache.
	fgCacheHits atomic.Uint64
	// bgCacheHits and bgCacheMisses count bgBlockCache lookup outcomes.
	bgCacheHits, bgCacheMisses atomic.Uint64
	// bgCacheAdmits and bgCacheEvictions count bgBlockCache churn.
	bgCacheAdmits, bgCacheEvictions atomic.Uint64
	// blockReads and blockBytes count verified run blocks read in pointBlock.
	blockReads, blockBytes atomic.Uint64
	// valueReads and valueBytes count verified external values read on
	// background lookups that missed blockCache.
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

// ProcessBGReadStats returns the process-wide background read and snapshot
// cache counters.
func ProcessBGReadStats() BGReadStats {
	return BGReadStats{
		ConsecHits:       bgReadCounters.consecHits.Load(),
		FGCacheHits:      bgReadCounters.fgCacheHits.Load(),
		BGCacheHits:      bgReadCounters.bgCacheHits.Load(),
		BGCacheMisses:    bgReadCounters.bgCacheMisses.Load(),
		BGCacheAdmits:    bgReadCounters.bgCacheAdmits.Load(),
		BGCacheEvictions: bgReadCounters.bgCacheEvictions.Load(),
		BlockReads:       bgReadCounters.blockReads.Load(),
		BlockBytes:       bgReadCounters.blockBytes.Load(),
		ValueReads:       bgReadCounters.valueReads.Load(),
		ValueBytes:       bgReadCounters.valueBytes.Load(),
	}
}
