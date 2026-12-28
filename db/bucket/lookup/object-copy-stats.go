package bucket_lookup

// ObjectCopyStats contains logical source accounting for one object copy.
// BlocksSeen and LogicalSourceBytes count each eligible source block once before
// destination deduplication. Sub-blocks, empty refs, and missing blocks are not
// logical copy candidates.
type ObjectCopyStats struct {
	// BlocksSeen counts eligible source blocks inspected once.
	BlocksSeen int64
	// BlocksCopied counts source blocks copied to the destination.
	BlocksCopied int64
	// BlocksExisting counts source blocks already present at the destination.
	BlocksExisting int64
	// BlocksWritten counts blocks written to the destination.
	BlocksWritten int64
	// BlocksDeduped counts source blocks deduplicated against prior writes.
	BlocksDeduped int64
	// SubtreesSkipped counts subtrees skipped because the destination held them.
	SubtreesSkipped int64
	// LogicalSourceBytes sums eligible source block sizes before deduplication.
	LogicalSourceBytes int64
	// DestinationDurableBytes is non-zero only when the destination durability fence can account for bytes.
	DestinationDurableBytes int64
	// DestinationDurableBytesKnown distinguishes an unavailable fence from a zero-byte copy.
	DestinationDurableBytesKnown bool
	// DemandReadCount counts demand reads performed during the copy.
	DemandReadCount int64
	// DemandReadBytes sums bytes fetched by demand reads during the copy.
	DemandReadBytes int64
}

// ObjectCopyProgress receives monotonic copy accounting snapshots. Callbacks are
// serialized even when the copy runs with concurrent block workers.
type ObjectCopyProgress func(ObjectCopyStats) error
