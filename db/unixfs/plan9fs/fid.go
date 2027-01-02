package plan9fs

import (
	"errors"

	"github.com/s4wave/spacewave/db/unixfs"
)

// errBadFid is returned when a fid is not found.
var errBadFid = errors.New("fid not found")

// errFidInUse is returned when a fid is already in use.
var errFidInUse = errors.New("fid already in use")

// Fid is an active 9p file identifier bound to an FSHandle.
type Fid struct {
	// id is the client's identifier for the fid.
	id uint32
	// handle is the file or directory the fid names.
	handle *unixfs.FSHandle
	// qidPath is the QID path reported for handle.
	qidPath uint64
	// uid is the user that attached.
	uid uint32
	// opened is set once the fid was opened.
	opened bool
}
