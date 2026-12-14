package fuse

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/background"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/sirupsen/logrus"
)

// treeFillKeyPrefix prefixes the background job key of a whole-tree fill.
const treeFillKeyPrefix = "unixfs/fuse/tree-fill/"

// treeFillChunk is the size of one file read of a whole-tree fill.
// Cancellation takes effect between chunks.
const treeFillChunk = 256 << 10

// TreeFill describes the whole-tree fill of a read-only mount: after the
// mount's ordered prefetch list, a background job reads every directory and
// file of the mounted tree, so later reads find its blocks in the local cache.
type TreeFill struct {
	// Key identifies the pinned tree the mount serves, for example its block
	// store and root block ref. Mounts of one key on one bus share one fill, so
	// a key must name the same unchanging tree for every mount.
	Key string
	// Open opens the root of the mounted tree reading its blocks with ctx. The
	// fill calls it with a background context, so its reads yield to the
	// mount's foreground reads. It must not read through the mount's own
	// handle, whose cursor reads with the mount's context.
	Open func(ctx context.Context) (*unixfs.FSHandle, error)
	// Prefetch reads the mount's ordered prefetch list with the mount's
	// context. Nil when the mount has none. The fill registers once it
	// returns, so the fill never competes with the list.
	Prefetch func(ctx context.Context) error
}

// TreeFillKey returns the background job key of the whole-tree fill of the
// tree named key.
func TreeFillKey(key string) string {
	return treeFillKeyPrefix + key
}

// StartTreeFill runs the prefetch list of fill, then registers its whole-tree
// fill on b until ctx ends, without delaying the caller. The fill needs the
// background controller factory on b. It returns a channel closed once the
// prefetch has returned and the registration is released, or nil when fill
// has no key or no Open function, or b is nil.
func StartTreeFill(ctx context.Context, le *logrus.Entry, b bus.Bus, fill *TreeFill) <-chan struct{} {
	// Fill only a tree the caller can name and open.
	if b == nil || fill == nil || fill.Key == "" || fill.Open == nil {
		return nil
	}

	// Prefetch and hold the fill until ctx ends.
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := holdTreeFill(ctx, le, b, fill); err != nil && ctx.Err() == nil {
			le.WithError(err).Warn("unable to start the whole-tree fill")
		}
	}()
	return done
}

// holdTreeFill reads the prefetch list of fill, then registers the fill and
// keeps it registered until ctx ends.
func holdTreeFill(ctx context.Context, le *logrus.Entry, b bus.Bus, fill *TreeFill) error {
	// Read the ordered prefetch list first. A failed list still fills the
	// tree, which reads every block the list names.
	if fill.Prefetch != nil {
		if err := fill.Prefetch(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			le.WithError(err).Warn("the prefetch list failed, filling the tree anyway")
		}
	}

	// Offer this mount's tree to the shared fill while it is registered.
	unregister := treeFillMounts.add(b, fill)
	defer unregister()

	// Register the job, shared with every mount of the same tree, until ctx
	// ends.
	release, err := background.ExAddJob(ctx, b, TreeFillKey(fill.Key), func(ctx context.Context) error {
		return runTreeFill(ctx, le, b, fill.Key)
	})
	if err != nil {
		return err
	}
	<-ctx.Done()
	release()
	return nil
}

// runTreeFill is one attempt of the fill of the tree key. ctx carries the
// background read class, so the store yields its fetches to foreground reads.
func runTreeFill(ctx context.Context, le *logrus.Entry, b bus.Bus, key string) error {
	// Open the tree through a mount still registered for it. With none
	// registered, nothing reads the tree and there is nothing to fill.
	fill := treeFillMounts.first(b, key)
	if fill == nil {
		return nil
	}
	root, err := fill.Open(ctx)
	if err != nil {
		return errors.Wrap(err, "open the mounted tree")
	}
	defer root.Release()

	// Read every directory and file of the tree.
	start := time.Now()
	stats := &treeFillStats{}
	if err := stats.walkDir(ctx, root); err != nil {
		return errors.Wrap(err, "fill the mounted tree")
	}

	// Report what the fill read and how long it took.
	le.WithFields(logrus.Fields{
		"dirs":  stats.dirs,
		"files": stats.files,
		"links": stats.links,
		"bytes": stats.bytes,
		"dur":   time.Since(start).String(),
	}).Debug("filled the mounted tree")
	return nil
}

// treeFillStats counts what one fill attempt read, and holds its read buffer.
type treeFillStats struct {
	// dirs counts the directories listed.
	dirs int
	// files counts the files read.
	files int
	// links counts the symbolic links read.
	links int
	// bytes counts the file bytes read.
	bytes int64
	// buf is the chunk buffer shared by the file reads.
	buf []byte
}

// walkDir lists dir and reads each node under it.
func (s *treeFillStats) walkDir(ctx context.Context, dir *unixfs.FSHandle) error {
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

// visit reads the node name in dir: its metadata, then the contents of a
// file, the target of a link, or the entries of a directory.
func (s *treeFillStats) visit(ctx context.Context, dir *unixfs.FSHandle, name string) error {
	// Open the entry and read its metadata, as a listing does.
	child, err := dir.Lookup(ctx, name)
	if errors.Is(err, unixfs_errors.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer child.Release()
	if _, err := child.GetFileInfo(ctx); err != nil {
		return err
	}

	// Read the node's contents by its type.
	nodeType, err := child.GetNodeType(ctx)
	if err != nil {
		return err
	}
	switch {
	case nodeType.GetIsDirectory():
		return s.walkDir(ctx, child)
	case nodeType.GetIsFile():
		return s.readFile(ctx, child)
	case nodeType.GetIsSymlink():
		s.links++
		_, _, err := child.Readlink(ctx, "")
		return err
	}
	return nil
}

// readFile reads the file h in chunks, stopping as soon as ctx ends.
func (s *treeFillStats) readFile(ctx context.Context, h *unixfs.FSHandle) error {
	// Size the shared chunk buffer.
	size, err := h.GetSize(ctx)
	if err != nil {
		return err
	}
	if s.buf == nil {
		s.buf = make([]byte, treeFillChunk)
	}

	// Read the file up to its size.
	for off := int64(0); off < int64(size); { //nolint:gosec // file sizes fit in an int64.
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := h.ReadAt(ctx, off, s.buf)
		off += n
		s.bytes += n
		if err == io.EOF || (err == nil && n == 0) {
			break
		}
		if err != nil {
			return err
		}
	}
	s.files++
	return nil
}

// treeFillTableKey identifies the fill of one tree on one bus.
type treeFillTableKey struct {
	// b is the bus the fill runs on.
	b bus.Bus
	// key names the tree.
	key string
}

// treeFillTable holds the mounts registered for each fill, so a fill shared
// by several mounts opens its tree through one that is still registered.
type treeFillTable struct {
	// mtx guards entries.
	mtx sync.Mutex
	// entries lists the registered mounts of each fill in registration order.
	entries map[treeFillTableKey][]*TreeFill
}

// treeFillMounts is the process-wide table of mounts with a registered fill.
var treeFillMounts = &treeFillTable{entries: make(map[treeFillTableKey][]*TreeFill)}

// add registers fill on b and returns the function that removes it.
func (t *treeFillTable) add(b bus.Bus, fill *TreeFill) func() {
	// Append the mount to its fill's entry.
	k := treeFillTableKey{b: b, key: fill.Key}
	t.mtx.Lock()
	t.entries[k] = append(t.entries[k], fill)
	t.mtx.Unlock()

	// Remove exactly this registration once.
	var once sync.Once
	return func() {
		once.Do(func() { t.remove(k, fill) })
	}
}

// remove drops the registration fill of the fill k, and the entry once empty.
func (t *treeFillTable) remove(k treeFillTableKey, fill *TreeFill) {
	// Lock the table for the edit.
	t.mtx.Lock()
	defer t.mtx.Unlock()

	// Cut the registration out of the entry.
	fills := t.entries[k]
	for i, f := range fills {
		if f == fill {
			fills = append(fills[:i:i], fills[i+1:]...)
			break
		}
	}

	// Store the entry, or drop it when no mount remains.
	if len(fills) == 0 {
		delete(t.entries, k)
		return
	}
	t.entries[k] = fills
}

// first returns the earliest mount still registered for the tree key on b,
// or nil.
func (t *treeFillTable) first(b bus.Bus, key string) *TreeFill {
	// Read the entry under the table lock.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if fills := t.entries[treeFillTableKey{b: b, key: key}]; len(fills) != 0 {
		return fills[0]
	}
	return nil
}

// count returns the mounts registered for the tree key on b.
func (t *treeFillTable) count(b bus.Bus, key string) int {
	t.mtx.Lock()
	defer t.mtx.Unlock()
	return len(t.entries[treeFillTableKey{b: b, key: key}])
}
