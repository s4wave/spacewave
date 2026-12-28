package store

import (
	"maps"
	"time"

	"github.com/s4wave/spacewave/db/block/bloom"
	"github.com/s4wave/spacewave/db/packfile"
)

// PackfileStoreStats describes aggregate store state across all open engines.
type PackfileStoreStats struct {
	// EngineCount is the number of open pack reader engines.
	EngineCount int
	// ResidentBytes is the number of resident bytes cached by this reader.
	ResidentBytes int64
	// SpanCount is the number of resident byte spans.
	SpanCount int
	// InFlightFetches is the number of active range fetches.
	InFlightFetches int
	// FetchCount counts completed fetch requests.
	FetchCount uint64
	// FetchedBytes counts total payload bytes fetched.
	FetchedBytes int64
	// RangeRequestCount counts range requests issued by this reader.
	RangeRequestCount uint64
	// RangeResponseBytes counts bytes received in range responses.
	RangeResponseBytes int64
	// IndexTailFetchCount counts index-tail fetch requests.
	IndexTailFetchCount uint64
	// IndexTailFetchBytes counts index-tail bytes requested.
	IndexTailFetchBytes int64
	// IndexTailResponseBytes counts index-tail bytes returned by the transport.
	IndexTailResponseBytes int64
	// FullResponseFallbackCount counts responses that fell back to a full read.
	FullResponseFallbackCount uint64
	// FullResponseFallbackBytes counts bytes received in full-response fallbacks.
	FullResponseFallbackBytes int64
	// LastFullResponseFallback is the size in bytes of the latest full-response fallback.
	LastFullResponseFallback int64
	// LastFetchAt is the timestamp of the latest completed fetch.
	LastFetchAt time.Time
	// LastFetchBytes is the byte length of the latest completed fetch.
	LastFetchBytes int
	// PublishedBlocks is the number of blocks published to the local store.
	PublishedBlocks int
	// WritebackRunning is the number of active writeback tasks.
	WritebackRunning int
	// VerifyFailures counts block verification failures.
	VerifyFailures uint64
	// WritebackCount counts completed writeback operations.
	WritebackCount uint64
	// WritebackErrors counts failed writeback operations.
	WritebackErrors uint64
	// ManifestEntries is the number of entries in the active manifest.
	ManifestEntries int
	// PackBlockCountTotal is the sum of block counts across manifest packs.
	PackBlockCountTotal uint64
	// PackBlockCountMin is the smallest block count among manifest packs.
	PackBlockCountMin uint64
	// PackBlockCountMax is the largest block count among manifest packs.
	PackBlockCountMax uint64
	// PackSizeBytesTotal is the sum of byte sizes across manifest packs.
	PackSizeBytesTotal uint64
	// PackSizeBytesMin is the smallest byte size among manifest packs.
	PackSizeBytesMin uint64
	// PackSizeBytesMax is the largest byte size among manifest packs.
	PackSizeBytesMax uint64
	// BloomFilterCount is the number of manifest packs with valid bloom filters.
	BloomFilterCount int
	// BloomMissingCount is the number of manifest packs without a bloom filter.
	BloomMissingCount int
	// BloomInvalidCount is the number of manifest packs with an invalid bloom filter.
	BloomInvalidCount int
	// BloomMaxFalsePositiveRate is the highest estimated bloom false-positive rate.
	BloomMaxFalsePositiveRate float64
	// BloomRiskPackCount counts packs exceeding the bloom false-positive threshold.
	BloomRiskPackCount int
	// WritebackWindow is the configured writeback window in bytes.
	WritebackWindow int64
	// ResidentByteBudget is the resident cache byte budget.
	ResidentByteBudget int64
	// LookupCount counts block lookups performed on the store.
	LookupCount uint64
	// CandidatePacks counts candidate packs matched by bloom filters.
	CandidatePacks uint64
	// OpenedPacks counts candidate packs opened during lookups.
	OpenedPacks uint64
	// NegativePacks counts opened packs that did not contain the key.
	NegativePacks uint64
	// TargetHits counts lookups satisfied by a pack engine.
	TargetHits uint64
	// LastCandidatePacks is the candidate pack count for the latest lookup.
	LastCandidatePacks int
	// LastOpenedPacks is the opened pack count for the latest lookup.
	LastOpenedPacks int
	// LastNegativePacks is the negative pack count for the latest lookup.
	LastNegativePacks int
	// LastTargetHit reports whether the latest lookup found the key.
	LastTargetHit bool
	// IndexDrops counts indexes dropped above the index byte limit.
	IndexDrops uint64
	// IndexCacheHits counts pack index cache hits.
	IndexCacheHits uint64
	// IndexCacheMisses counts pack index cache misses.
	IndexCacheMisses uint64
	// IndexCacheReadErrors counts errors reading from the index cache.
	IndexCacheReadErrors uint64
	// IndexCacheWriteErrors counts errors writing to the index cache.
	IndexCacheWriteErrors uint64
	// RemoteIndexLoads counts remote pack index loads.
	RemoteIndexLoads uint64
	// RemoteIndexBytes counts remote pack index bytes loaded.
	RemoteIndexBytes int64
	// LastRemoteIndexBytes is the byte length of the latest remote index load.
	LastRemoteIndexBytes int64
}

// packLookup counts the packs one lookup consulted.
type packLookup struct {
	// candidates is the number of packs whose bloom filter may hold the key.
	candidates int
	// opened is the number of candidate engines consulted.
	opened int
	// negative is the number of consulted engines that lacked the key.
	negative int
	// hit reports whether an engine held the key.
	hit bool
}

type packLookupStats struct {
	// LookupCount counts block lookups performed on the store.
	LookupCount uint64
	// CandidatePacks counts candidate packs matched by bloom filters.
	CandidatePacks uint64
	// OpenedPacks counts candidate packs opened during lookups.
	OpenedPacks uint64
	// NegativePacks counts opened packs that did not contain the key.
	NegativePacks uint64
	// TargetHits counts lookups satisfied by a pack engine.
	TargetHits uint64
	// LastCandidatePacks is the candidate pack count for the latest lookup.
	LastCandidatePacks int
	// LastOpenedPacks is the opened pack count for the latest lookup.
	LastOpenedPacks int
	// LastNegativePacks is the negative pack count for the latest lookup.
	LastNegativePacks int
	// LastTargetHit reports whether the latest lookup found the key.
	LastTargetHit bool
}

const bloomFalsePositiveRiskThreshold = 0.01

// SnapshotStats returns aggregate store state across all open engines.
func (s *PackfileStore) SnapshotStats() PackfileStoreStats {
	// Snapshot open readers, writeback configuration, and lookup counters.
	s.mtx.Lock()
	engines := s.snapshotEnginesLocked()
	writebackWindow := s.writebackWindow
	residentByteBudget := s.budget.limit.Load()
	stats := s.stats
	s.mtx.Unlock()

	// Summarize the current manifest pack and bloom distributions.
	entries := s.SnapshotManifest().GetEntries()
	manifestStats := summarizeManifestDistribution(entries)

	// Initialize aggregate stats from the manifest and store configuration.
	snap := PackfileStoreStats{
		EngineCount:               len(engines),
		ManifestEntries:           len(entries),
		PackBlockCountTotal:       manifestStats.PackBlockCountTotal,
		PackBlockCountMin:         manifestStats.PackBlockCountMin,
		PackBlockCountMax:         manifestStats.PackBlockCountMax,
		PackSizeBytesTotal:        manifestStats.PackSizeBytesTotal,
		PackSizeBytesMin:          manifestStats.PackSizeBytesMin,
		PackSizeBytesMax:          manifestStats.PackSizeBytesMax,
		BloomFilterCount:          manifestStats.BloomFilterCount,
		BloomMissingCount:         manifestStats.BloomMissingCount,
		BloomInvalidCount:         manifestStats.BloomInvalidCount,
		BloomMaxFalsePositiveRate: manifestStats.BloomMaxFalsePositiveRate,
		BloomRiskPackCount:        manifestStats.BloomRiskPackCount,
		WritebackWindow:           writebackWindow,
		ResidentByteBudget:        residentByteBudget,
		LookupCount:               stats.LookupCount,
		CandidatePacks:            stats.CandidatePacks,
		OpenedPacks:               stats.OpenedPacks,
		NegativePacks:             stats.NegativePacks,
		TargetHits:                stats.TargetHits,
		LastCandidatePacks:        stats.LastCandidatePacks,
		LastOpenedPacks:           stats.LastOpenedPacks,
		LastNegativePacks:         stats.LastNegativePacks,
		LastTargetHit:             stats.LastTargetHit,
	}

	// Combine the resident state and counters of every open pack reader.
	for _, e := range engines {
		// Accumulate resident bytes and payload transport totals.
		es := e.SnapshotStats()
		snap.ResidentBytes += es.ResidentBytes
		snap.SpanCount += es.SpanCount
		snap.InFlightFetches += es.InFlightFetches
		snap.FetchCount += es.FetchCount
		snap.FetchedBytes += es.FetchedBytes
		snap.RangeRequestCount += es.RangeRequestCount
		snap.RangeResponseBytes += es.RangeResponseBytes

		// Accumulate index-tail and full-response transport totals.
		snap.IndexTailFetchCount += es.IndexTailFetchCount
		snap.IndexTailFetchBytes += es.IndexTailFetchBytes
		snap.IndexTailResponseBytes += es.IndexTailResponseBytes
		snap.FullResponseFallbackCount += es.FullResponseFallbackCount
		snap.FullResponseFallbackBytes += es.FullResponseFallbackBytes
		if snap.LastFullResponseFallback < es.LastFullResponseFallback {
			snap.LastFullResponseFallback = es.LastFullResponseFallback
		}

		// Retain the latest completed transport fetch details.
		if snap.LastFetchAt.Before(es.LastFetchAt) {
			snap.LastFetchAt = es.LastFetchAt
			snap.LastFetchBytes = es.LastFetchBytes
		}

		// Accumulate writeback publication and verification counters.
		snap.PublishedBlocks += es.PublishedBlocks
		snap.WritebackRunning += es.WritebackRunning
		snap.VerifyFailures += es.VerifyFailures
		snap.WritebackCount += es.WritebackCount
		snap.WritebackErrors += es.WritebackErrors

		// Accumulate index cache and remote index load totals.
		snap.IndexDrops += es.IndexDrops
		snap.IndexCacheHits += es.IndexCacheHits
		snap.IndexCacheMisses += es.IndexCacheMisses
		snap.IndexCacheReadErrors += es.IndexCacheReadErrors
		snap.IndexCacheWriteErrors += es.IndexCacheWriteErrors
		snap.RemoteIndexLoads += es.RemoteIndexLoads
		snap.RemoteIndexBytes += es.RemoteIndexBytes
		if snap.LastRemoteIndexBytes < es.LastRemoteIndexBytes {
			snap.LastRemoteIndexBytes = es.LastRemoteIndexBytes
		}
	}
	return snap
}

func summarizeManifestDistribution(entries []*packfile.PackfileEntry) PackfileStoreStats {
	// Return an empty distribution when the manifest contains no packs.
	stats := PackfileStoreStats{}
	if len(entries) == 0 {
		return stats
	}

	// Summarize pack sizes, block counts, and bloom filter risk.
	for i, entry := range entries {
		// Accumulate the pack block count distribution.
		blockCount := entry.GetBlockCount()
		sizeBytes := entry.GetSizeBytes()
		stats.PackBlockCountTotal += blockCount
		stats.PackSizeBytesTotal += sizeBytes
		if i == 0 || blockCount < stats.PackBlockCountMin {
			stats.PackBlockCountMin = blockCount
		}
		if stats.PackBlockCountMax < blockCount {
			stats.PackBlockCountMax = blockCount
		}

		// Retain the smallest and largest manifest pack sizes.
		if i == 0 || sizeBytes < stats.PackSizeBytesMin {
			stats.PackSizeBytesMin = sizeBytes
		}
		if stats.PackSizeBytesMax < sizeBytes {
			stats.PackSizeBytesMax = sizeBytes
		}

		// Count missing and invalid pack bloom filters.
		bf := manifestEntryBloomFilter(entry)
		if bf == nil {
			if len(entry.GetBloomFilter()) == 0 {
				stats.BloomMissingCount++
				continue
			}
			stats.BloomInvalidCount++
			continue
		}

		// Estimate false-positive risk for each valid pack bloom filter.
		stats.BloomFilterCount++
		fp := bloom.EstimateFalsePositiveRate(bf.Cap(), bf.K(), uint(blockCount))
		if stats.BloomMaxFalsePositiveRate < fp {
			stats.BloomMaxFalsePositiveRate = fp
		}
		if fp > bloomFalsePositiveRiskThreshold {
			stats.BloomRiskPackCount++
		}
	}
	return stats
}

func manifestEntryBloomFilter(entry *packfile.PackfileEntry) *bloom.Filter {
	// Require encoded bloom bytes before decoding the pack filter.
	bloomData := entry.GetBloomFilter()
	if len(bloomData) == 0 {
		return nil
	}

	// Decode the manifest bloom record into its lookup filter.
	var pbf bloom.BloomFilter
	if err := pbf.UnmarshalVT(bloomData); err != nil {
		return nil
	}
	return pbf.ToBloomFilter()
}

// SnapshotEngineStats returns per-engine stats keyed by manifest pack id.
func (s *PackfileStore) SnapshotEngineStats() map[string]PackReaderStats {
	// Snapshot the reader registry before collecting per-pack stats.
	s.mtx.Lock()
	engines := make(map[string]*PackReader, len(s.engines))
	maps.Copy(engines, s.engines)
	s.mtx.Unlock()

	// Collect stats from the retained pack readers.
	stats := make(map[string]PackReaderStats, len(engines))
	for id, e := range engines {
		stats[id] = e.SnapshotStats()
	}
	return stats
}
