package space_unixfs

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// FSCursor projects one space into a lazy filesystem rooted at u/{idx}/so/{soId}.
type FSCursor struct {
	// le is the logger used when opening projected object cursors.
	le *logrus.Entry
	// ws is the world state for the mounted space.
	ws world.WorldState
	// sessionIdx is the projected session index segment.
	sessionIdx uint32
	// sharedObjectID is the projected shared object identifier segment.
	sharedObjectID string
	// path is the projected path from the synthetic root.
	path []string

	// mtx guards proxyCursor.
	mtx sync.Mutex
	// proxyCursor is the lazily-opened object cursor for exact object paths.
	proxyCursor unixfs.FSCursor

	// released indicates if the cursor has been released.
	released atomic.Bool
}

// NewFSCursor constructs a projected cursor rooted at u/{idx}/so/{soId}.
func NewFSCursor(
	le *logrus.Entry,
	ws world.WorldState,
	sessionIdx uint32,
	sharedObjectID string,
) *FSCursor {
	return &FSCursor{
		le:             le,
		ws:             ws,
		sessionIdx:     sessionIdx,
		sharedObjectID: sharedObjectID,
	}
}

// CheckReleased checks if the cursor is released.
func (f *FSCursor) CheckReleased() bool {
	return f.released.Load()
}

// GetProxyCursor returns the mounted object cursor for exact object paths.
func (f *FSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	// Reject a released projected filesystem cursor.
	if f.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}

	// Resolve the exact object mounted at the projected path.
	objectKey, ok, err := f.getMountedObjectKey(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}

	// Reuse the live object cursor.
	cursor, err := f.keepProxyCursor(nil)
	if err != nil || cursor != nil {
		return cursor, err
	}

	// Open the object cursor without the lock, since opening it reads the World.
	opened, err := openObjectCursor(ctx, f.le, f.ws, objectKey)
	if err != nil {
		return nil, err
	}

	// Keep it, unless another caller opened one first or the projection was
	// released meanwhile.
	cursor, err = f.keepProxyCursor(opened)
	if cursor != opened {
		opened.Release()
	}
	return cursor, err
}

// keepProxyCursor returns the live object cursor, keeping opened when there is
// none. opened may be nil. The caller releases opened unless it is returned.
func (f *FSCursor) keepProxyCursor(opened unixfs.FSCursor) (unixfs.FSCursor, error) {
	// Check release under the lock, so Release sees every cursor kept.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.released.Load() {
		return nil, unixfs_errors.ErrReleased
	}
	if f.proxyCursor == nil || f.proxyCursor.CheckReleased() {
		f.proxyCursor = opened
	}
	return f.proxyCursor, nil
}

// AddChangeCb adds a change callback.
func (f *FSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {}

// GetCursorOps returns the synthetic directory ops for the projected cursor.
func (f *FSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	if f.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return &fsCursorOps{cursor: f}, nil
}

// Release releases the cursor and any mounted object cursor.
func (f *FSCursor) Release() {
	// Mark the cursor released once.
	if f.released.Swap(true) {
		return
	}

	// Take the object cursor, then release it without the lock.
	f.mtx.Lock()
	cursor := f.proxyCursor
	f.proxyCursor = nil
	f.mtx.Unlock()
	if cursor != nil {
		cursor.Release()
	}
}

func (f *FSCursor) getName() string {
	if len(f.path) == 0 {
		return ""
	}
	return f.path[len(f.path)-1]
}

func (f *FSCursor) buildChild(name string) *FSCursor {
	path := make([]string, len(f.path)+1)
	copy(path, f.path)
	path[len(path)-1] = name
	return &FSCursor{
		le:             f.le,
		ws:             f.ws,
		sessionIdx:     f.sessionIdx,
		sharedObjectID: f.sharedObjectID,
		path:           path,
	}
}

func (f *FSCursor) getProjectionTail() ([]string, bool) {
	if len(f.path) < 5 {
		return nil, false
	}
	if f.path[0] != "u" || f.path[1] != strconv.FormatUint(uint64(f.sessionIdx), 10) {
		return nil, false
	}
	if f.path[2] != "so" || f.path[3] != f.sharedObjectID || f.path[4] != "-" {
		return nil, false
	}
	return f.path[5:], true
}

func (f *FSCursor) getMountedObjectKey(ctx context.Context) (string, bool, error) {
	// Require an object mount marker at the end of the projected path.
	tail, ok := f.getProjectionTail()
	if !ok || len(tail) == 0 || tail[len(tail)-1] != projectedMountName {
		return "", false, nil
	}

	// Mount the object named by the path preceding the marker.
	objectPath := tail[:len(tail)-1]
	if len(objectPath) == 0 {
		return "", false, nil
	}
	objectKey := strings.Join(objectPath, "/")
	found, err := isProjectedObject(ctx, f.ws, objectKey)
	if err != nil || !found {
		return "", false, err
	}
	return objectKey, true, nil
}

func (f *FSCursor) lookupChild(ctx context.Context, name string) (unixfs.FSCursor, error) {
	// Reject child lookups on a released projected cursor.
	if f.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}

	// Resolve the synthetic session and shared object path segments.
	switch len(f.path) {
	case 0:
		if name != "u" {
			return nil, unixfs_errors.ErrNotExist
		}
		return f.buildChild(name), nil
	case 1:
		if name != strconv.FormatUint(uint64(f.sessionIdx), 10) {
			return nil, unixfs_errors.ErrNotExist
		}
		return f.buildChild(name), nil
	case 2:
		if name != "so" {
			return nil, unixfs_errors.ErrNotExist
		}
		return f.buildChild(name), nil
	case 3:
		if name != f.sharedObjectID {
			return nil, unixfs_errors.ErrNotExist
		}
		return f.buildChild(name), nil
	case 4:
		if name != "-" {
			return nil, unixfs_errors.ErrNotExist
		}
		return f.buildChild(name), nil
	}

	// Keep mounted object contents outside synthetic child lookup.
	_, mounted, err := f.getMountedObjectKey(ctx)
	if err != nil {
		return nil, err
	}
	if mounted {
		return nil, unixfs_errors.ErrNotExist
	}

	// Require the requested child in the projected directory.
	exists, err := f.hasChild(ctx, name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, unixfs_errors.ErrNotExist
	}
	return f.buildChild(name), nil
}

// hasChild reports whether the projected directory has a child named name:
// the mount entry of a projected object, or a segment leading to one.
func (f *FSCursor) hasChild(ctx context.Context, name string) (bool, error) {
	// Require a projected directory path instead of an object mount.
	path, err := f.getDirectoryPath()
	if err != nil {
		return false, err
	}

	// Match the mount entry against the directory's own object.
	if name == projectedMountName {
		if len(path) == 0 {
			return false, nil
		}
		return isProjectedObject(ctx, f.ws, strings.Join(path, "/"))
	}

	// Match any other name against the objects at or below it.
	if name == "" || strings.Contains(name, "/") {
		return false, nil
	}
	return hasProjectedObject(ctx, f.ws, strings.Join(append(slices.Clone(path), name), "/"))
}

// getDirectoryPath returns the World key path of the projected directory, or
// an error when the cursor is not a projected directory.
func (f *FSCursor) getDirectoryPath() ([]string, error) {
	path, ok := f.getProjectionTail()
	if !ok {
		return nil, unixfs_errors.ErrNotExist
	}
	if len(path) != 0 && path[len(path)-1] == projectedMountName {
		return nil, unixfs_errors.ErrNotDirectory
	}
	return path, nil
}

// listChildren returns the sorted child names of the projected directory.
func (f *FSCursor) listChildren(ctx context.Context) ([]string, error) {
	// Require a projected directory path instead of an object mount.
	path, err := f.getDirectoryPath()
	if err != nil {
		return nil, err
	}
	return listProjectedChildren(ctx, f.ws, path)
}

func (f *FSCursor) readdirChildren(ctx context.Context, skip uint64, cb func(ent unixfs.FSCursorDirent) error) error {
	// Reject directory reads on a released projected cursor.
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}

	// Build entries for the synthetic path or projected object directory.
	var dirents []*projectedDirent
	switch len(f.path) {
	case 0:
		dirents = append(dirents, newProjectedDirent("u", unixfs.NewFSCursorNodeType_Dir()))
	case 1:
		dirents = append(dirents, newProjectedDirent(strconv.FormatUint(uint64(f.sessionIdx), 10), unixfs.NewFSCursorNodeType_Dir()))
	case 2:
		dirents = append(dirents, newProjectedDirent("so", unixfs.NewFSCursorNodeType_Dir()))
	case 3:
		dirents = append(dirents, newProjectedDirent(f.sharedObjectID, unixfs.NewFSCursorNodeType_Dir()))
	case 4:
		dirents = append(dirents, newProjectedDirent("-", unixfs.NewFSCursorNodeType_Dir()))
	default:
		names, err := f.listChildren(ctx)
		if err != nil {
			return err
		}
		dirents = buildProjectedDirents(names)
	}

	// Deliver directory entries after the requested skip count.
	for i, dirent := range dirents {
		if uint64(i) < skip {
			continue
		}
		if err := cb(dirent); err != nil {
			return err
		}
	}
	return nil
}

// _ is a type assertion
var _ unixfs.FSCursor = (*FSCursor)(nil)
