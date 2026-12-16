package block

// UnflushedBlock is a kept block no open Flush stored, as Unflushed reads it.
type UnflushedBlock struct {
	// Kind is the kind its writer tagged it with.
	Kind BlockKind
	// Size is its data length.
	Size int
	// Refs is its complete child list, shared with the store: read only.
	Refs []*BlockRef
	// HeldRefs is its held-only refs, such as cross-bucket roots, shared with
	// the store: read only. They keep their targets live and are not children
	// of the block in this store's graph, so a walk of the pages follows Refs
	// only.
	HeldRefs []*BlockRef
}
