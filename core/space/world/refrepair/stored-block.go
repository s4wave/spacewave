//go:build !js

package refrepair

import "github.com/s4wave/spacewave/db/block"

// StoredBlock describes a listless block without decoding its type.
type StoredBlock struct {
	// Ref addresses the stored block.
	Ref *block.BlockRef
	// Size is the number of stored bytes.
	Size uint64
}
