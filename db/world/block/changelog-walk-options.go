package world_block

// ChangeLogWalkOptions bounds a changelog walk.
type ChangeLogWalkOptions struct {
	// BeforeSeqno skips entries at or above this seqno without reading their
	// change batches. Zero skips nothing.
	BeforeSeqno uint64
	// AfterSeqno stops the walk before entries at or below this seqno.
	AfterSeqno uint64
}
