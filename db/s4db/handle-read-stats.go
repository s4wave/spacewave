package s4db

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
