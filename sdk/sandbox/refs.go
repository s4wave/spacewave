package s4wave_sandbox

import "github.com/s4wave/spacewave/db/block"

// Invariant: every Hydra block a Sandbox record names is a graph edge of that
// record. Holds and collection keep only what an edge reaches from a held
// root, so a ref field these methods leave out names a block that is dropped
// once the stage that put it is released.

// ApplyBlockRef applies a ref change with a field id.
func (s *Sandbox) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	switch id {
	case 7:
		s.LastCrashLogRef = ptr.Clone()
	case 8:
		s.LastDisplayThumbnailRef = ptr.Clone()
	}
	return nil
}

// GetBlockRefs returns the crash log ref as field 7 and the display thumbnail
// ref as field 8.
func (s *Sandbox) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	return map[uint32]*block.BlockRef{
		7: s.GetLastCrashLogRef(),
		8: s.GetLastDisplayThumbnailRef(),
	}, nil
}

// GetBlockRefCtor returns nil: the crash log and thumbnail are raw bytes.
func (s *Sandbox) GetBlockRefCtor(id uint32) block.Ctor {
	return nil
}

// _ is a type assertion
var _ block.BlockWithRefs = (*Sandbox)(nil)
