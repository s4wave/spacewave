// Package refwalk walks the blocks below a World, decoding each by its type,
// and reports each decoded block's refs.
//
// Below an object's root the walk is generic: a block declares its children's
// types through GetBlockRefCtor, and a tree passes its value type down. An
// object's root is typed by the object's type ID, which by the contract on
// objecttype.ObjectType.GetObjectTypeID is the type ID of its root block: the
// walker resolves it with a LookupBlockType func, the same lookup a World
// schema and a plugin's body service serve. A type the lookup
// does not know is counted and sampled, and the blocks below it are not
// walked, so whoever reads the result can register the type or retire it.
package refwalk

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strconv"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/blocktype"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_iavl "github.com/s4wave/spacewave/db/kvtx/block/iavl"
	kvtx_block_okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

const (
	// batchSize is the number of blocks taken from the top of the walk's stack
	// and read together.
	batchSize = 64
	// readers bounds the concurrent block reads. The reads are random preads,
	// so a few in flight hide the disk latency.
	readers = 16
)

// LookupBlockType resolves a type ID to its block type, nil when it does not
// know the ID.
type LookupBlockType = func(ctx context.Context, typeID string) (blocktype.BlockType, error)

// Walker walks blocks below Worlds, visiting each block once per type it is
// read as across walks.
type Walker struct {
	// le logs unreadable Worlds and types.
	le *logrus.Entry
	// store reads the blocks.
	store block.StoreOps
	// lookup types objects' roots.
	lookup LookupBlockType
	// visited holds the blocks walks finished, each by its ref and the type
	// it was read as, so a block read as one type is still read as another.
	visited Visited
	// typeNames caches TypeName by type.
	typeNames map[reflect.Type]string
	// untyped counts the refs whose type the walk cannot name, by reason.
	untyped map[string]*Untyped
	// stops holds the reason of each such ref, by the ref's string.
	stops map[string]string
	// xfrms caches transformers by their marshaled config.
	xfrms map[string]block.Transformer
	// typesWorld is the World typesTx reads, nil before the first lookup.
	typesWorld *bucket.ObjectRef
	// typesEngine is the snapshot engine typesTx belongs to.
	typesEngine *world_block.Engine
	// typesTx reads object types from typesWorld.
	typesTx world.Tx
	// rootType types every object root the Worlds leave untyped, nil when
	// the caller's schema names no such type. See TypeRootsAs.
	rootType blocktype.BlockType
	// keepBytes reads every block's bytes, leaves included, into its Visit.
	keepBytes bool
	// leafPresenceOnly skips schema validation of leaves for diagnostic walks.
	leafPresenceOnly bool
	// scan walks below a ref whose type the walk cannot name by scanning each
	// block's bytes, and scans each decoded block beside its typed refs.
	scan bool
}

// NewWalker constructs a Walker reading store, typing objects' roots with
// lookup. By default every schema-encoded block, including a leaf, must
// transform-decode and pass DecodeExact before its reference list is certain.
// A raw ByteSlice has no schema and accounts for every byte by definition, so
// its empty list needs only presence. Close releases the walker.
func NewWalker(le *logrus.Entry, store block.StoreOps, lookup LookupBlockType) *Walker {
	return &Walker{
		le:        le,
		store:     store,
		lookup:    lookup,
		visited:   NewMemVisited(),
		typeNames: make(map[reflect.Type]string),
		untyped:   make(map[string]*Untyped),
		stops:     make(map[string]string),
		xfrms:     make(map[string]block.Transformer),
	}
}

// KeepBytes makes the walk read every block's stored bytes, leaves included,
// into Visit.Data, as a caller that rewrites each block needs. Call it before
// the first Walk.
func (w *Walker) KeepBytes() {
	w.keepBytes = true
}

// LeafPresenceOnly skips decoding schema-encoded leaves for diagnostic walks
// that grant no certainty about their reference lists. Such leaves report
// Unsure, so a consumer cannot use this shortcut to verify a list. KeepBytes
// still reads their stored bytes. Call it before the first Walk.
func (w *Walker) LeafPresenceOnly() {
	w.leafPresenceOnly = true
}

// TypeRootsAs declares that every object root of the walked Worlds is a bt
// root, and that every payload root is an object root, as in a database whose
// every object is one key-value tree and whose operations carry no payload of
// their own. The walk then types with certainty the root of an object whose
// World holds no type for it, such as one written before its writer typed
// objects, and a payload root no walked World references, such as the root an
// operation above the checkpoint set, whose World only a replay computes. An
// object's own type still wins. Call it before the first Walk.
func (w *Walker) TypeRootsAs(bt blocktype.BlockType) {
	w.rootType = bt
}

// ScanUntyped makes the walk go on below a ref whose type it cannot name:
// it reads that block and the blocks below it with refscan.Hits, each as a Node
// whose Untyped gives the reason, decoded with its holder's transform. It
// also scans every block it decodes by type and reports in Visit.ScanMissed
// the typed refs the scan did not find. This comparison measures the scan
// against the types. Call it before the first Walk.
func (w *Walker) ScanUntyped() {
	w.scan = true
}

// VisitIn makes the walk record the blocks it finishes in v instead of in
// memory, as Visited describes, so a walk of a graph larger than memory
// bounds what it holds by its stack, and one that stops can resume. Call it
// before the first Walk.
func (w *Walker) VisitIn(v Visited) {
	w.visited = v
}

// Reached reports whether a walk finished ref under a type and whether one
// finished it by scanning. A visit is not a read: the block may be absent or
// fail to decode. It still answers after Close.
func (w *Walker) Reached(ctx context.Context, ref *block.BlockRef) (typed, scanned bool, err error) {
	return w.visited.Reached(ctx, ref)
}

// Untyped returns the refs whose type the walk could not name, by reason. The
// blocks below them were not walked, unless the walk scans.
func (w *Walker) Untyped() map[string]Untyped {
	out := make(map[string]Untyped, len(w.untyped))
	for reason, u := range w.untyped {
		out[reason] = *u
	}
	return out
}

// UntypedReason returns why the walk could not name the type of ref and so
// did not walk below it, or "" when it stopped at no such ref. It still
// answers after Close.
func (w *Walker) UntypedReason(ref *block.BlockRef) string {
	return w.stops[ref.MarshalString()]
}

// Transformer returns the transformer of conf, built once per config.
func (w *Walker) Transformer(conf *block_transform.Config) (block.Transformer, error) {
	// Reuse a transformer built for the same config.
	data, err := conf.MarshalVT()
	if err != nil {
		return nil, err
	}
	if xfrm, ok := w.xfrms[string(data)]; ok {
		return xfrm, nil
	}

	// Build and cache the transformer.
	xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: w.le}, transform_all.BuildFactorySet(), conf)
	if err != nil {
		return nil, errors.Wrap(err, "build world transform")
	}
	w.xfrms[string(data)] = xfrm
	return xfrm, nil
}

// HeadTransformer returns the transformer of the block ref names under the
// transform confs of head: the head's current conf for a ref without a
// transform id, and the earlier conf the id names otherwise. The transformer
// of a head that lists earlier confs is built once per conf table, and
// resolves the transform id of every ref read below it.
func (w *Walker) HeadTransformer(head *bucket.ObjectRef, ref *block.BlockRef) (block.Transformer, error) {
	// A head with one conf and no id reads as its conf alone.
	if head.GetTransformConfId() == 0 && len(head.GetEarlierTransformConfs()) == 0 {
		xfrm, err := w.Transformer(head.GetTransformConf())
		if err != nil {
			return nil, err
		}
		return block.ResolveRefTransformer(xfrm, ref)
	}

	// Reuse a transformer built for the same conf table.
	table := &bucket.ObjectRef{
		TransformConf:         head.GetTransformConf(),
		TransformConfId:       head.GetTransformConfId(),
		EarlierTransformConfs: head.GetEarlierTransformConfs(),
	}
	data, err := table.MarshalVT()
	if err != nil {
		return nil, err
	}
	key := "head:" + string(data)
	xfrm, ok := w.xfrms[key]

	// Build and cache the transformer of the table.
	if !ok {
		set, err := block_transform.NewTransformerForHead(controller.ConstructOpts{Logger: w.le}, transform_all.BuildFactorySet(), table)
		if err != nil {
			return nil, errors.Wrap(err, "build world transform")
		}
		xfrm = set
		w.xfrms[key] = xfrm
	}
	return block.ResolveRefTransformer(xfrm, ref)
}

// WorldNode returns the node of the World at ref, read with the bucket and
// transform confs of world.
func (w *Walker) WorldNode(world *bucket.ObjectRef, ref *block.BlockRef) (Node, error) {
	// Resolve the conf the root's ref names among the head's confs.
	xfrm, err := w.HeadTransformer(world, ref)
	if err != nil {
		return Node{}, err
	}

	// Read the World's objects through a head with the same confs.
	at := &bucket.ObjectRef{
		RootRef:               ref,
		BucketId:              world.GetBucketId(),
		TransformConf:         world.GetTransformConf(),
		TransformConfId:       world.GetTransformConfId(),
		EarlierTransformConfs: world.GetEarlierTransformConfs(),
	}
	return Node{Ref: ref, Ctor: world_block.NewWorldBlock, Xfrm: xfrm, World: at}, nil
}

// TryWorldNode tests whether the stored block at ref decodes under world's
// transform as a non-empty exact world_block.World, returning its WorldNode
// and true when it does. A published graph root (such as account-world) may
// hold a World no replay cursor root still references; walking it as a World
// before payloads types its objects instead of skipping it as a non-blob.
func (w *Walker) TryWorldNode(ctx context.Context, world *bucket.ObjectRef, ref *block.BlockRef) (Node, bool, error) {
	// Skip blocks already walked under a type.
	typed, _, err := w.visited.Reached(ctx, ref)
	if err != nil || typed {
		return Node{}, false, err
	}
	n, err := w.WorldNode(world, ref)
	if err != nil {
		return Node{}, false, err
	}

	// Read, decode through world's transform, and exact-decode as World.
	data, found, err := w.store.GetBlock(ctx, ref)
	if err != nil || !found {
		return Node{}, false, err
	}
	if n.Xfrm != nil {
		data, err = n.Xfrm.DecodeBlock(data)
		if err != nil {
			return Node{}, false, nil
		}
	}
	if len(data) == 0 {
		return Node{}, false, nil
	}
	wblk := &world_block.World{}
	if err := DecodeExact(wblk, data); err != nil {
		return Node{}, false, nil
	}
	if !certainWorld(wblk) {
		return Node{}, false, nil
	}
	return n, true, nil
}

// BlobNode returns the node of a blob encoded with world's transform confs.
func (w *Walker) BlobNode(world *bucket.ObjectRef, ref *block.BlockRef) (Node, error) {
	xfrm, err := w.HeadTransformer(world, ref)
	if err != nil {
		return Node{}, err
	}
	return Node{Ref: ref, Ctor: blob.NewBlobBlock, Xfrm: xfrm}, nil
}

// PayloadNode returns the node of an operation's payload root, encoded with
// world's transform, and false for one the walk already typed. A payload root
// is an object root the operation set, referenced by the resulting World, or
// the payload of a world.PayloadOperation, which is a blob: so once the Worlds
// that hold an operation's outcome are walked, a payload the walk finished
// under a type, as an object root, or stopped at untyped was already walked
// under its object's type, and the rest are blobs. The check reads the
// Walker's Visited, so it holds nothing per object in memory. An
// object root that no walked World references, such as one a later transaction
// in its batch replaced, is read as a blob too, so the node is a guess, which
// the walker keeps only when the block is certainly a blob. Under TypeRootsAs
// every payload root is an object root of the declared type, so the node is
// certain.
func (w *Walker) PayloadNode(ctx context.Context, world *bucket.ObjectRef, ref *block.BlockRef) (Node, bool, error) {
	// Skip a root a World typed, then read the rest as the declared root
	// type, or guess a blob.
	if w.stops[ref.MarshalString()] != "" {
		return Node{}, false, nil
	}
	typed, _, err := w.visited.Reached(ctx, ref)
	if err != nil || typed {
		return Node{}, false, err
	}
	n, err := w.BlobNode(world, ref)
	if w.rootType != nil {
		n.Ctor = w.rootType.Constructor
		return n, err == nil, err
	}
	n.Guess = true
	return n, err == nil, err
}

// prefetchedBlock holds the pre-read result for one node in a walk batch.
type prefetchedBlock struct {
	has        bool
	found      bool
	data       []byte
	hasStored  bool
	storedRefs []*block.BlockRef
	refsSource block.RefsSource
}

// prefetchBatch reads raw leaf existence via GetBlockExistsBatch and non-leaf
// block bytes via StoredBlockBatcher when supported, reducing a batch of up to
// batchSize reads to at most two read snapshots.
func (w *Walker) prefetchBatch(ctx context.Context, batch []Node) ([]prefetchedBlock, error) {
	// Allocate per-slot prefetch outputs and check batch-read capability.
	out := make([]prefetchedBlock, len(batch))
	var existsIdx []int
	var existsRefs []*block.BlockRef
	var dataIdx []int
	var dataRefs []*block.BlockRef
	batcher, hasBatcher := w.store.(block.StoredBlockBatcher)

	// Partition nodes into existence-only leaves and full-byte reads.
	for i, n := range batch {
		if n.Untyped == "" && !w.keepBytes {
			blk := n.Ctor()
			_, opaque := blk.(*byteslice.ByteSlice)
			if !holdsRefs(blk) && (opaque || w.leafPresenceOnly) {
				existsIdx = append(existsIdx, i)
				existsRefs = append(existsRefs, n.Ref)
				continue
			}
		}
		if hasBatcher {
			dataIdx = append(dataIdx, i)
			dataRefs = append(dataRefs, n.Ref)
		}
	}

	// Fetch leaf existence in one batch call.
	if len(existsRefs) != 0 {
		found, err := w.store.GetBlockExistsBatch(ctx, existsRefs)
		if err != nil {
			return nil, err
		}
		for j, i := range existsIdx {
			out[i] = prefetchedBlock{has: true, found: found[j]}
		}
	}

	// Fetch non-leaf block bytes in one batch call when supported.
	if len(dataRefs) != 0 {
		err := batcher.GetStoredBlockBatch(ctx, dataRefs, func(j int, stored *block.StoredBlock, err error) error {
			if err != nil {
				return err
			}
			i := dataIdx[j]
			if stored == nil {
				out[i] = prefetchedBlock{has: true, found: false}
			} else {
				out[i] = prefetchedBlock{
					has:        true,
					found:      true,
					data:       stored.Data,
					hasStored:  true,
					storedRefs: stored.Refs,
					refsSource: stored.RefsSource,
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Walk visits the blocks below root that no walk finished, depth first, so
// the objects of one World resolve their types in one snapshot. It reads a
// batch from the top of the stack concurrently, then passes the batch to
// visit in stack order and queues the children of each decoded block.
//
// It finishes a block in the Walker's Visited once visit has its read and
// every block it queued is finished. A queued block found finished counts at
// once; one found in progress, such as a sibling in the same batch that
// another sibling also names, counts when that block finishes. A walk that
// stops therefore leaves finished only blocks whose whole subtree visit
// received, and a walk resumed from the same Visited reads the rest again.
// Content addressing keeps the graph acyclic, so every wait ends; a block that
// waited on its own ancestor would stay unfinished, which a resumed walk only
// reads again. Besides the Visited it holds the stack and the blocks in
// progress, which grow with the depth and fanout of the graph, not its size.
func (w *Walker) Walk(ctx context.Context, root Node, visit func(ctx context.Context, batch []Visit) error) error {
	_, err := w.NewSession(root).Step(ctx, 0, visit)
	return err
}

// queue returns the blocks to walk below the block rd read: the children of a
// decoded block, and of an untyped one the refs its bytes hold, untyped like
// it. A scanning walk scans a payload root it could not confirm as a blob.
func (w *Walker) queue(ctx context.Context, rd *Visit) ([]Node, error) {
	// Queue an untyped block's refs untyped.
	n := rd.Node
	if n.Untyped != "" {
		out := make([]Node, len(rd.Refs))
		for i, ref := range rd.Refs {
			xfrm, err := block.ResolveRefTransformer(n.Xfrm, ref)
			if err != nil {
				return nil, errors.Wrapf(err, "ref %s of %s", ref.MarshalString(), n.Ref.MarshalString())
			}
			out[i] = Node{Ref: ref, Untyped: n.Untyped, Xfrm: xfrm, World: n.World}
		}
		return out, nil
	}

	// Queue an unsure payload root for a scan, and a decoded block's children.
	var out []Node
	if rd.Unsure && w.scan {
		out = append(out, Node{Ref: n.Ref, Untyped: "payload root that is not certainly a blob", Xfrm: n.Xfrm, World: n.World})
	}
	if rd.blk == nil {
		return out, nil
	}
	children, err := w.children(ctx, rd.blk, n, n.values)
	return append(out, children...), err
}

// typeName returns TypeName of the type ctor constructs, cached by type.
func (w *Walker) typeName(ctor block.Ctor) string {
	t := reflect.TypeOf(ctor())
	name, ok := w.typeNames[t]
	if !ok {
		name = TypeName(t)
		w.typeNames[t] = name
	}
	return name
}

// walk is the state of one Walk.
type walk struct {
	// w is the Walker.
	w *Walker
	// stack holds the blocks queued and not yet taken.
	stack []entry
	// active holds the blocks taken and not finished.
	active map[activeKey]*frame
}

// entry is a block on the walk's stack.
type entry struct {
	// node is the block.
	node Node
	// parent is the block in progress that queued it, nil for the root.
	parent *frame
}

// frame is a block the walk took and has not finished.
type frame struct {
	// key identifies the block in the Visited.
	key VisitKey
	// active identifies the block in walk.active.
	active activeKey
	// parent is the block in progress that queued it, nil for the root.
	parent *frame
	// pending counts the blocks it queued that are not finished, plus one
	// until visit has its read and its children are queued.
	pending int
	// waiters are the other blocks that queued this block while it was in
	// progress; each counts it as pending until it finishes.
	waiters []*frame
}

// activeKey identifies a block in progress by its marshaled ref and the name
// of its type.
type activeKey struct {
	// ref is the block's marshaled ref.
	ref string
	// typ is VisitKey.Type.
	typ string
}

// take pops up to batchSize blocks from the stack that are neither finished
// nor in progress, and returns them with their frames. A popped empty ref
// counts as done for the block that queued it at once, and a popped block in
// progress makes that block wait on it.
func (wk *walk) take(ctx context.Context) ([]Node, []*frame, error) {
	// Pop the candidates, skipping empty refs and blocks in progress.
	var nodes []Node
	var frames []*frame
	var keys []VisitKey
	for len(wk.stack) != 0 && len(nodes) != batchSize {
		e := wk.stack[len(wk.stack)-1]
		wk.stack = wk.stack[:len(wk.stack)-1]
		if e.node.Ref.GetEmpty() {
			if err := wk.done(ctx, e.parent); err != nil {
				return nil, nil, err
			}
			continue
		}
		key := VisitKey{Ref: e.node.Ref}
		if e.node.Untyped == "" {
			key.Type = wk.w.typeName(e.node.Ctor)
		}
		ak := activeKey{ref: e.node.Ref.MarshalString(), typ: key.Type}
		if f, ok := wk.active[ak]; ok {
			if e.parent != nil {
				f.waiters = append(f.waiters, e.parent)
			}
			continue
		}
		f := &frame{key: key, active: ak, parent: e.parent, pending: 1}
		wk.active[ak] = f
		nodes, frames, keys = append(nodes, e.node), append(frames, f), append(keys, key)
	}
	if len(keys) == 0 {
		return nil, nil, nil
	}

	// Release the candidates a walk finished to every block waiting on them.
	finished, err := wk.w.visited.Finished(ctx, keys)
	if err != nil {
		return nil, nil, err
	}
	batch := nodes[:0]
	taken := frames[:0]
	for i, n := range nodes {
		if finished[i] {
			if err := wk.release(ctx, frames[i]); err != nil {
				return nil, nil, err
			}
			continue
		}
		batch, taken = append(batch, n), append(taken, frames[i])
	}
	return batch, taken, nil
}

// done drops one pending block of f. When f has none left it records f
// finished and releases it. A nil f is the root's parent.
func (wk *walk) done(ctx context.Context, f *frame) error {
	if f == nil {
		return nil
	}
	if f.pending--; f.pending != 0 {
		return nil
	}
	if err := wk.w.visited.Finish(ctx, f.key); err != nil {
		return err
	}
	return wk.release(ctx, f)
}

// release drops finished f from the blocks in progress and counts it done for
// the block that queued it and each block waiting on it.
func (wk *walk) release(ctx context.Context, f *frame) error {
	delete(wk.active, f.active)
	if err := wk.done(ctx, f.parent); err != nil {
		return err
	}
	for _, waiter := range f.waiters {
		if err := wk.done(ctx, waiter); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the snapshot object types were read from.
func (w *Walker) Close() {
	if w.typesTx == nil {
		return
	}
	w.typesTx.Discard()
	_ = w.typesEngine.Close()
	w.typesWorld, w.typesEngine, w.typesTx = nil, nil, nil
}

// SetStore replaces the block store subsequent reads use, closing any open
// World-type snapshot first so it does not keep reading through the old store.
func (w *Walker) SetStore(store block.StoreOps) {
	w.Close()
	w.store = store
}

// readPrefetched reads, decodes and extracts the refs of one block, reusing
// prefetched existence or bytes when pf.has is true. Only raw byte leaves and
// the explicit presence-only mode skip decoding. It touches no walk state, so
// reads run concurrently.
func (w *Walker) readPrefetched(ctx context.Context, n Node, pf prefetchedBlock) (Visit, error) {
	// Scan a block the walk has no type for.
	if n.Untyped != "" {
		return w.readUntyped(ctx, n, pf)
	}

	// A type with no refs still needs to account for its schema-encoded
	// bytes before an empty list can be verified. Only raw bytes are opaque.
	blk := n.Ctor()
	rd := Visit{Node: n, Leaf: !holdsRefs(blk)}
	_, opaque := blk.(*byteslice.ByteSlice)
	skipDecode := rd.Leaf && (opaque || w.leafPresenceOnly)
	rd.Unsure = skipDecode && !opaque
	if skipDecode && !w.keepBytes {
		if pf.has {
			rd.Found = pf.found
			return rd, nil
		}
		var err error
		rd.Found, err = w.store.GetBlockExists(ctx, n.Ref)
		return rd, err
	}

	// Read the stored bytes, keeping a copy the decode cannot overwrite.
	var data []byte
	var found bool
	var err error
	if pf.has {
		data, found = pf.data, pf.found
	} else {
		data, found, err = w.store.GetBlock(ctx, n.Ref)
	}
	if err != nil || !found {
		return rd, err
	}
	rd.Found = true
	if w.keepBytes {
		rd.Data = data
		if n.Xfrm != nil {
			data = slices.Clone(data)
		}
	}
	if skipDecode {
		return rd, nil
	}

	// Decode the block as its type, which must explain every byte.
	if n.Xfrm != nil {
		data, rd.DecodeErr = n.Xfrm.DecodeBlock(data)
	}
	if rd.DecodeErr == nil {
		if rd.DecodeErr = DecodeExact(blk, data); rd.DecodeErr == nil {
			rd.blk = blk
		}
	}
	if n.Guess && !certain(rd.blk, data) {
		rd.Unsure, rd.blk = true, nil
	}
	if rd.blk == nil {
		return rd, nil
	}

	// Extract the walk and held-only refs a write records, promoting any
	// legacy same-bucket Object root out of Held into Walk so it stays
	// consistent with objectRoot and is never demoted to kindForeign.
	edges, err := block.ExtractEdges(rd.blk)
	if err != nil {
		return rd, err
	}
	rd.Refs, rd.Held = promoteLocalObjectRoot(rd.blk, n.World, edges.Walk, edges.Held)

	// On a scanning walk, compare scanned hashes against both walk and held
	// edges so cross-bucket held refs are not duplicated into ScanExtra.
	if !w.scan {
		return rd, nil
	}
	typed := rd.Refs
	if len(rd.Held) != 0 {
		typed = append(slices.Clip(rd.Refs), rd.Held...)
	}
	rd.ScanMissed, rd.ScanExtra = refscan.Compare(typed, data)
	if len(rd.ScanMissed) != 0 {
		rd.ScanShape = refscan.Shape(data)
	}
	return rd, nil
}

// readUntyped reads one block the walk has no type for and scans its bytes
// for refs. Bytes that are not a message hold none. It keeps the stored bytes
// when the walker keeps them, and preserves the stored child list from the
// same store read so callers verifying untyped scans do not reread the block.
func (w *Walker) readUntyped(ctx context.Context, n Node, pf prefetchedBlock) (Visit, error) {
	// Read the stored bytes and child list, reusing prefetched data when available.
	rd := Visit{Node: n}
	var data []byte
	var found bool
	if pf.has {
		data, found = pf.data, pf.found
		if found && pf.hasStored {
			rd.StoredRefs = pf.storedRefs
			rd.RefsSource = pf.refsSource
			rd.HasStored = true
		}
	} else {
		stored, err := w.store.GetStoredBlock(ctx, n.Ref)
		if err != nil {
			return rd, err
		}
		if stored != nil {
			data, found = stored.Data, true
			rd.StoredRefs = stored.Refs
			rd.RefsSource = stored.RefsSource
			rd.HasStored = true
		}
	}
	if !found {
		return rd, nil
	}

	// Keep the stored bytes when requested and scan under the holder's transform.
	rd.Found = true
	if w.keepBytes {
		rd.Data = data
		if n.Xfrm != nil {
			data = slices.Clone(data)
		}
	}
	rd.ScanHits, rd.Opaque, rd.DecodeErr = refscan.Read(n.Xfrm, data)
	if rd.DecodeErr != nil {
		return rd, nil
	}

	// List the scanned refs.
	rd.Refs = make([]*block.BlockRef, len(rd.ScanHits))
	for i, hit := range rd.ScanHits {
		rd.Refs[i] = hit.Ref
	}
	return rd, nil
}

// certain reports whether blk, decoded from data under a guessed type, is as
// sure a Blob as its bytes allow: a Blob that validates, that is not an empty
// blob read from non-empty bytes, and that holds only the fields its types
// define. Any other type, or no block, is never certain. Bytes whose wire form
// is a valid Blob's still pass, such as a block of another type whose fields 1,
// 2 and 3 read as a raw blob's type, size and data. A stored child list bounds
// that case, since the merge never shrinks it: a block whose own writer listed
// its refs keeps every child that list records, and a decode that returns fewer
// refs is reported. A block with no stored list gets one from the guessed refs.
func certain(blk any, data []byte) bool {
	b, ok := blk.(*blob.Blob)
	if !ok || b.Validate() != nil || b.IsEmpty() && len(data) != 0 {
		return false
	}
	return b.DefinedFieldsOnly()
}

// certainWorld reports whether w carries at least one populated World store,
// changelog, or format field with valid refs, distinguishing a World from an
// arbitrary payload whose wire tags happen to decode.
func certainWorld(w *world_block.World) bool {
	// Reject malformed PrevChanges refs before checking populated fields.
	if prev := w.GetPrevChanges(); !prev.GetEmpty() {
		return prev.Validate(false) == nil
	}

	// Require at least one World-defining field to be populated.
	return w.GetObjectKeyValue().GetImplType() != 0 ||
		w.GetGraphKeyValue().GetImplType() != 0 ||
		w.GetLastChange().GetSeqno() != 0 ||
		w.GetLastChangeDisable() ||
		w.GetFormat() != 0
}

// holdsRefs reports whether a block of blk's type can reference other blocks.
func holdsRefs(blk any) bool {
	switch blk.(type) {
	case block.BlockWithRefs, block.BlockWithHeldRefs, block.BlockWithSubBlocks:
		return true
	}
	return false
}

// children returns the blocks blk references, each with the constructor and
// transform that decode it. values constructs the values of the tree blk
// belongs to, nil when they are untyped.
func (w *Walker) children(ctx context.Context, blk any, n Node, values block.Ctor) ([]Node, error) {
	// An Object declares its root's type through its own type. Only tree
	// blocks pass the tree's value constructor down.
	switch b := blk.(type) {
	case *world_block.Object:
		return w.objectRoot(ctx, b, n)
	case *kvtx_block.KeyValueStore, *kvtx_block_iavl.Node, *kvtx_block_okra.Root, *kvtx_block_okra.Page,
		*kvtx_block_pagetree.Root, *kvtx_block_pagetree.Page:
	default:
		values = nil
	}

	// Queue each ref with the constructor its holder declares, or the
	// tree's value constructor for a tree value. A ref with a transform id
	// reads under the conf the id names among those of its holder.
	var out []Node
	if holder, ok := blk.(block.BlockWithRefs); ok {
		refs, err := holder.GetBlockRefs()
		if err != nil {
			return nil, err
		}
		for _, id := range slices.Sorted(maps.Keys(refs)) {
			ref := refs[id]
			if ref.GetEmpty() {
				continue
			}
			xfrm, err := block.ResolveRefTransformer(n.Xfrm, ref)
			if err != nil {
				return nil, errors.Wrapf(err, "ref %s of %s", ref.MarshalString(), n.Ref.MarshalString())
			}
			ctor := holder.GetBlockRefCtor(id)
			if ctor == nil {
				ctor = kvtx_block.TreeValueCtor(blk, id, values)
			}
			if ctor == nil {
				reason := reflect.TypeOf(blk).String() + " ref " + strconv.FormatUint(uint64(id), 10)
				w.count(reason, ref)
				if w.scan {
					out = append(out, Node{Ref: ref, Untyped: reason, Xfrm: xfrm, World: n.World})
				}
				continue
			}
			out = append(out, Node{Ref: ref, Ctor: ctor, Xfrm: xfrm, World: n.World, values: values})
		}
	}

	// Queue the refs of each inline sub-block. A block that owns a tree, such
	// as a World or a git store, declares its tree's value type, and a tree
	// block passes its own down.
	if holder, ok := blk.(block.BlockWithSubBlocks); ok {
		subs := holder.GetSubBlocks()
		for _, id := range slices.Sorted(maps.Keys(subs)) {
			sub := subs[id]
			if sub == nil || sub.IsNil() {
				continue
			}
			subValues := kvtx_block.SubTreeValues(blk, id, values)
			subChildren, err := w.children(ctx, sub, n, subValues)
			if err != nil {
				return nil, err
			}
			out = append(out, subChildren...)
		}
	}
	return out, nil
}

// localObjectRoot returns the RootRef of o when it belongs to world's bucket
// (either empty BucketId or a legacy pre-normalization ref carrying world's
// own BucketId), or nil for an empty or cross-bucket root.
func localObjectRoot(o *world_block.Object, world *bucket.ObjectRef) *block.BlockRef {
	// Skip empty roots and roots belonging to a different bucket.
	root := o.GetRootRef()
	ref := root.GetRootRef()
	if ref.GetEmpty() {
		return nil
	}
	if root.GetBucketId() != "" && root.GetBucketId() != world.GetBucketId() {
		return nil
	}
	return ref
}

// promoteLocalObjectRoot moves a legacy same-bucket Object root from held into
// walk so Walk/Held classification agrees with objectRoot's descent.
func promoteLocalObjectRoot(blk any, world *bucket.ObjectRef, walk, held []*block.BlockRef) ([]*block.BlockRef, []*block.BlockRef) {
	// Only legacy Object blocks carrying world's own BucketId need promotion.
	o, ok := blk.(*world_block.Object)
	if !ok || o.GetRootRef().GetBucketId() == "" || len(held) == 0 {
		return walk, held
	}
	local := localObjectRoot(o, world)
	if local == nil {
		return walk, held
	}

	// Remove local from held and append it to walk if not already listed.
	keptHeld := make([]*block.BlockRef, 0, len(held))
	moved := false
	for _, ref := range held {
		if ref.EqualsRef(local) {
			moved = true
			continue
		}
		keptHeld = append(keptHeld, ref)
	}
	if !moved {
		return walk, held
	}
	if !slices.ContainsFunc(walk, local.EqualsRef) {
		walk = append(slices.Clip(walk), local)
	}
	return walk, keptHeld
}

// objectRoot returns the root of a World object, typed by the object's type.
func (w *Walker) objectRoot(ctx context.Context, o *world_block.Object, n Node) ([]Node, error) {
	// Skip empty roots, cross-bucket roots, and roots whose transform config
	// is stored as a separate block.
	root := o.GetRootRef()
	ref := localObjectRoot(o, n.World)
	if ref == nil {
		return nil, nil
	}
	if !root.GetTransformConfRef().GetEmpty() {
		w.count("object root with a transform config ref", ref)
		return nil, nil
	}

	// Resolve the root's type from the object's type. Only a scanning walk
	// goes on below a root it cannot type.
	ctor, reason, err := w.objectRootCtor(ctx, o.GetKey(), n.World)
	if err != nil {
		return nil, err
	}
	if ctor == nil {
		w.count(reason, ref)
		if !w.scan {
			return nil, nil
		}
	}

	// Decode the root with its own transform confs when the root names
	// them, and otherwise under the conf its ref names among the holder's.
	var xfrm block.Transformer
	if root.HasTransformTable() {
		xfrm, err = w.HeadTransformer(root, ref)
	} else {
		xfrm, err = block.ResolveRefTransformer(n.Xfrm, ref)
	}
	if err != nil {
		return nil, err
	}

	// Read a root with no type by its bytes.
	if ctor == nil {
		return []Node{{Ref: ref, Untyped: reason, Xfrm: xfrm, World: n.World}}, nil
	}
	return []Node{{Ref: ref, Ctor: ctor, Xfrm: xfrm, World: n.World}}, nil
}

// objectRootCtor returns the root constructor of the object at key from its
// type in world, or nil and the reason to count the root under.
func (w *Walker) objectRootCtor(ctx context.Context, key string, world *bucket.ObjectRef) (block.Ctor, string, error) {
	// Read the object type in world. The Visited reads each Object block
	// once, so a cache of types would rarely hit, and one kept across Worlds
	// would grow with every object and could give a type a later World
	// changed.
	tx, err := w.worldTypes(ctx, world)
	if err != nil {
		w.le.WithError(err).Warn("cannot open world to read object types")
		return nil, "object in an unreadable World", nil
	}
	typeID, err := world_types.GetObjectType(ctx, tx, key)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		w.le.WithError(err).Warnf("cannot read type of object %s", key)
		return nil, "object with an unreadable type", nil
	}
	if typeID == "" && w.rootType != nil {
		return w.rootType.Constructor, "", nil
	}
	if typeID == "" {
		return nil, "object without a type", nil
	}

	// The object's type ID identifies its root block's type.
	bt, err := w.lookup(ctx, typeID)
	if err != nil {
		return nil, "", errors.Wrapf(err, "look up block type %s", typeID)
	}
	if bt == nil {
		return nil, "object type " + typeID, nil
	}
	return bt.Constructor, "", nil
}

// worldTypes returns a read transaction on world, reopening the snapshot
// when world changed since the last lookup.
func (w *Walker) worldTypes(ctx context.Context, world *bucket.ObjectRef) (world.Tx, error) {
	// Reuse the snapshot of the same World.
	if w.typesTx != nil && w.typesWorld.EqualVT(world) {
		return w.typesTx, nil
	}

	// Open a snapshot of the World in place of the last one.
	w.Close()
	engine, err := world_block.OpenSnapshot(ctx, w.le, w.store, world)
	if err != nil {
		return nil, err
	}
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		_ = engine.Close()
		return nil, err
	}
	w.typesWorld, w.typesEngine, w.typesTx = world, engine, tx
	return tx, nil
}

// count records a ref whose type the walk cannot name.
func (w *Walker) count(reason string, ref *block.BlockRef) {
	u := w.untyped[reason]
	if u == nil {
		u = &Untyped{Sample: ref}
		w.untyped[reason] = u
	}
	u.Count++
	w.stops[ref.MarshalString()] = reason
}
