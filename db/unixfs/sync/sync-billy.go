package unixfs_sync

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/scrub"
	"github.com/go-git/go-billy/v6"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_scratch "github.com/s4wave/spacewave/db/unixfs/scratch"
)

// CopyBufferSize is the size of each file write, so an upload writes a file
// in extents of this size. A UnixFS file rewrites its last blob block, up to
// blob.DefChunkingMaxSize, on every write, so writes smaller than that block
// rewrite it many times.
const CopyBufferSize = 4 << 20

// modTimeSetter is a BillyFS that can set a file modification time.
// It is the Chtimes method of billy.Change, which go-billy's osfs lacks.
type modTimeSetter interface {
	// Chtimes sets the access and modification times of the named file.
	Chtimes(name string, atime, mtime time.Time) error
}

// permSetter is a disk-backed BillyFS that can set exact permission bits
// without being masked by the process umask.
type permSetter interface {
	// SetPerm sets the permission bits of the named disk file or directory.
	SetPerm(name string, mode fs.FileMode) error
}

// xattrSetter is a BillyFS that can set extended attributes on an entry.
type xattrSetter interface {
	// SetXattrs writes extended attributes onto the named entry.
	SetXattrs(name string, xattrs []unixfs.FSXattr) error
}

// BillyFS has the needed billy filesystem interfaces.
type BillyFS interface {
	billy.Basic
	billy.Dir
}

// ChangeKind classifies a destination file changed by a sync.
type ChangeKind int

const (
	// ChangeWrite rewrote an existing file.
	ChangeWrite ChangeKind = iota
	// ChangeCreate created a file.
	ChangeCreate
	// ChangeRemove removed a file.
	ChangeRemove
)

// ChangeCb observes a destination file after the sync changes it.
// Removing a directory reports each file it contained.
type ChangeCb func(outPath string, kind ChangeKind)

// SyncToBilly recursively synchronizes the contents of the UnixFS to a BillyFS.
//
// Attempts to skip files by checking size and modification time. A written
// file takes the source modification time when the destination can set it.
// The output path does not have to be empty when starting.
// TODO: Node types other than directory, regular file, and symlink are not supported.
func SyncToBilly(
	ctx context.Context,
	bfs BillyFS,
	fsHandle *unixfs.FSHandle,
	deleteMode DeleteMode,
	filterCb FilterCb,
) error {
	return syncToBilly(ctx, bfs, fsHandle, deleteMode, filterCb, false, nil, SyncOptions{})
}

// SyncToScratch adds the contents of the UnixFS to a scratch filesystem. It
// keeps every byte of a link's target, where SyncToBilly cleans it, because
// nothing can follow a link in a scratch filesystem.
func SyncToScratch(ctx context.Context, scratch *unixfs_scratch.FS, fsHandle *unixfs.FSHandle) error {
	return syncToBilly(ctx, scratch, fsHandle, DeleteMode_DeleteMode_NONE, nil, false, nil, SyncOptions{})
}

// SyncToBillyContents compares regular-file bytes even when size and mtime match.
// Unchanged files are left intact so source watchers only observe actual edits.
// changeCb, if set, observes each destination file the sync changes.
func SyncToBillyContents(
	ctx context.Context,
	bfs BillyFS,
	fsHandle *unixfs.FSHandle,
	deleteMode DeleteMode,
	filterCb FilterCb,
	changeCb ChangeCb,
) error {
	return syncToBilly(ctx, bfs, fsHandle, deleteMode, filterCb, true, changeCb, SyncOptions{})
}

// syncToBilly applies the selected deletion policy and content comparison mode.
func syncToBilly(
	ctx context.Context,
	bfs BillyFS,
	fsHandle *unixfs.FSHandle,
	deleteMode DeleteMode,
	filterCb FilterCb,
	compareContents bool,
	changeCb ChangeCb,
	opts SyncOptions,
) error {
	// Skip a released source or a missing destination.
	if fsHandle.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if bfs == nil {
		return nil
	}

	// Stat destination symlinks themselves when the filesystem supports them.
	s := &billySync{
		bfs:                bfs,
		stat:               bfs.Stat,
		filterCb:           filterCb,
		compareContents:    compareContents,
		changeCb:           changeCb,
		preserveXattrs:     opts.PreserveXattrs,
		preserveLinkTarget: opts.PreserveLinkTarget,
	}
	if s.symlink, _ = bfs.(billy.Symlink); s.symlink != nil {
		s.stat = s.symlink.Lstat
	}
	s.chtimes, _ = bfs.(modTimeSetter)
	s.perms, _ = bfs.(permSetter)
	s.xattrs, _ = bfs.(xattrSetter)
	defer s.scrub()

	// Walk the source once per phase of the deletion policy, then tighten
	// read-only directory modes deepest-first after all writes and deletes finish.
	var err error
	switch deleteMode {
	case DeleteMode_DeleteMode_BEFORE:
		if err = s.walk(ctx, fsHandle, true, false); err == nil {
			err = s.walk(ctx, fsHandle, false, true)
		}
	case DeleteMode_DeleteMode_DURING:
		err = s.walk(ctx, fsHandle, true, true)
	case DeleteMode_DeleteMode_AFTER:
		if err = s.walk(ctx, fsHandle, false, true); err == nil {
			err = s.walk(ctx, fsHandle, true, false)
		}
	case DeleteMode_DeleteMode_ONLY:
		err = s.walk(ctx, fsHandle, true, false)
	case DeleteMode_DeleteMode_NONE:
		err = s.walk(ctx, fsHandle, false, true)
	default:
		return errors.Errorf("unknown delete mode: %s", deleteMode.String())
	}
	if err != nil {
		return err
	}
	return s.applyDeferredDirPerms()
}

// billySync is one sync of a UnixFS tree to a BillyFS.
type billySync struct {
	// bfs is the destination.
	bfs BillyFS
	// stat stats a destination path without following a symlink, when bfs
	// supports symlinks.
	stat func(name string) (fs.FileInfo, error)
	// symlink is bfs when it supports symlinks, or nil.
	symlink billy.Symlink
	// chtimes is bfs when it can set modification times, or nil.
	chtimes modTimeSetter
	// perms is bfs when it can set exact disk permission bits, or nil.
	perms permSetter
	// xattrs is bfs when it can set extended attributes, or nil.
	xattrs xattrSetter
	// preserveXattrs enables restoring extended attributes onto disk.
	preserveXattrs bool
	// preserveLinkTarget preserves raw symlink targets without path.Clean.
	preserveLinkTarget bool
	// filterCb selects the paths to sync, or is nil.
	filterCb FilterCb
	// compareContents compares files of equal size and modification time.
	compareContents bool
	// changeCb observes each destination file changed, or is nil.
	changeCb ChangeCb
	// copyBuf and compareBuf hold file contents, reused by every file.
	copyBuf, compareBuf []byte
	// deferredPerms holds read-only directory modes applied deepest-first
	// after all children are written.
	deferredPerms []deferredDirPerm
}

// deferredDirPerm records a read-only directory permission to apply after
// writing the directory's children.
type deferredDirPerm struct {
	// outPath is the destination directory path relative to the sync root.
	outPath string
	// perm is the source directory permission mode without owner write access.
	perm fs.FileMode
}

// syncEntry is a source entry to visit and the paths it syncs between.
type syncEntry struct {
	// handle is the source entry. The walk owns it, except the root's.
	handle *unixfs.FSHandle
	// srcPath is the path in the source, empty at the root.
	srcPath string
	// outPath is the path in the destination.
	outPath string
}

// release releases a handle the walk opened.
func (e syncEntry) release() {
	if e.srcPath != "" {
		e.handle.Release()
	}
}

// scrub clears the file contents the sync held, once after its last file: each
// file overwrites the last, and a buffer is far larger than most files.
func (s *billySync) scrub() {
	scrub.Scrub(s.copyBuf)
	scrub.Scrub(s.compareBuf)
}

// walk visits the source tree at root, removing destination entries the source
// lacks when doDelete is set and writing the source's when doWrite is.
func (s *billySync) walk(ctx context.Context, root *unixfs.FSHandle, doDelete, doWrite bool) error {
	// Track the entries left to visit, releasing them if the walk stops early.
	stack := []syncEntry{{handle: root}}
	defer func() {
		for _, e := range slices.Backward(stack) {
			e.release()
		}
	}()

	// Visit each entry and then its children.
	for len(stack) != 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		children, err := s.visit(ctx, e, doDelete, doWrite)
		e.release()
		stack = append(stack, children...)
		if err != nil {
			return err
		}
	}
	return nil
}

// applyDeferredDirPerms applies recorded read-only directory modes deepest-first.
func (s *billySync) applyDeferredDirPerms() error {
	// Skip chmod when no read-only directories were recorded.
	if len(s.deferredPerms) == 0 || s.perms == nil {
		s.deferredPerms = nil
		return nil
	}

	// Sort deepest paths first so child directories tighten before parents.
	pending := s.deferredPerms
	s.deferredPerms = nil
	slices.SortFunc(pending, func(a, b deferredDirPerm) int {
		if d := cmp.Compare(strings.Count(b.outPath, "/"), strings.Count(a.outPath, "/")); d != 0 {
			return d
		}
		return cmp.Compare(b.outPath, a.outPath)
	})
	for _, item := range pending {
		if err := s.perms.SetPerm(item.outPath, item.perm); err != nil {
			return &fs.PathError{Op: "chmod", Path: item.outPath, Err: err}
		}
	}
	return nil
}

// visit syncs one entry and returns the children left to visit, which the
// caller releases even when visit fails.
func (s *billySync) visit(ctx context.Context, e syncEntry, doDelete, doWrite bool) ([]syncEntry, error) {
	info, err := e.handle.GetFileInfo(ctx)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: e.srcPath, Err: err}
	}

	// A walk that only deletes has nothing to do under a missing destination.
	if !doWrite {
		if _, err := s.stat(e.outPath); isNotExist(err) {
			return nil, nil
		} else if err != nil {
			return nil, &fs.PathError{Op: "stat", Path: e.outPath, Err: err}
		}
	}

	// Sync the entry by its type, ignoring those the destination cannot hold.
	switch mode := info.Mode(); {
	case info.IsDir():
		return s.syncDir(ctx, e, mode.Perm(), doDelete, doWrite)
	case !doWrite:
		return nil, nil
	case mode&fs.ModeSymlink != 0:
		if s.symlink == nil {
			return nil, nil
		}
		return nil, s.syncSymlink(ctx, e)
	case mode.IsRegular():
		return nil, s.syncFile(ctx, e, info)
	default:
		return nil, nil
	}
}

// syncDir syncs a directory itself and returns its children to visit, which the
// caller releases even when syncDir fails.
func (s *billySync) syncDir(ctx context.Context, e syncEntry, perm fs.FileMode, doDelete, doWrite bool) ([]syncEntry, error) {
	// Create the destination in case it does not exist and apply its metadata.
	if doWrite {
		if e.outPath != "" {
			if outInfo, err := s.stat(e.outPath); err == nil {
				if err := s.removeLink(e.outPath, outInfo); err != nil {
					return nil, err
				}
			}
		}
		if err := s.bfs.MkdirAll(e.outPath, perm|0o700); err != nil {
			return nil, &fs.PathError{Op: "mkdir", Path: e.outPath, Err: err}
		}
		if e.outPath != "" && s.perms != nil && perm != 0 {
			if perm&0o200 != 0 {
				if err := s.perms.SetPerm(e.outPath, perm); err != nil {
					return nil, &fs.PathError{Op: "chmod", Path: e.outPath, Err: err}
				}
			} else {
				if err := s.perms.SetPerm(e.outPath, perm|0o700); err != nil {
					return nil, &fs.PathError{Op: "chmod", Path: e.outPath, Err: err}
				}
				s.deferredPerms = append(s.deferredPerms, deferredDirPerm{outPath: e.outPath, perm: perm})
			}
		}
		if err := s.applyXattrs(ctx, e); err != nil {
			return nil, err
		}
	}

	// List the source entries the filter accepts, in name order.
	var names []string
	err := e.handle.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		name := ent.GetName()
		cntu, err := s.accepts(ctx, e.srcPath, name, ent)
		if err == nil && cntu {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: e.outPath, Err: err}
	}
	slices.Sort(names)

	// Remove the destination entries the source lacks.
	if doDelete {
		if err := s.deleteExtra(ctx, e, names); err != nil {
			return nil, err
		}
	}

	// Open the children, skipping any that left the source since the listing.
	children := make([]syncEntry, 0, len(names))
	for _, name := range names {
		child := syncEntry{srcPath: path.Join(e.srcPath, name), outPath: path.Join(e.outPath, name)}
		child.handle, err = e.handle.Lookup(ctx, name)
		if err == unixfs_errors.ErrNotExist {
			continue
		}
		if err != nil {
			return children, &fs.PathError{Op: "lookup", Path: child.srcPath, Err: err}
		}
		children = append(children, child)
	}
	return children, nil
}

// accepts reports whether the filter includes name in the source directory dir.
func (s *billySync) accepts(ctx context.Context, dir, name string, nodeType unixfs.FSCursorNodeType) (bool, error) {
	if s.filterCb == nil {
		return true, nil
	}
	return s.filterCb(ctx, path.Join(dir, name), nodeType)
}

// deleteExtra removes the entries of the destination directory that are not in
// names, which is sorted. Entries the filter rejects are outside the sync.
func (s *billySync) deleteExtra(ctx context.Context, e syncEntry, names []string) error {
	outEntries, err := s.bfs.ReadDir(e.outPath)
	if err != nil {
		return err
	}
	for _, entry := range outEntries {
		// Keep an entry the source has or the filter rejects.
		_, name := path.Split(entry.Name())
		if _, exists := slices.BinarySearch(names, name); exists {
			continue
		}
		if s.filterCb != nil {
			nodeType, err := unixfs.FileModeToNodeType(entry.Type())
			if err != nil {
				return err
			}
			cntu, err := s.accepts(ctx, e.srcPath, name, nodeType)
			if err != nil {
				return err
			}
			if !cntu {
				continue
			}
		}

		// List the files before removing them so each can be reported.
		delPath := path.Join(e.outPath, name)
		var removed []string
		if s.changeCb != nil {
			if removed, err = listBillyFiles(s.bfs, delPath, entry); err != nil {
				return err
			}
		}
		if err := billy_util.RemoveAll(s.bfs, delPath); err != nil {
			return err
		}
		for _, name := range removed {
			s.changeCb(name, ChangeRemove)
		}
	}
	return nil
}

// syncSymlink makes the destination a symlink with the source's target.
func (s *billySync) syncSymlink(ctx context.Context, e syncEntry) error {
	// Read the source target.
	linkPath, linkPathIsAbs, err := e.handle.Readlink(ctx, "")
	if err != nil {
		return &fs.PathError{Op: "readlink", Path: e.srcPath, Err: err}
	}
	target := unixfs.JoinPath(linkPath, linkPathIsAbs)
	if _, ok := s.bfs.(*unixfs_scratch.FS); ok || s.preserveLinkTarget {
		target = unixfs.JoinLinkTarget(linkPath, linkPathIsAbs)
	}

	// Keep a destination symlink that already has the target.
	outInfo, statErr := s.stat(e.outPath)
	if statErr == nil && outInfo.Mode().Type() == fs.ModeSymlink {
		if outTarget, err := s.symlink.Readlink(e.outPath); err == nil && outTarget == target {
			return nil
		}
	}

	// Replace whatever the destination holds.
	if !isNotExist(statErr) {
		if err := s.bfs.Remove(e.outPath); err != nil && !isNotExist(err) {
			return &fs.PathError{Op: "remove", Path: e.outPath, Err: err}
		}
	}

	// The error is already a fs.PathError.
	if err := s.symlink.Symlink(target, e.outPath); err != nil {
		return err
	}
	if err := s.applyXattrs(ctx, e); err != nil {
		return err
	}
	if s.changeCb != nil {
		s.changeCb(e.outPath, writeKind(statErr))
	}
	return nil
}

// removeLink removes the destination entry at name, whose info is info, if it is
// a symlink. Files and directories stay.
func (s *billySync) removeLink(name string, info fs.FileInfo) error {
	if info.Mode().Type() != fs.ModeSymlink {
		return nil
	}
	if err := s.bfs.Remove(name); err != nil && !isNotExist(err) {
		return &fs.PathError{Op: "remove", Path: name, Err: err}
	}
	return nil
}

// syncFile makes the destination a regular file with the source's contents,
// unless its size and modification time say it already is.
func (s *billySync) syncFile(ctx context.Context, e syncEntry, info fs.FileInfo) error {
	// Rewrite a missing file, one of another type, or one of other permissions,
	// which a BillyFS cannot change in place.
	outInfo, statErr := s.stat(e.outPath)
	rewrite := statErr != nil || outInfo.Mode().Type() != 0 || outInfo.Mode().Perm() != info.Mode().Perm()

	// Skip a file of the same size and modification time, which is most likely
	// the same file.
	modTime := info.ModTime()
	if !rewrite && !s.compareContents && outInfo.Size() == info.Size() &&
		!outInfo.ModTime().IsZero() && outInfo.ModTime().Equal(modTime) {
		return nil
	}

	// Replace a symlink, which the open would follow, writing the contents into
	// the link's target and leaving the link.
	if statErr == nil {
		if err := s.removeLink(e.outPath, outInfo); err != nil {
			return err
		}
	}

	// Open the destination, emptied when the whole file is written.
	flags := os.O_RDWR
	if rewrite {
		flags = os.O_CREATE | os.O_TRUNC | os.O_WRONLY
	}
	of, err := s.bfs.OpenFile(e.outPath, flags, info.Mode().Perm())
	if err != nil {
		return &fs.PathError{Op: "openfile", Path: e.outPath, Err: err}
	}

	// Write the whole file, or only the ranges that differ.
	if s.copyBuf == nil {
		s.copyBuf = make([]byte, CopyBufferSize)
	}
	changed := rewrite
	if rewrite {
		err = unixfs_billy.CopyToBillyFSFile(ctx, of, e.handle, s.copyBuf)
	} else {
		if s.compareBuf == nil {
			s.compareBuf = make([]byte, CopyBufferSize)
		}
		changed, err = unixfs_billy.SyncToBillyFSFile(ctx, of, e.handle, s.copyBuf, s.compareBuf)
	}

	// Close the destination, keeping the first error.
	if cerr := of.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return &fs.PathError{Op: "write", Path: e.outPath, Err: err}
	}

	// Restore exact permission bits, extended attributes, and modification time.
	if s.perms != nil && info.Mode().Perm() != 0 {
		if err := s.perms.SetPerm(e.outPath, info.Mode().Perm()); err != nil {
			return &fs.PathError{Op: "chmod", Path: e.outPath, Err: err}
		}
	}
	if err := s.applyXattrs(ctx, e); err != nil {
		return err
	}
	if s.chtimes != nil && (changed || !s.compareContents) {
		if err := s.chtimes.Chtimes(e.outPath, modTime, modTime); err != nil {
			return &fs.PathError{Op: "chtimes", Path: e.outPath, Err: err}
		}
	}
	if changed && s.changeCb != nil {
		s.changeCb(e.outPath, writeKind(statErr))
	}
	return nil
}

// applyXattrs restores extended attributes from the source node when enabled.
func (s *billySync) applyXattrs(ctx context.Context, e syncEntry) error {
	// Skip attribute writes unless opt-in restoration is enabled.
	if !s.preserveXattrs || s.xattrs == nil {
		return nil
	}
	xattrs, err := e.handle.GetXattrs(ctx)
	if err != nil {
		return &fs.PathError{Op: "getxattr", Path: e.srcPath, Err: err}
	}
	if len(xattrs) == 0 {
		return nil
	}
	if err := s.xattrs.SetXattrs(e.outPath, xattrs); err != nil {
		return &fs.PathError{Op: "setxattr", Path: e.outPath, Err: err}
	}
	return nil
}

// isNotExist reports whether err says a destination path does not exist, as a
// disk or a UnixFS destination says it.
func isNotExist(err error) bool {
	return err == unixfs_errors.ErrNotExist || os.IsNotExist(err)
}

// writeKind classifies a destination write by the prior destination stat.
func writeKind(outStatErr error) ChangeKind {
	if outStatErr != nil {
		return ChangeCreate
	}
	return ChangeWrite
}

// listBillyFiles lists the non-directory paths at or under a destination entry.
func listBillyFiles(bfs BillyFS, name string, entry fs.DirEntry) ([]string, error) {
	// Return a file directly or enumerate descendants for removal reporting.
	if !entry.IsDir() {
		return []string{name}, nil
	}
	children, err := bfs.ReadDir(name)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, child := range children {
		_, childName := path.Split(child.Name())
		childFiles, err := listBillyFiles(bfs, path.Join(name, childName), child)
		if err != nil {
			return nil, err
		}
		files = append(files, childFiles...)
	}
	return files, nil
}
