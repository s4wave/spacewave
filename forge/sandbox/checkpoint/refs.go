package forge_sandbox_checkpoint

import (
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
)

// Invariant: every Hydra block a checkpoint record names is a graph edge of
// that record. Holds and collection keep only what an edge reaches from a held
// root, so a ref field these methods leave out names a block that is dropped
// once the stage that put it is released. A single ref uses its proto field
// number; entry i of a repeated chunk list uses chunkRefID(field, i).

// chunkRefShift separates a chunk ref's field number from its chunk index.
const chunkRefShift = 24

// chunkRefID is the ref id of chunk idx of the chunk list at field.
func chunkRefID(field uint32, idx int) uint32 {
	return field<<chunkRefShift | uint32(idx) //nolint:gosec
}

// chunkRefIndex returns the chunk index of id within the chunk list at field
// of n chunks, or false when id identifies no chunk of that list.
func chunkRefIndex(id, field uint32, n int) (int, bool) {
	if id>>chunkRefShift != field {
		return 0, false
	}
	idx := int(id & (1<<chunkRefShift - 1))
	return idx, idx < n
}

// addChunkRefs adds the ref of every chunk in chunks to m under field.
func addChunkRefs(m map[uint32]*block.BlockRef, field uint32, chunks []*VmStateChunk) {
	for i, chunk := range chunks {
		m[chunkRefID(field, i)] = chunk.GetBlockRef()
	}
}

// ApplyBlockRef applies a ref change with a field id.
func (m *VmStateManifest) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	if idx, ok := chunkRefIndex(id, 5, len(m.GetChunks())); ok && m.Chunks[idx] != nil {
		m.Chunks[idx].BlockRef = ptr.Clone()
	}
	return nil
}

// GetBlockRefs returns chunk i's compressed block as chunkRefID(5, i).
func (m *VmStateManifest) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	refs := make(map[uint32]*block.BlockRef, len(m.GetChunks()))
	addChunkRefs(refs, 5, m.GetChunks())
	return refs, nil
}

// GetBlockRefCtor returns nil: each chunk is raw compressed bytes.
func (m *VmStateManifest) GetBlockRefCtor(id uint32) block.Ctor {
	return nil
}

// ApplyBlockRef applies a ref change with a field id.
func (c *SandboxCheckpoint) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	// Apply a single ref field by its proto field number.
	switch id {
	case 4:
		c.OverlayRootRef = ptr.Clone()
		return nil
	case 5:
		c.VmStateManifestRef = ptr.Clone()
		return nil
	case 9:
		c.ThumbnailRef = ptr.Clone()
		return nil
	}

	// Apply a chunk ref of the inline VmStateManifest at field 6.
	inline := c.GetVmStateManifest()
	if idx, ok := chunkRefIndex(id, 6, len(inline.GetChunks())); ok && inline.Chunks[idx] != nil {
		inline.Chunks[idx].BlockRef = ptr.Clone()
	}
	return nil
}

// GetBlockRefs returns the overlay root as field 4, the manifest block as
// field 5, the thumbnail as field 9, and chunk i of the inline manifest as
// chunkRefID(6, i).
func (c *SandboxCheckpoint) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	// List the single ref fields by their proto field numbers.
	inline := c.GetVmStateManifest().GetChunks()
	refs := make(map[uint32]*block.BlockRef, 3+len(inline))
	refs[4] = c.GetOverlayRootRef()
	refs[5] = c.GetVmStateManifestRef()
	refs[9] = c.GetThumbnailRef()

	// List the chunks of the inline VmStateManifest.
	addChunkRefs(refs, 6, inline)
	return refs, nil
}

// GetBlockRefCtor returns the FSNode constructor for the overlay root and the
// VmStateManifest constructor for the manifest block. Thumbnails and chunks
// are raw bytes.
func (c *SandboxCheckpoint) GetBlockRefCtor(id uint32) block.Ctor {
	switch id {
	case 4:
		return unixfs_block.NewFSNodeBlock
	case 5:
		return func() block.Block { return &VmStateManifest{} }
	}
	return nil
}

// _ is a type assertion
var (
	_ block.BlockWithRefs = (*VmStateManifest)(nil)
	_ block.BlockWithRefs = (*SandboxCheckpoint)(nil)
)
