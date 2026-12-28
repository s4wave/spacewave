package s4db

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
