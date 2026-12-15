package kvtx_block_pagetree

import (
	"errors"

	"github.com/s4wave/spacewave/db/kvtx/block/pagetree/wire"
)

var (
	// ErrMalformedPage is returned for a page whose bytes are not the one
	// encoding of a list of entries.
	ErrMalformedPage = wire.ErrMalformedPage
	// ErrMalformedRoot is returned for a root whose page reference, size and
	// height disagree.
	ErrMalformedRoot = errors.New("pagetree: malformed root")
	// ErrUnsortedKeys is returned when a bulk load receives keys that are
	// not strictly ascending.
	ErrUnsortedKeys = errors.New("pagetree: keys are not strictly ascending")
)
