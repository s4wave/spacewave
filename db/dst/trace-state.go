package dst

// TraceState is one abstract state projection matching DSTDurability.tla.
type TraceState struct {
	// Seq is the monotonic write sequence number (and latest block ID).
	Seq int
	// Durable is the highest sequence confirmed flushed durably to disk.
	Durable int
	// Live lists block IDs currently stored with intact bytes and GC lists.
	Live []int
	// Pinned lists block IDs transitively reachable from held named roots.
	Pinned []int
	// DurableBlocks lists block IDs present as of the last durable flush.
	DurableBlocks []int
	// MustKeepPinned lists durably pinned blocks not unpinned since last flush.
	MustKeepPinned []int
	// MayBePinned lists blocks pinned at any point since the last durable flush.
	MayBePinned []int
	// Reclaimed lists block IDs freed by block_gc.Collector.
	Reclaimed []int
	// Crashed is true between an injected storage fault and reopen recovery.
	Crashed bool
	// GCInFlight is true when a crash interrupted an active GC free sweep.
	GCInFlight bool
}
