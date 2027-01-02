// Package ncdu implements an interactive ncdu-style disk-usage explorer and
// state machine for Spacewave UnixFS trees.
package ncdu

import (
	"context"
	"path"
	"sync"
	"time"
)

// DirEntry describes one immediate child returned by DirReader.ReadDir.
type DirEntry struct {
	// Name is the entry's base name.
	Name string
	// IsDir reports whether the entry is a directory.
	IsDir bool
	// IsSymlink reports whether the entry is a symbolic link.
	IsSymlink bool
	// Size is the file payload size in bytes (0 for directories).
	Size uint64
	// ModTime is the entry's modification time.
	ModTime time.Time
	// Mode is the entry's Unix mode bits.
	Mode uint32
}

// DirReader abstracts directory listing and optional deletion over either an
// in-process World UnixFS handle or a remote FSHandleResourceService client.
type DirReader interface {
	// ReadDir lists the immediate children of relPath ("" for root).
	ReadDir(ctx context.Context, relPath string) ([]DirEntry, error)
	// Remove deletes name from parentPath ("" for root). Returns an error if
	// deletion is unsupported or fails.
	Remove(ctx context.Context, parentPath, name string) error
}

// Node represents one file, directory, or symlink in the scanned UnixFS tree.
type Node struct {
	// Name is the base name (empty for the root node).
	Name string
	// Path is the slash-separated path relative to the root (empty for root).
	Path string
	// IsDir reports whether this node is a directory.
	IsDir bool
	// IsSymlink reports whether this node is a symbolic link.
	IsSymlink bool
	// Size is the node's own byte size (0 for directories).
	Size uint64
	// TotalSize is the recursive byte total for directories, or Size for files.
	TotalSize uint64
	// ItemCount is the number of descendant entries for directories, or 1 for files.
	ItemCount int64
	// ModTime is the node's modification time.
	ModTime time.Time
	// Mode is the node's permission/mode bits.
	Mode uint32
	// Parent points to the enclosing directory (nil for root).
	Parent *Node
	// Children holds the directory's immediate entries once listed.
	Children []*Node
	// Listed reports whether this directory's immediate children have been read.
	Listed bool
	// Scanned reports whether this directory and all its descendants finished scanning.
	Scanned bool
	// ScanErr holds the error encountered when listing this directory, if any.
	ScanErr error
}

// ScanStats summarizes live progress of an ongoing or completed tree scan.
type ScanStats struct {
	// TotalBytes is the accumulated byte total at the root.
	TotalBytes uint64
	// TotalItems is the accumulated item count at the root.
	TotalItems int64
	// DirsScanned is the number of directories listed so far.
	DirsScanned int64
	// Scanning reports whether a background scan is currently running.
	Scanning bool
	// CurrentPath is the directory currently being listed.
	CurrentPath string
	// Errors counts directories that returned an error while scanning.
	Errors int64
}

// joinRelPath joins a relative parent path and child name with forward slashes.
func joinRelPath(parent, name string) string {
	// Return the child name directly at the root.
	if parent == "" {
		return name
	}
	return path.Join(parent, name)
}

// addTotals propagates deltaBytes and deltaItems from node up to the root.
func addTotals(node *Node, deltaBytes int64, deltaItems int64) {
	// Walk ancestors and apply clamped updates so totals never underflow.
	for cur := node; cur != nil; cur = cur.Parent {
		if deltaBytes >= 0 {
			cur.TotalSize += uint64(deltaBytes)
		} else if sub := uint64(-deltaBytes); sub >= cur.TotalSize {
			cur.TotalSize = 0
		} else {
			cur.TotalSize -= sub
		}
		cur.ItemCount += deltaItems
		if cur.ItemCount < 0 {
			cur.ItemCount = 0
		}
	}
}

// isWithin reports whether n is top or lies below it. A deleted node has no
// parent, so neither it nor anything below it is within the scanned tree.
func (n *Node) isWithin(top *Node) bool {
	for cur := n; cur != nil; cur = cur.Parent {
		if cur == top {
			return true
		}
	}
	return false
}

// scanTree performs a breadth-first scan starting at root, updating the tree
// under mu and notifying onUpdate at most every 50ms and upon completion.
func scanTree(
	ctx context.Context,
	reader DirReader,
	mu *sync.Mutex,
	root *Node,
	stats *ScanStats,
	onUpdate func(),
) {
	// Emit notifications at a bounded cadence so large trees stay responsive.
	lastNotify := time.Time{}
	notify := func(force bool) {
		if onUpdate == nil {
			return
		}
		if force || lastNotify.IsZero() || time.Since(lastNotify) >= 50*time.Millisecond {
			lastNotify = time.Now()
			onUpdate()
		}
	}

	// Mark scan active and guarantee final completion notification on exit.
	mu.Lock()
	stats.Scanning = true
	stats.CurrentPath = root.Path
	mu.Unlock()
	notify(true)
	defer func() {
		// Clear the scanning state and flush a final update notification.
		mu.Lock()
		stats.Scanning = false
		stats.CurrentPath = ""
		mu.Unlock()
		notify(true)
	}()

	// Traverse directories breadth-first so top-level entries appear immediately.
	queue := []*Node{root}
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return
		}

		// Take the next directory, skipping one deleted since its parent listed it.
		dir := queue[0]
		queue = queue[1:]
		mu.Lock()
		if !dir.isWithin(root) {
			mu.Unlock()
			continue
		}
		stats.CurrentPath = dir.Path
		mu.Unlock()

		entries, err := reader.ReadDir(ctx, dir.Path)
		if ctx.Err() != nil {
			return
		}

		// Record the listing, unless the directory was deleted while it was read:
		// its totals have left the tree, and a late listing must not fail the scan.
		mu.Lock()
		if !dir.isWithin(root) {
			mu.Unlock()
			continue
		}
		dir.Listed = true
		stats.DirsScanned++
		if err != nil {
			dir.ScanErr = err
			dir.Scanned = true
			stats.Errors++
			mu.Unlock()
			notify(false)
			continue
		}

		// Build child nodes, accumulate file totals, and queue subdirectories.
		children := make([]*Node, 0, len(entries))
		var addedBytes int64
		var addedItems int64
		var subdirs []*Node
		for _, ent := range entries {
			child := &Node{
				Name:      ent.Name,
				Path:      joinRelPath(dir.Path, ent.Name),
				IsDir:     ent.IsDir,
				IsSymlink: ent.IsSymlink,
				Size:      ent.Size,
				ModTime:   ent.ModTime,
				Mode:      ent.Mode,
				Parent:    dir,
			}
			if !ent.IsDir {
				child.TotalSize = ent.Size
				child.ItemCount = 1
				child.Scanned = true
				addedBytes += int64(ent.Size) //nolint:gosec // file size fits int64.
				addedItems++
			} else {
				addedItems++
				subdirs = append(subdirs, child)
			}
			children = append(children, child)
		}
		dir.Children = children
		if len(subdirs) == 0 {
			dir.Scanned = true
		}
		addTotals(dir, addedBytes, addedItems)
		stats.TotalBytes = root.TotalSize
		stats.TotalItems = root.ItemCount
		mu.Unlock()

		queue = append(queue, subdirs...)
		notify(false)
	}

	// Mark every listed directory scanned once the BFS queue drains cleanly.
	mu.Lock()
	markTreeScanned(root)
	stats.TotalBytes = root.TotalSize
	stats.TotalItems = root.ItemCount
	mu.Unlock()
}

// markTreeScanned marks dir and all its descendant directories as scanned.
func markTreeScanned(dir *Node) {
	// Mark this node and recurse into child directories.
	dir.Scanned = true
	for _, child := range dir.Children {
		if child.IsDir {
			markTreeScanned(child)
		}
	}
}
