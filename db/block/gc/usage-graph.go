package block_gc

import (
	"bytes"
	"context"
	"slices"
	"sort"
)

// usageKeyLen is the length of a BlockKey with a 32-byte digest, which every
// hash type a Volume writes today has. The graph keeps these keys in a sorted
// table and any other key in a map.
const usageKeyLen = 33

// usageStored and usageListed flag a node of a usageGraph.
const (
	// usageStored marks a block the Volume stores.
	usageStored uint8 = 1 << iota
	// usageListed marks a block with a child list.
	usageListed
)

// usageNone and usageMany are the owners of a node no walk of a set reached
// and of one that several reached. usageNone is also the seed of a root with
// nothing to walk.
const (
	// usageNone is the owner of a node no walk reached.
	usageNone int32 = -1
	// usageMany is the owner of a node more than one walk reached.
	usageMany int32 = -2
)

// usageGraph is the block graph of one snapshot in compact form, for
// measuring what each root reaches. Each block that is stored, has a child
// list, is listed as a child or is named by a root is a node, numbered from
// zero. A node costs 33 bytes of key, 9 bytes of size and flags, and 8 bytes
// of offset; an edge costs 4 bytes, and 8 more until seal.
//
// It is built in order: addStored for each stored block, sortStored, intern
// and addEdge for the lists and roots, then seal, after which walk runs.
type usageGraph struct {
	// fixed holds the keys of usageKeyLen bytes that addStored took, sorted
	// by sortStored. Node i < len(fixed) has key fixed[i].
	fixed [][usageKeyLen]byte
	// pending holds the stored blocks of other key lengths until sortStored
	// interns them.
	pending []usagePending
	// extra maps the key of every node after fixed to its index.
	extra map[string]int32
	// size is each node's stored size, zero for a block the Volume lacks.
	size []uint64
	// flags holds each node's usageStored and usageListed bits.
	flags []uint8
	// from holds each edge's parent until seal.
	from []int32
	// to holds each edge's child until seal.
	to []int32
	// off indexes adj after seal: node i's children are adj[off[i]:off[i+1]].
	off []int
	// adj holds the children of every node after seal.
	adj []int32
}

// usagePending is a stored block whose key is not usageKeyLen bytes long.
type usagePending struct {
	// key is the block's BlockKey.
	key string
	// size is its stored size.
	size uint64
}

// usageWalk is what walking from each seed of one set found.
type usageWalk struct {
	// seeds tallies each seed's walk. Only counts the blocks no other seed
	// of the set reached.
	seeds []UsageTally
	// groups tallies the union of each group's walks. Only counts the
	// blocks no other group reached.
	groups []UsageTally
	// owner is the seed that alone reached each node, or usageNone or
	// usageMany.
	owner []int32
	// groupOwner is the group that alone reached each node, or usageNone or
	// usageMany.
	groupOwner []int32
}

// newUsageGraph returns an empty graph ready for addStored.
func newUsageGraph() *usageGraph {
	return &usageGraph{extra: make(map[string]int32)}
}

// addStored records a stored block and its size. key is valid only during
// the call.
func (g *usageGraph) addStored(key []byte, size uint64) {
	if len(key) != usageKeyLen {
		g.pending = append(g.pending, usagePending{key: string(key), size: size})
		return
	}
	g.fixed = append(g.fixed, [usageKeyLen]byte(key))
	g.size = append(g.size, size)
}

// sortStored sorts the stored blocks' keys so find can search them, drops a
// repeated key, and numbers the stored blocks of other lengths after them.
func (g *usageGraph) sortStored() {
	// Sort the keys with their sizes and keep the first of any repeat.
	sort.Sort(usageStoredOrder{g})
	n := 0
	for i := range g.fixed {
		if n != 0 && g.fixed[i] == g.fixed[n-1] {
			continue
		}
		g.fixed[n], g.size[n] = g.fixed[i], g.size[i]
		n++
	}
	g.fixed, g.size = g.fixed[:n], g.size[:n]
	g.flags = slices.Repeat([]uint8{usageStored}, n)

	// Number the other stored blocks after the table.
	for _, p := range g.pending {
		v := g.intern([]byte(p.key))
		g.size[v], g.flags[v] = p.size, usageStored
	}
	g.pending = nil
}

// find returns the node of key and whether it has one.
func (g *usageGraph) find(key []byte) (int32, bool) {
	if len(key) == usageKeyLen {
		i, ok := slices.BinarySearchFunc(g.fixed, key, func(e [usageKeyLen]byte, k []byte) int {
			return bytes.Compare(e[:], k)
		})
		if ok {
			return int32(i), true //nolint:gosec // node counts fit int32.
		}
	}
	v, ok := g.extra[string(key)]
	return v, ok
}

// intern returns the node of key, adding a node the Volume does not store
// for a new key. key is valid only during the call.
func (g *usageGraph) intern(key []byte) int32 {
	// Return the node the key already has.
	if v, ok := g.find(key); ok {
		return v
	}

	// Add a node with no size or flags.
	v := g.nodes()
	g.extra[string(key)] = v
	g.size = append(g.size, 0)
	g.flags = append(g.flags, 0)
	return v
}

// addList returns the node of the listed block key, marked as having a child
// list. key is valid only during the call.
func (g *usageGraph) addList(key []byte) int32 {
	v := g.intern(key)
	g.flags[v] |= usageListed
	return v
}

// nodes returns the number of nodes.
func (g *usageGraph) nodes() int32 {
	return int32(len(g.size)) //nolint:gosec // node counts fit int32.
}

// state reports whether the Volume stores node v and whether it has a child
// list.
func (g *usageGraph) state(v int32) (stored, listed bool) {
	f := g.flags[v]
	return f&usageStored != 0, f&usageListed != 0
}

// addEdge records that the list of node parent holds node child.
func (g *usageGraph) addEdge(parent, child int32) {
	g.from = append(g.from, parent)
	g.to = append(g.to, child)
}

// seal turns the recorded edges into each node's child slice, in one counting
// pass and one placing pass over the edges.
func (g *usageGraph) seal() {
	// Count each node's children into the offsets.
	n := len(g.size)
	g.off = make([]int, n+1)
	for _, p := range g.from {
		g.off[p+1]++
	}
	for i := range n {
		g.off[i+1] += g.off[i]
	}

	// Place each child after its siblings.
	next := slices.Clone(g.off[:n])
	g.adj = make([]int32, len(g.from))
	for e, p := range g.from {
		g.adj[next[p]] = g.to[e]
		next[p]++
	}
	g.from, g.to = nil, nil
}

// walk walks from each seed in turn through the child lists, visiting each
// block once per seed, and tallies each seed and each group.
//
// seed[i] is the node seed i starts at, or usageNone for nothing to walk.
// group[i] is seed i's group, below groups.
// The seeds of one group are adjacent.
//
// It visits each block once per seed that reaches it, and keeps three int32
// and one bit per node.
func (g *usageGraph) walk(ctx context.Context, seed, group []int32, groups int) (*usageWalk, error) {
	// Start with no node reached.
	n := len(g.size)
	w := &usageWalk{
		seeds:      make([]UsageTally, len(seed)),
		groups:     make([]UsageTally, groups),
		owner:      slices.Repeat([]int32{usageNone}, n),
		groupOwner: slices.Repeat([]int32{usageNone}, n),
	}
	last := slices.Repeat([]int32{usageNone}, n)
	visited := make([]uint64, (n+63)/64)
	var stack []int32
	var steps uint

	// Walk from each seed, noting the seeds and groups that reach each node.
	for si, start := range seed {
		if start == usageNone {
			continue
		}
		clear(visited)
		gi := group[si]
		stack = append(stack[:0], start)
		visited[start/64] |= 1 << (start % 64)
		for len(stack) != 0 {
			// Take the next node, checking for cancellation now and then.
			v := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if steps++; steps&0xffff == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}

			// Count it for the seed and, on the group's first visit, for
			// the group.
			g.reach(&w.seeds[si], v)
			w.owner[v] = claim(w.owner[v], int32(si)) //nolint:gosec // seed counts fit int32.
			if last[v] != gi {
				last[v] = gi
				g.reach(&w.groups[gi], v)
				w.groupOwner[v] = claim(w.groupOwner[v], gi)
			}

			// Push its children this seed has not visited.
			for _, c := range g.adj[g.off[v]:g.off[v+1]] {
				if visited[c/64]&(1<<(c%64)) == 0 {
					visited[c/64] |= 1 << (c % 64)
					stack = append(stack, c)
				}
			}
		}
	}

	// Credit each stored node one seed or one group reached alone.
	for v := range g.nodes() {
		if g.flags[v]&usageStored == 0 {
			continue
		}
		if o := w.owner[v]; o >= 0 {
			g.count(&w.seeds[o].Only, v)
		}
		if o := w.groupOwner[v]; o >= 0 {
			g.count(&w.groups[o].Only, v)
		}
	}
	return w, nil
}

// union tallies every node some seed of w reached. Its Only equals its
// Reached, since no other set competes.
func (w *usageWalk) union(g *usageGraph) UsageTally {
	var t UsageTally
	for v := range g.nodes() {
		if w.owner[v] != usageNone {
			g.reach(&t, v)
		}
	}
	t.Only = t.Reached
	return t
}

// reach adds node v to t: to its Reached bytes when the Volume stores it,
// otherwise to Absent.
func (g *usageGraph) reach(t *UsageTally, v int32) {
	if g.flags[v]&usageStored == 0 {
		t.Absent++
		return
	}
	g.count(&t.Reached, v)
}

// count adds the stored node v to b.
func (g *usageGraph) count(b *BlockBytes, v int32) {
	size := g.size[v]
	b.Blocks++
	b.Bytes += size
	if size >= UsageBigBlock {
		b.BigBytes += size
	}
}

// claim returns a node's owner after the walk s reaches it.
func claim(owner, s int32) int32 {
	if owner == usageNone || owner == s {
		return s
	}
	return usageMany
}
