package wasivm_plugin

import (
	"context"
	"path"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/background"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// rootfsFillPrograms are the programs a fill reads after the directory tree:
// the shells and common tools a person starts first. The WasiVM programs are
// statically linked WebAssembly modules, so they load no shared libraries.
// Missing paths are skipped.
var rootfsFillPrograms = []string{
	"/bin/sh",
	"/bin/busybox",
	"/usr/bin/busybox",
	"/bin/ls",
	"/bin/cat",
	"/bin/ps",
	"/sbin/init",
	"/usr/bin/env",
	"/usr/bin/top",
	"/usr/bin/htop",
	"/usr/bin/vi",
	"/usr/bin/less",
}

// rootfsFillChunk is the size of one program read of a fill. Cancellation
// takes effect between chunks.
const rootfsFillChunk = 256 << 10

// rootfsFillMaxLinks bounds the symbolic links a fill follows for one path.
const rootfsFillMaxLinks = 8

// rootfsFillKey returns the background job key of the fill of the root
// filesystem whose root block is rootRef in the CDN Space spaceID. Every VM
// booting that root shares the job.
func rootfsFillKey(spaceID string, rootRef *block.BlockRef) string {
	return "wasivm/rootfs-fill/" + spaceID + "/" + rootRef.MarshalString()
}

// rootfsFill fills the shared CDN mount of a root filesystem in the
// background: it walks the directory tree, reading each node as a long
// listing does, then reads the common programs.
type rootfsFill struct {
	// le is the logger.
	le *logrus.Entry
	// b is the bus the mount and the job live on.
	b bus.Bus
	// mounts holds the shared CDN mount the fill reads through.
	mounts *cdnMounts
	// spaceID is the CDN Space holding the root filesystem.
	spaceID string
	// key is the root filesystem object in the CDN Space.
	key string
}

// startRootfsFill registers the background fill of the published root
// filesystem src for the length of ctx, without delaying the caller. It
// returns a channel closed once the registration is released, or nil when src
// lives in the VM's own Space or no bus is set.
func startRootfsFill(ctx context.Context, le *logrus.Entry, b bus.Bus, mounts *cdnMounts, src *rootfsSource) <-chan struct{} {
	// Fill only a published image read through a shared CDN mount.
	if src.mount == nil || b == nil {
		return nil
	}
	f := &rootfsFill{le: le, b: b, mounts: mounts, spaceID: src.mount.key.spaceID, key: src.key}

	// Hold the job until ctx ends.
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := f.hold(ctx); err != nil && ctx.Err() == nil {
			le.WithError(err).Warn("unable to start the root filesystem fill")
		}
	}()
	return done
}

// hold registers the fill under the root block of the root filesystem and
// keeps it registered until ctx ends.
func (f *rootfsFill) hold(ctx context.Context) error {
	// Find the root block the root filesystem has in the shared mount.
	rootRef, err := f.rootRef(block.WithBackground(ctx))
	if err != nil {
		return err
	}

	// Register the job, shared with every VM on the same root, until ctx ends.
	release, err := background.ExAddJob(ctx, f.b, rootfsFillKey(f.spaceID, rootRef), f.run)
	if err != nil {
		return err
	}
	<-ctx.Done()
	release()
	return nil
}

// rootRef returns the root block of the root filesystem object in the shared
// mount, which pins the head it mounted.
func (f *rootfsFill) rootRef(ctx context.Context) (*block.BlockRef, error) {
	// Hold the shared mount while reading.
	m, ok := f.mounts.acquireExisting(f.b, f.spaceID)
	if !ok {
		return nil, errors.Errorf("the CDN Space %s is not mounted", f.spaceID)
	}
	defer f.mounts.release(m)

	// Read the root filesystem object's root reference.
	objState, found, err := m.world.GetObject(ctx, f.key)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.Errorf("root filesystem %s not found", f.key)
	}
	ref, _, err := objState.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	if ref.GetRootRef().GetEmpty() {
		return nil, errors.Errorf("root filesystem %s is empty", f.key)
	}
	return ref.GetRootRef(), nil
}

// run is one attempt of the fill. ctx carries the background read class, so
// its CDN fetches yield to the VMs' foreground reads.
func (f *rootfsFill) run(ctx context.Context) error {
	// Read through the mount the VMs share. With none mounted, no VM reads
	// this root filesystem and there is nothing to fill.
	m, ok := f.mounts.acquireExisting(f.b, f.spaceID)
	if !ok {
		return nil
	}
	defer f.mounts.release(m)

	// Open the root filesystem.
	fsType, _, err := unixfs_world.LookupFsType(ctx, m.world, f.key)
	if err != nil {
		return err
	}
	root, err := unixfs.NewFSHandle(unixfs_world.NewFSCursorWithContext(ctx, f.le, m.world, f.key, fsType, nil, false))
	if err != nil {
		return err
	}
	defer root.Release()

	// Walk the directory tree, then read the common programs.
	start := time.Now()
	stats := &rootfsFillStats{}
	if err := stats.walkDir(ctx, root); err != nil {
		return errors.Wrap(err, "walk the directory tree")
	}
	walked := time.Since(start)
	for _, p := range rootfsFillPrograms {
		if err := stats.readProgram(ctx, root, p); err != nil {
			return errors.Wrapf(err, "read %s", p)
		}
	}

	// Report what the fill read and how long it took.
	f.le.WithFields(logrus.Fields{
		"dirs":      stats.dirs,
		"entries":   stats.entries,
		"programs":  stats.programs,
		"bytes":     stats.bytes,
		"walk-dur":  walked.String(),
		"total-dur": time.Since(start).String(),
	}).Debug("filled the root filesystem")
	return nil
}

// rootfsFillStats counts what one fill attempt read.
type rootfsFillStats struct {
	// dirs counts the directories listed.
	dirs int
	// entries counts the nodes read.
	entries int
	// programs counts the programs read.
	programs int
	// bytes counts the program bytes read.
	bytes int64
}

// walkDir lists dir and reads each node under it.
func (s *rootfsFillStats) walkDir(ctx context.Context, dir *unixfs.FSHandle) error {
	// List the directory's entries.
	var names []string
	err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		names = append(names, ent.GetName())
		return nil
	})
	if err != nil {
		return err
	}
	s.dirs++

	// Read each entry, stopping as soon as ctx ends.
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.visit(ctx, dir, name); err != nil {
			return err
		}
	}
	return nil
}

// visit reads the node name in dir as a long listing does, descending into a
// directory. Symbolic links are not followed.
func (s *rootfsFillStats) visit(ctx context.Context, dir *unixfs.FSHandle, name string) error {
	// Open the entry.
	child, err := dir.Lookup(ctx, name)
	if isMissingPath(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer child.Release()
	s.entries++

	// Descend into a directory, or read the node's metadata.
	nodeType, err := child.GetNodeType(ctx)
	if err != nil {
		return err
	}
	if nodeType.GetIsDirectory() {
		return s.walkDir(ctx, child)
	}
	_, err = child.GetFileInfo(ctx)
	return err
}

// readProgram reads the program at p, following its symbolic links. A missing
// path or one that is not a file is skipped.
func (s *rootfsFillStats) readProgram(ctx context.Context, root *unixfs.FSHandle, p string) error {
	// Open the program file.
	h, err := resolveFile(ctx, root, p)
	if err != nil || h == nil {
		return err
	}
	defer h.Release()

	// Read it in chunks, stopping as soon as ctx ends.
	size, err := h.GetSize(ctx)
	if err != nil {
		return err
	}
	buf := make([]byte, min(size, rootfsFillChunk))
	for off := int64(0); off < int64(size); { //nolint:gosec // file sizes fit in an int64.
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := h.ReadAt(ctx, off, buf)
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
		off += n
		s.bytes += n
	}
	s.programs++
	return nil
}

// resolveFile opens the regular file at p under root, following symbolic
// links. It returns nil when p is missing, is not a file, or follows too many
// links.
func resolveFile(ctx context.Context, root *unixfs.FSHandle, p string) (*unixfs.FSHandle, error) {
	for range rootfsFillMaxLinks {
		// Open the entry, skipping a missing path.
		dirPath, name := path.Split(path.Clean("/" + p))
		h, _, err := root.LookupPath(ctx, path.Join(dirPath, name))
		if isMissingPath(err) {
			if h != nil {
				h.Release()
			}
			return nil, nil
		}
		if err != nil {
			if h != nil {
				h.Release()
			}
			return nil, err
		}

		// Return a regular file and skip anything but a symbolic link.
		nodeType, err := h.GetNodeType(ctx)
		if err != nil || nodeType.GetIsFile() {
			if err != nil {
				h.Release()
				return nil, err
			}
			return h, nil
		}
		if !nodeType.GetIsSymlink() {
			h.Release()
			return nil, nil
		}

		// Follow the link from its directory, or from the root when absolute.
		target, absolute, err := h.Readlink(ctx, "")
		h.Release()
		if err != nil {
			return nil, err
		}
		if absolute {
			p = path.Join(append([]string{"/"}, target...)...)
		} else {
			p = path.Join(append([]string{dirPath}, target...)...)
		}
	}
	return nil, nil
}

// isMissingPath reports whether err means a path does not name a node.
func isMissingPath(err error) bool {
	return errors.Is(err, unixfs_errors.ErrNotExist) || errors.Is(err, unixfs_errors.ErrNotDirectory)
}
