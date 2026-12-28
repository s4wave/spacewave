package store

import "time"

// PackReaderStats describes the current engine state and counters.
type PackReaderStats struct {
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
	// CurrentWindow is the adaptive fetch window size in bytes.
	CurrentWindow int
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
	// IndexLoaded reports whether the pack index is currently loaded.
	IndexLoaded bool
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

type transportStatsProvider interface {
	// SnapshotTransportStats returns a copy of transport fallback counters.
	SnapshotTransportStats() TransportStats
}

// SnapshotStats returns a snapshot of engine state and counters.
func (e *PackReader) SnapshotStats() PackReaderStats {
	var snap PackReaderStats
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Snapshot resident byte coverage and payload transport totals.
		snap.ResidentBytes = e.residentBytes
		snap.SpanCount = len(e.spans)
		snap.InFlightFetches = len(e.loading)
		snap.FetchCount = e.fetchCount
		snap.FetchedBytes = e.fetchBytes
		snap.RangeRequestCount = e.fetchCount
		snap.RangeResponseBytes = e.rangeResponseBytes

		// Snapshot index-tail transport totals.
		snap.IndexTailFetchCount = e.indexTailFetchCount
		snap.IndexTailFetchBytes = e.indexTailFetchBytes
		snap.IndexTailResponseBytes = e.indexTailResponseBytes

		// Include full-response fallback overhead reported by the transport.
		if provider, ok := e.transport.(transportStatsProvider); ok {
			transport := provider.SnapshotTransportStats()
			snap.FullResponseFallbackCount = transport.FullResponseFallbackCount
			snap.FullResponseFallbackBytes = transport.FullResponseFallbackBytes
			snap.LastFullResponseFallback = transport.LastFullResponseFallback
		}

		// Snapshot adaptive transport settings and writeback activity.
		snap.LastFetchAt = e.lastFetchAt
		snap.LastFetchBytes = e.lastFetchBytes
		snap.CurrentWindow = e.currentWindow
		snap.PublishedBlocks = len(e.published)
		snap.WritebackRunning = e.writebackRunning
		snap.VerifyFailures = e.verifyFailures
		snap.WritebackCount = e.writebackCount
		snap.WritebackErrors = e.writebackErrors

		// Snapshot index availability and cache outcomes.
		snap.IndexLoaded = e.indexLoaded
		snap.IndexDrops = e.indexDrops
		snap.IndexCacheHits = e.indexCacheHits
		snap.IndexCacheMisses = e.indexCacheMisses
		snap.IndexCacheReadErrors = e.indexCacheReadErrors
		snap.IndexCacheWriteErrors = e.indexCacheWriteErrors

		// Snapshot remote index load counts and byte usage.
		snap.RemoteIndexLoads = e.remoteIndexLoads
		snap.RemoteIndexBytes = e.remoteIndexBytes
		snap.LastRemoteIndexBytes = e.lastRemoteIndexBytes
	})
	return snap
}
