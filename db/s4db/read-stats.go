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

// BGReadStats counts process-wide background point-read and bgBlockCache
// outcomes since the process started.
type BGReadStats struct {
	// ConsecHits counts consecutive worker block reuses within a batch.
	ConsecHits uint64
	// FGCacheHits counts background lookups answered by foreground blockCache.
	FGCacheHits uint64
	// BGCacheHits counts bgBlockCache hits.
	BGCacheHits uint64
	// BGCacheMisses counts bgBlockCache misses.
	BGCacheMisses uint64
	// BGCacheAdmits counts second-touch admissions into bgBlockCache.
	BGCacheAdmits uint64
	// BGCacheEvictions counts entries evicted from bgBlockCache.
	BGCacheEvictions uint64
	// BlockReads counts verified run blocks read from storage by background point reads.
	BlockReads uint64
	// BlockBytes counts verified run bytes read from storage by background point reads.
	BlockBytes uint64
	// ValueReads counts verified external values read from storage by background lookups.
	ValueReads uint64
	// ValueBytes counts verified external value bytes read from storage by background lookups.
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
