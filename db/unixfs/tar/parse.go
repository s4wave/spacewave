// Package unixfs_tar implements a read-only FSCursor backed by a tar archive.
package unixfs_tar

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"
)

// tarNode is a node in the in-memory tar directory tree.
type tarNode struct {
	name     string
	mode     fs.FileMode
	modTime  time.Time
	size     int64
	isDir    bool
	isLink   bool
	ra       io.ReaderAt
	offset   int64
	linkTgt  string
	children []*tarNode
	childMap map[string]*tarNode
}

// addChild adds a child node, replacing any existing child with the same name.
func (n *tarNode) addChild(child *tarNode) {
	if n.childMap == nil {
		n.childMap = make(map[string]*tarNode)
	}
	if existing, ok := n.childMap[child.name]; ok {
		for i, c := range n.children {
			if c == existing {
				n.children[i] = child
				break
			}
		}
		n.childMap[child.name] = child
		return
	}
	n.children = append(n.children, child)
	n.childMap[child.name] = child
}

// sortChildren sorts children by name.
func (n *tarNode) sortChildren() {
	sort.Slice(n.children, func(i, j int) bool {
		return n.children[i].name < n.children[j].name
	})
}

// readCounter wraps an io.ReadSeeker and tracks the current byte offset so
// archive/tar can seek past file payloads without reading them.
type readCounter struct {
	// r is the underlying seekable reader.
	r io.ReadSeeker
	// pos is the current byte offset in r.
	pos int64
}

// Read reads from the underlying reader and tracks position.
func (rc *readCounter) Read(p []byte) (int, error) {
	n, err := rc.r.Read(p)
	rc.pos += int64(n)
	return n, err
}

// Seek seeks in the underlying reader and updates pos.
func (rc *readCounter) Seek(offset int64, whence int) (int64, error) {
	pos, err := rc.r.Seek(offset, whence)
	if err == nil {
		rc.pos = pos
	}
	return pos, err
}

// parseTar parses a tar archive from an io.ReaderAt and builds a tarNode tree.
// The returned root node is a directory containing all entries.
func parseTar(ra io.ReaderAt, size int64) (*tarNode, error) {
	// Create the tar root and index for parsed archive entries.
	root := &tarNode{
		isDir:    true,
		mode:     fs.ModeDir | 0o755,
		childMap: make(map[string]*tarNode),
	}
	nodes := map[string]*tarNode{".": root}

	// Hardlinks may reference a target that appears later in the archive,
	// so resolve them in a second pass.
	var pendingLinks []pendingLink

	// Track archive byte offsets while decoding tar headers.
	counter := &readCounter{r: io.NewSectionReader(ra, 0, size)}
	tr := tar.NewReader(counter)

	// Build the tar directory tree from supported archive entries.
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}

		name := path.Clean(hdr.Name)
		if name == "." {
			continue
		}

		// Strip the trailing slash from dirs.
		name = strings.TrimSuffix(name, "/")

		switch hdr.Typeflag {
		case tar.TypeDir:
			node := &tarNode{
				name:    path.Base(name),
				isDir:   true,
				mode:    hdr.FileInfo().Mode(),
				modTime: hdr.ModTime,
			}
			ensureParent(nodes, root, name)
			parent := nodes[path.Dir(name)]
			parent.addChild(node)
			if nodes[name] != nil {
				// implicit dir already exists, merge children
				node.children = nodes[name].children
				node.childMap = nodes[name].childMap
			}
			nodes[name] = node

		case tar.TypeReg:
			dataOffset := counter.pos
			node := &tarNode{
				name:    path.Base(name),
				mode:    hdr.FileInfo().Mode(),
				modTime: hdr.ModTime,
				size:    hdr.Size,
				ra:      ra,
				offset:  dataOffset,
			}
			ensureParent(nodes, root, name)
			parent := nodes[path.Dir(name)]
			parent.addChild(node)
			nodes[name] = node

		case tar.TypeSymlink:
			node := &tarNode{
				name:    path.Base(name),
				isLink:  true,
				mode:    fs.ModeSymlink | 0o777,
				modTime: hdr.ModTime,
				linkTgt: hdr.Linkname,
			}
			ensureParent(nodes, root, name)
			parent := nodes[path.Dir(name)]
			parent.addChild(node)
			nodes[name] = node

		case tar.TypeLink:
			pendingLinks = append(pendingLinks, pendingLink{name: name, target: path.Clean(hdr.Linkname)})

		default:
			// skip other types (block devices, char devices, fifos, etc.)
		}
	}

	// Resolve hardlinks now that every regular entry is known.
	for _, l := range pendingLinks {
		tgtNode, ok := nodes[l.target]
		if !ok || tgtNode.isDir || tgtNode.isLink {
			continue
		}
		node := &tarNode{
			name:    path.Base(l.name),
			mode:    tgtNode.mode,
			modTime: tgtNode.modTime,
			size:    tgtNode.size,
			ra:      tgtNode.ra,
			offset:  tgtNode.offset,
		}
		ensureParent(nodes, root, l.name)
		parent := nodes[path.Dir(l.name)]
		parent.addChild(node)
		nodes[l.name] = node
	}

	// sort all directory children
	sortAll(root)

	return root, nil
}

// pendingLink records a hardlink entry awaiting resolution to its target.
type pendingLink struct {
	name   string
	target string
}

// ensureParent ensures all parent directories of name exist in the tree.
func ensureParent(nodes map[string]*tarNode, root *tarNode, name string) {
	// Find the missing parent directory in the tar node index.
	dir := path.Dir(name)
	if dir == "." {
		return
	}
	if _, ok := nodes[dir]; ok {
		return
	}

	// Recursively ensure the grandparent directory exists.
	ensureParent(nodes, root, dir)

	// Attach the implicit directory to its parent and index it.
	node := &tarNode{
		name:     path.Base(dir),
		isDir:    true,
		mode:     fs.ModeDir | 0o755,
		childMap: make(map[string]*tarNode),
	}
	parent := nodes[path.Dir(dir)]
	parent.addChild(node)
	nodes[dir] = node
}

// sortAll recursively sorts children of all directories.
func sortAll(node *tarNode) {
	if !node.isDir {
		return
	}
	node.sortChildren()
	for _, child := range node.children {
		sortAll(child)
	}
}

// parseTarFromReader reads the entire tar into memory and parses it.
func parseTarFromReader(r io.Reader) (*tarNode, io.ReaderAt, error) {
	// Buffer the tar input for random access to file content.
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, nil, err
	}

	// Parse the buffered archive into a tar directory tree.
	ra := bytes.NewReader(data)
	root, err := parseTar(ra, int64(len(data)))
	if err != nil {
		return nil, nil, err
	}
	return root, ra, nil
}
