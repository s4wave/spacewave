package kernel

import (
	"cmp"
	"context"
	"io"
	"math"
	"os"
	"strings"

	"github.com/go-git/go-billy/v6"
)

// The root filesystem fetches a file or directory the CDN has not delivered
// over the network. A host call that would make the kernel read one under
// its lock warms it first: it reads the same bytes with the lock released and
// drops them, and the locked access that follows reads the blocks the CDN
// mount kept, as the rootfs fill relies on. Warming changes no node but its
// hints, so it is safe at any point before the call's first lookup.

// warmWhole is a warm length that reaches the end of any file.
const warmWhole = math.MaxInt64

// warmFile warms an open file's node as warmNode does. The reference keeps
// the open file alive if another thread closes it while the lock is free.
func (k *Kernel) warmFile(ctx context.Context, of *OpenFile, off, n int64) {
	of.ref()
	defer of.unref()
	k.warmNode(ctx, of.node, off, n)
}

// warmNode fetches up to n bytes of a root filesystem regular file from off
// without the kernel lock, for a host call of a process in ctx, so a locked
// access that follows, such as the overlay's copy up, reads local blocks:
// the CDN mount keeps what a read fetched, as the rootfs fill relies on. It
// does nothing for other nodes, for a file the kernel has changed, or for
// any other ctx. State the caller read before may change while the lock is
// free.
func (k *Kernel) warmNode(ctx context.Context, node *VNode, off, n int64) {
	// Skip a node with nothing to fetch, or a call that cannot unlock.
	if node == nil || node.hostPath == "" || node.hostLocal || node.mode&sIFMT != sIFREG || n <= 0 {
		return
	}
	if _, ok := ctx.Value(processContextKey{}).(*Process); !ok {
		return
	}

	// Read the range and drop the bytes.
	host, hostPath := k.vfs.host, node.hostPath
	blocking(ctx, func() { warmHost(host, hostPath, off, n) })
}

// warmHost reads up to n bytes of the root filesystem file at hostPath from
// off and drops them. It touches no kernel state, so it runs without the
// kernel lock. A failure is left for the locked access to report.
func warmHost(host billy.Filesystem, hostPath string, off, n int64) {
	// Open the file and read the range through a small buffer.
	f, err := host.Open(hostPath)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = io.Copy(io.Discard, io.NewSectionReader(f, off, n))
}

// warmPath fetches, without the kernel lock, each root filesystem directory
// on the resolved path that no earlier call warmed: its listing with each
// entry's attributes, which the locked walk of the path reads next. It walks
// only the tree's cached nodes to find them, takes the remaining components
// of the path when the tree lacks one, and stops at a symlink. Each directory
// is warmed once per VM, so a walk through warm directories releases nothing.
func (k *Kernel) warmPath(ctx context.Context, path string) {
	// Find the cold directories, skipping a call that cannot unlock.
	if k.vfs.host == nil {
		return
	}
	if _, ok := ctx.Value(processContextKey{}).(*Process); !ok {
		return
	}
	dirs := k.vfs.coldDirs(path)
	if len(dirs) == 0 {
		return
	}

	// List them in order, stopping at the first that is not a directory,
	// then mark them warm.
	host := k.vfs.host
	var warmed int
	blocking(ctx, func() {
		for _, dir := range dirs {
			if !warmHostDir(host, dir) {
				break
			}
			warmed++
		}
	})
	k.vfs.markWarm(dirs[:warmed])
}

// warmDir warms one root filesystem directory as warmPath does, before a
// listing of it.
func (k *Kernel) warmDir(ctx context.Context, node *VNode) {
	// Skip a node with nothing to fetch, or a call that cannot unlock.
	if node == nil || node.hostPath == "" || node.hostLocal || node.mode&sIFMT != sIFDIR {
		return
	}
	if _, ok := ctx.Value(processContextKey{}).(*Process); !ok {
		return
	}

	// List it and mark it.
	host, hostPath := k.vfs.host, node.hostPath
	var ok bool
	blocking(ctx, func() { ok = warmHostDir(host, hostPath) })
	if ok {
		node.hostLocal = true
	}
}

// coldDirs returns the root filesystem paths of the directories a walk of
// path would fetch: each cached host directory on it not yet warm, then,
// from the first component the tree lacks, each further prefix of the path.
func (v *VFS) coldDirs(path string) []string {
	// Walk the cached components from the root.
	var dirs []string
	cur := v.root
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, name := range parts {
		switch name {
		case "", ".":
			continue
		case "..":
			cur = cmp.Or(cur.parent, cur)
			continue
		}
		if cur.list != nil || cur.mode&sIFMT != sIFDIR {
			return dirs
		}
		if cur.hostPath != "" && !cur.hostLocal {
			dirs = append(dirs, cur.hostPath)
		}

		// Take the rest of the path below a host directory that lacks the
		// component, and stop at a symlink, whose target another walk takes.
		child := cur.children[name]
		if child == nil {
			if cur.hostPath != "" {
				dir := cur.hostPath
				for _, rest := range parts[i : len(parts)-1] {
					if rest == "" || rest == "." || rest == ".." {
						return dirs
					}
					dir = hostChildPath(dir, rest)
					dirs = append(dirs, dir)
				}
			}
			return dirs
		}
		if child.mode&sIFMT == sIFLNK {
			return dirs
		}
		cur = child
	}

	// Take the final directory too, which a listing or an emptiness check
	// reads.
	if cur.hostPath != "" && !cur.hostLocal && cur.mode&sIFMT == sIFDIR && cur.list == nil {
		dirs = append(dirs, cur.hostPath)
	}
	return dirs
}

// markWarm sets the hint on each directory in dirs, the root filesystem
// paths a warm listed. It loads a directory the tree lacks from the blocks
// the warm left local, as the walk that follows would.
func (v *VFS) markWarm(dirs []string) {
	for _, dir := range dirs {
		if node := v.hostDir(dir); node != nil {
			node.hostLocal = true
		}
	}
}

// hostDir returns the node of the root filesystem directory at hostPath,
// loading the entries the tree lacks, or nil.
func (v *VFS) hostDir(hostPath string) *VNode {
	cur := v.root
	for _, name := range strings.Split(strings.TrimPrefix(hostPath, "/"), "/") {
		if name == "" {
			continue
		}
		if cur.mode&sIFMT != sIFDIR {
			return nil
		}
		if cur = v.child(cur, name); cur == nil {
			return nil
		}
	}
	if cur.hostPath != hostPath || cur.mode&sIFMT != sIFDIR {
		return nil
	}
	return cur
}

// warmHostDir lists the root filesystem directory at hostPath with each
// entry's attributes and a symlink's target, as loadHostChildren reads them,
// and drops the result. It touches no kernel state, so it runs without the
// kernel lock. It reports whether hostPath is a directory it listed.
func warmHostDir(host billy.Filesystem, hostPath string) bool {
	// List the directory and read each entry as a node needs it.
	entries, err := host.ReadDir(hostPath)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			_, _ = host.Readlink(hostChildPath(hostPath, entry.Name()))
		}
	}
	return true
}
