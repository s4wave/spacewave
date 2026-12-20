package block_gc

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// UsageBigBlock is the stored size from which a block counts as big in
// BlockBytes.BigBytes.
const UsageBigBlock = 256 << 10

// StoredSizes calls fn with each block the Volume stores and its stored
// size, read from the snapshot the Records read. ref is valid only during the
// call.
type StoredSizes func(ctx context.Context, fn func(ref *block.BlockRef, size uint64) error) error

// RootUsage attributes a Volume's stored bytes to the named roots and
// buckets that reach them, in one snapshot.
type RootUsage struct {
	// Roots holds every named root by bucket and name.
	Roots []UsageRoot
	// Buckets holds every bucket with a named root, in bucket order.
	Buckets []UsageBucket
	// Refs holds the refs the caller asked to measure, in its order.
	Refs []UsageRef
	// RefGroups holds each group of refs, in the order of its first ref.
	RefGroups []UsageRefGroup
	// RefsTotal counts what the refs reach together. Its Only equals its
	// Reached.
	RefsTotal UsageTally
	// Stored counts every stored block.
	Stored BlockBytes
	// Reached counts the stored blocks some root reaches.
	Reached BlockBytes
	// Shared counts the stored blocks the roots of more than one bucket
	// reach.
	Shared BlockBytes
	// Unreached counts the stored blocks no root reaches.
	Unreached BlockBytes
	// UnreachedListed counts the unreached stored blocks with a child list.
	UnreachedListed uint64
	// Absent counts the blocks the roots reach that the Volume lacks.
	Absent uint64
	// Lists counts the child lists.
	Lists uint64
	// Edges counts the entries of the child lists.
	Edges uint64
}

// MeasureRoots attributes the bytes of the stored blocks to the named roots,
// buckets and refs that reach them through the child lists, in the snapshot
// rec reads. A root whose lease lapsed still holds its blocks, so its walk
// counts. now dates the lease states.
//
// It scans the stored sizes, the child lists and the named roots once, reads
// one lease record per distinct lease, and walks from each root and ref over
// the blocks it reaches. It keeps about 60 bytes per block and 4 bytes per
// list entry in memory, 8 more per entry until the walks, so it suits an
// offline diagnostic, not the request path. On a Volume of 6.7 million blocks
// and 14.4 million entries it took 3 minutes and peaked at a 2.4 GB footprint.
func MeasureRoots(ctx context.Context, rec *Records, stored StoredSizes, refs []UsageRef, now time.Time) (*RootUsage, error) {
	// Read the stored blocks' sizes and sort their keys.
	g := newUsageGraph()
	var key []byte
	err := stored(ctx, func(ref *block.BlockRef, size uint64) error {
		if ref.GetEmpty() {
			return errors.New("a stored block has an empty ref")
		}
		key = AppendBlockKey(key[:0], ref)
		g.addStored(key, size)
		return nil
	})
	if err != nil {
		return nil, err
	}
	g.sortStored()

	// Read every child list as edges between nodes.
	u := &RootUsage{}
	if err := u.readLists(ctx, rec, g); err != nil {
		return nil, err
	}

	// Read the named roots and their leases, and the refs.
	rootSeeds, rootGroups, err := u.readRoots(ctx, rec, g, now)
	if err != nil {
		return nil, err
	}
	u.Refs = slices.Clone(refs)
	refSeeds := make([]int32, len(refs))
	for i, ref := range refs {
		if ref.Ref.GetEmpty() {
			return nil, errors.Errorf("ref %q is empty", ref.Label)
		}
		refSeeds[i] = g.intern(BlockKey(ref.Ref))
	}
	g.seal()

	// Walk from each root and tally the roots, the buckets and the Volume.
	w, err := g.walk(ctx, rootSeeds, rootGroups, len(u.Buckets))
	if err != nil {
		return nil, err
	}
	for i := range u.Roots {
		u.Roots[i].Tally = w.seeds[i]
	}
	for i := range u.Buckets {
		u.Buckets[i].Tally = w.groups[i]
	}
	u.tally(g, w)

	// Order the refs by group, since the walk needs each group's seeds
	// adjacent.
	if len(refs) == 0 {
		return u, nil
	}
	order, groups := u.groupRefs()
	seeds := make([]int32, len(order))
	for i, ri := range order {
		seeds[i] = refSeeds[ri]
	}

	// Walk from the refs as one set of their own, and tally each ref, each
	// group and their union.
	w, err = g.walk(ctx, seeds, groups, len(u.RefGroups))
	if err != nil {
		return nil, err
	}
	for i, ri := range order {
		u.Refs[ri].Tally = w.seeds[i]
	}
	for i := range u.RefGroups {
		u.RefGroups[i].Tally = w.groups[i]
	}
	u.RefsTotal = w.union(g)
	return u, nil
}

// groupRefs fills u.RefGroups from the refs' groups, in the order of each
// group's first ref. It returns the refs' indices ordered by group, keeping
// the refs' order within a group, and the group of each.
func (u *RootUsage) groupRefs() (order []int, groups []int32) {
	// Number the groups by first appearance.
	index := make(map[string]int32)
	of := make([]int32, len(u.Refs))
	for i, ref := range u.Refs {
		gi, ok := index[ref.Group]
		if !ok {
			gi = int32(len(u.RefGroups)) //nolint:gosec // ref counts fit int32.
			index[ref.Group] = gi
			u.RefGroups = append(u.RefGroups, UsageRefGroup{Group: ref.Group})
		}
		u.RefGroups[gi].Refs++
		of[i] = gi
	}

	// Order the refs by group.
	order = make([]int, len(u.Refs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(of[a], of[b]) })
	groups = make([]int32, len(order))
	for i, ri := range order {
		groups[i] = of[ri]
	}
	return order, groups
}

// readLists adds each child list in rec to g as edges, reading the packed
// keys in place.
func (u *RootUsage) readLists(ctx context.Context, rec *Records, g *usageGraph) error {
	return rec.scan(ctx, rec.key(kindChildren), nil, func(key []byte, value func() ([]byte, error)) (bool, error) {
		// Add the listed block.
		if bkey, ok := nextBlockKey(key); !ok || len(bkey) != len(key) {
			return false, errBadBlockKey
		}
		v, err := value()
		if err != nil {
			return false, err
		}
		parent := g.addList(key)
		u.Lists++

		// Add an edge to each child.
		for rest := listKeys(v); len(rest) != 0; {
			child, ok := nextBlockKey(rest)
			if !ok {
				return false, errBadBlockKey
			}
			g.addEdge(parent, g.intern(child))
			rest = rest[len(child):]
			u.Edges++
		}
		return true, nil
	})
}

// readRoots fills Roots and Buckets from rec, by bucket and name. It returns
// the node each root's walk starts at, usageNone for an attested root, and
// the index of each root's bucket.
func (u *RootUsage) readRoots(ctx context.Context, rec *Records, g *usageGraph, now time.Time) ([]int32, []int32, error) {
	// Read each root and the state of its lease, once per lease.
	leases := make(map[string]RootLease)
	err := rec.ScanRoots(ctx, func(bucketID, name string, entry *RootEntry) error {
		// Read the block the root names, held or attested.
		root := UsageRoot{BucketID: bucketID, Name: name, Lease: entry.GetLease()}
		key := entry.GetHeld()
		if key == nil {
			key, root.Attested = entry.GetAttested(), true
		}
		target, rest, err := ParseBlockKey(key)
		if err != nil || len(rest) != 0 {
			return errors.Errorf("root %q of bucket %q names no block", name, bucketID)
		}
		root.Target = target

		// Read its lease's state.
		state, ok := leases[root.Lease]
		if !ok {
			if state, err = readRootLease(ctx, rec, root.Lease, now); err != nil {
				return err
			}
			leases[root.Lease] = state
		}
		root.LeaseState = state
		u.Roots = append(u.Roots, root)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Order the roots so each bucket's are adjacent, and number the buckets.
	slices.SortFunc(u.Roots, func(a, b UsageRoot) int {
		return cmp.Or(cmp.Compare(a.BucketID, b.BucketID), cmp.Compare(a.Name, b.Name))
	})
	seeds := make([]int32, len(u.Roots))
	groups := make([]int32, len(u.Roots))
	for i, root := range u.Roots {
		if i == 0 || root.BucketID != u.Roots[i-1].BucketID {
			u.Buckets = append(u.Buckets, UsageBucket{BucketID: root.BucketID})
		}
		u.Buckets[len(u.Buckets)-1].Roots++
		groups[i] = int32(len(u.Buckets) - 1) //nolint:gosec // bucket counts fit int32.
		seeds[i] = usageNone
		if !root.Attested {
			seeds[i] = g.intern(BlockKey(root.Target))
		}
	}
	return seeds, groups, nil
}

// tally counts the stored blocks by whether the roots of the walk w reach
// them, and the blocks the roots reach that the Volume lacks.
func (u *RootUsage) tally(g *usageGraph, w *usageWalk) {
	for v := range g.nodes() {
		stored, listed := g.state(v)
		reached := w.owner[v] != usageNone
		switch {
		case !stored:
			if reached {
				u.Absent++
			}
		case !reached:
			g.count(&u.Stored, v)
			g.count(&u.Unreached, v)
			if listed {
				u.UnreachedListed++
			}
		default:
			g.count(&u.Stored, v)
			g.count(&u.Reached, v)
			if w.groupOwner[v] == usageMany {
				g.count(&u.Shared, v)
			}
		}
	}
}
