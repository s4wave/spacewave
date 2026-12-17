package kernel

import (
	"cmp"
	"context"
	"io"
	"math"
	"strings"

	"github.com/go-git/go-billy/v6"
)

// The root filesystem fetches a file or directory the CDN has not delivered
// over the network, and even a local lookup reads and decodes directory
// blocks. A host call that would make the kernel read a file under its lock
// warms it first: it reads the same bytes with the lock released and drops
// them, and the locked access that follows reads the blocks the CDN mount
// kept, as the rootfs fill relies on. A path walk lists each directory it
// would look up in with the lock released, then installs the listings in the
// tree, so the walk under the lock needs no host call. Warming is safe at any
// point before the call's first lookup.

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

// maxWarmSymlinks is how many symlinks a warm of a path follows. A deeper
// chain is left to the locked walk.
const maxWarmSymlinks = 8

// warmPath lists, without the kernel lock, each root filesystem directory a
// walk of the resolved path would look up in that the tree has not listed,
// and installs the listings. It walks only the tree's cached nodes to find
// them, following symlinks the tree knows, and takes the remaining
// components of the path when the tree lacks one. The listings are dropped
// when the kernel removed a name while the lock was free, since one may hold
// that name; the walk then loads what it needs under the lock as before.
func (k *Kernel) warmPath(ctx context.Context, path string) {
	// Find the unlisted directories, skipping a call that cannot unlock.
	v := k.vfs
	if v.host == nil {
		return
	}
	if _, ok := ctx.Value(processContextKey{}).(*Process); !ok {
		return
	}
	dirs := v.coldDirs(path, 0, nil)
	if len(dirs) == 0 {
		return
	}

	// List them in order, stopping at the first that is not a directory,
	// then install the listings unless a name was removed meanwhile.
	host, gen := v.host, v.nameGen
	var lists [][]hostEntry
	blocking(ctx, func() {
		for _, dir := range dirs {
			entries, ok := readHostDir(host, dir)
			if !ok {
				break
			}
			lists = append(lists, entries)
		}
	})
	if v.nameGen != gen {
		return
	}
	for i, entries := range lists {
		if node := v.hostDir(dirs[i]); node != nil && !node.listed {
			v.installHostChildren(node, dirs[i], entries)
		}
	}
}

// warmDir lists one root filesystem directory as warmPath does, before a
// listing of it.
func (k *Kernel) warmDir(ctx context.Context, node *VNode) {
	// Skip a node with nothing to fetch, or a call that cannot unlock.
	if node == nil || node.hostPath == "" || node.listed || node.list != nil || node.mode&sIFMT != sIFDIR {
		return
	}
	if _, ok := ctx.Value(processContextKey{}).(*Process); !ok {
		return
	}

	// List it and install the listing unless a name was removed meanwhile.
	host, hostPath, gen := k.vfs.host, node.hostPath, k.vfs.nameGen
	var entries []hostEntry
	var ok bool
	blocking(ctx, func() { entries, ok = readHostDir(host, hostPath) })
	if ok && k.vfs.nameGen == gen && !node.listed {
		k.vfs.installHostChildren(node, hostPath, entries)
	}
}

// coldDirs appends to dirs the root filesystem paths of the unlisted
// directories a walk of path would look up in, after following depth
// symlinks: each cached host directory on it, then, from the first component
// the tree lacks, each further prefix of the path. Over a private root
// filesystem a listed directory that lacks a component ends the walk, which
// fails there. The final directory counts too, which a listing or an
// emptiness check reads.
func (v *VFS) coldDirs(path string, depth int, dirs []string) []string {
	// Walk the cached components from the root.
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
		if cur.hostPath != "" && !cur.listed {
			dirs = append(dirs, cur.hostPath)
		}

		// Take the rest of the path below a host directory that lacks the
		// component.
		child := cur.children[name]
		if child == nil {
			if cur.hostPath == "" || (v.private && cur.listed) {
				return dirs
			}
			dir := cur.hostPath
			for _, rest := range parts[i : len(parts)-1] {
				if rest == "" || rest == "." || rest == ".." {
					return dirs
				}
				dir = hostChildPath(dir, rest)
				dirs = append(dirs, dir)
			}
			return dirs
		}

		// Continue from a symlink's target with the rest of the path, as
		// lookupDepth does.
		if child.mode&sIFMT == sIFLNK {
			if depth >= maxWarmSymlinks {
				return dirs
			}
			target := child.symlink
			if !strings.HasPrefix(target, "/") {
				target = v.nodePath(cur) + "/" + target
			}
			rest := append([]string{target}, parts[i+1:]...)
			return v.coldDirs(cleanPath(strings.Join(rest, "/")), depth+1, dirs)
		}
		cur = child
	}
	if cur.hostPath != "" && !cur.listed && cur.mode&sIFMT == sIFDIR && cur.list == nil {
		dirs = append(dirs, cur.hostPath)
	}
	return dirs
}

// hostDir returns the node of the root filesystem directory at hostPath,
// loading the entries the tree lacks, or nil.
func (v *VFS) hostDir(hostPath string) *VNode {
	cur := v.root
	for name := range strings.SplitSeq(strings.TrimPrefix(hostPath, "/"), "/") {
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
