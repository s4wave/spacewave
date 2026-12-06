package block_gc

import "github.com/s4wave/spacewave/db/block"

// MissingChildrenError is returned when Land or holdEdges encounters one or
// more children that the Volume freed, is freeing, or lacks without a pending
// or peer-held declaration. Nothing is committed when this error is returned.
type MissingChildrenError struct {
	// Keys holds the sorted, distinct block keys of the missing children.
	Keys [][]byte
}

// Error implements error.
func (e *MissingChildrenError) Error() string {
	return "block put references missing or hidden children"
}

// Refs decodes Keys into BlockRefs for callers that re-put or report them.
func (e *MissingChildrenError) Refs() ([]*block.BlockRef, error) {
	refs := make([]*block.BlockRef, 0, len(e.Keys))
	for _, k := range e.Keys {
		ref, _, err := ParseBlockKey(k)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
