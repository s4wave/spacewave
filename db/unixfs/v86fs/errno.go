package unixfs_v86fs

import (
	"context"
	"io"
	"io/fs"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// ATTR_* valid mask bits (matching Linux kernel).
const (
	attrMode = 1
	attrSize = 8
)

// DT_* types (matching Linux dirent.h).
const (
	dtDir = 4
	dtReg = 8
	dtLnk = 10
)

// S_IF* mode bits (matching Linux stat.h).
const (
	sIFDIR = 0o040000
	sIFREG = 0o100000
	sIFLNK = 0o120000
)

// errno values (matching Linux errno.h).
const (
	enoent    = 2
	eio       = 5
	eexist    = 17
	exdev     = 18
	enotdir   = 20
	einval    = 22
	erofs     = 30
	enosys    = 38
	enotempty = 39
)

// errnoFromError maps a Go error to a v86fs errno value.
func errnoFromError(err error) uint32 {
	// Map nil and known filesystem errors to their errno values.
	if err == nil {
		return 0
	}
	if errors.Is(err, unixfs_errors.ErrNotExist) || errors.Is(err, fs.ErrNotExist) {
		return enoent
	}
	if errors.Is(err, unixfs_errors.ErrExist) || errors.Is(err, fs.ErrExist) {
		return eexist
	}

	// Map errors about the kind of entry and the mount.
	if errors.Is(err, unixfs_errors.ErrNotDirectory) {
		return enotdir
	}
	if errors.Is(err, unixfs_errors.ErrNotEmpty) {
		return enotempty
	}
	if errors.Is(err, unixfs_errors.ErrCrossFsRename) {
		return exdev
	}
	if errors.Is(err, unixfs_errors.ErrReadOnly) {
		return erofs
	}
	if errors.Is(err, fs.ErrInvalid) {
		return einval
	}
	if errors.Is(err, io.EOF) {
		return 0
	}
	return enosys
}

// nodeTypeToMode converts an FSCursorNodeType to S_IF* mode bits.
func nodeTypeToMode(nt interface {
	GetIsDirectory() bool
	GetIsFile() bool
	GetIsSymlink() bool
},
) uint32 {
	if nt == nil {
		return sIFREG
	}
	if nt.GetIsDirectory() {
		return sIFDIR
	}
	if nt.GetIsSymlink() {
		return sIFLNK
	}
	return sIFREG
}

// nodeTypeToDtType converts an FSCursorDirent to a DT_* type.
func nodeTypeToDtType(ent interface {
	GetIsDirectory() bool
	GetIsSymlink() bool
},
) uint32 {
	if ent.GetIsDirectory() {
		return dtDir
	}
	if ent.GetIsSymlink() {
		return dtLnk
	}
	return dtReg
}

// getNodeMode returns the combined S_IF* mode and permission bits for an FSHandle.
func getNodeMode(ctx context.Context, h *unixfs.FSHandle) (uint32, error) {

	// Read the node type and permissions from the handle.
	nodeType, err := h.GetNodeType(ctx)
	if err != nil {
		return 0, err
	}
	mode := nodeTypeToMode(nodeType)
	perm, err := h.GetPermissions(ctx)
	if err != nil {
		return 0, err
	}

	// The S_IF* type comes from GetNodeType. Mask the FSHandle FileMode to
	// its permission bits so Go's high type flags (fs.ModeDir = 1<<31,
	// ModeSymlink, ...) never leak into the wire mode. A polluted root mode
	// wedges the guest v86fs mount before it issues the first LOOKUP.
	return mode | uint32(perm.Perm()), nil
}
