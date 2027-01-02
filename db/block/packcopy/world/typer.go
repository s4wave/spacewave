// Package packcopy_world types the blocks of a World for a pack copy, so the
// copy learns the refs of a block whose store does not know them. It follows
// the World's own types: the World block, its object tree and graph, each
// Object, and each Object's root by the type the World's graph gives it.
package packcopy_world

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_iavl "github.com/s4wave/spacewave/db/kvtx/block/iavl"
	kvtx_block_okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

// defaultTypeLogInterval is how often NewWithOptions logs type-listing progress.
const defaultTypeLogInterval = 30 * time.Second

// RootTypes maps an object type ID to the constructor of its root block.
type RootTypes map[string]block.Ctor

// Typer types the blocks under one World head. It is safe for concurrent use.
type Typer struct {
	// le logs what the typer cannot type.
	le *logrus.Entry
	// store serves the World's blocks to the type lookups.
	store block.StoreOps
	// ctx ends the type lookups' World snapshots.
	ctx context.Context
	// lookup types an Object no listing names from its World root.
	lookup bool
	// scanUntyped reads the refs of a block without a known type from its bytes.
	scanUntyped bool
	// worlds holds the type of each World root by ref identity.
	worlds map[block.RefKey]*nodeType
	// objects holds the type ID of each object of the head by key. With
	// lookup set it may lack objects.
	objects map[string]string
	// head is the World root objects were listed from.
	head *worldRoot
	// roots maps object types to their root constructors.
	roots RootTypes
	// failed lists, sorted, the types whose listing failed in New. Their
	// unlisted objects stay untyped.
	failed []string

	// mtx guards xfrms, untyped and worldRoots.
	mtx sync.Mutex
	// xfrms caches transformers by marshaled config.
	xfrms map[string]block.Transformer
	// untyped counts the sightings of refs left without a type, by reason. A
	// block reached from several holders counts once per holder.
	untyped map[string]uint64
	// worldRoots holds each World root by ref identity.
	worldRoots map[block.RefKey]*worldRoot
}

// nodeType is the type of one block: what constructs it, what decodes its
// bytes, and the type of the values of the tree it belongs to.
type nodeType struct {
	// ctor constructs the block.
	ctor block.Ctor
	// xfrm decodes the stored bytes.
	xfrm block.Transformer
	// xfrmConf is the config xfrm was built from, nil for none.
	xfrmConf *block_transform.Config
	// xfrmTable holds the transform confs of a head that lists earlier ones,
	// whose transformer resolves the transform id of each ref below it, or
	// is nil. A state file names a transform by one config, so it does not
	// save such a type: a resume types the block again from its parent.
	xfrmTable *bucket.ObjectRef
	// values constructs the values of the tree, nil for none.
	values block.Ctor
	// objectRoot marks the root of an Object, typed by the object's type.
	objectRoot bool
	// world is the World root a block of the World's own trees was reached
	// from, nil for an Object's root and the blocks under it.
	world *worldRoot
}

// Kinds of block Kind reports.
const (
	// KindWorld is a World block.
	KindWorld = "world"
	// KindKeyValue is a key-value store block.
	KindKeyValue = "kvtx"
	// KindOkraRoot is an okra tree's root.
	KindOkraRoot = "okra-root"
	// KindOkraPage is an okra page, at any level.
	KindOkraPage = "okra-page"
	// KindIavl is an iavl tree node.
	KindIavl = "iavl"
	// KindPageTreeRoot is a page tree's root.
	KindPageTreeRoot = "pagetree-root"
	// KindPageTreePage is a page tree page, at any level.
	KindPageTreePage = "pagetree-page"
	// KindObject is a World Object.
	KindObject = "object"
	// KindObjectRoot is an Object's root.
	KindObjectRoot = "object-root"
	// KindOther is any other typed block.
	KindOther = "other"
)

// Kind reports what kind of block typ, a type the Typer gave, is, or empty
// for no type.
func (t *Typer) Kind(typ any) string {
	// Name an Object's root by its role, and any other block by its type.
	nt, ok := typ.(*nodeType)
	if !ok || nt == nil {
		return ""
	}
	if nt.objectRoot {
		return KindObjectRoot
	}
	switch nt.ctor().(type) {
	case *world_block.World:
		return KindWorld
	case *kvtx_block.KeyValueStore:
		return KindKeyValue
	case *kvtx_block_okra.Root:
		return KindOkraRoot
	case *kvtx_block_okra.Page:
		return KindOkraPage
	case *kvtx_block_iavl.Node:
		return KindIavl
	case *kvtx_block_pagetree.Root:
		return KindPageTreeRoot
	case *kvtx_block_pagetree.Page:
		return KindPageTreePage
	case *world_block.Object:
		return KindObject
	}
	return KindOther
}

// objectTypeReader is implemented by *world_block.EngineTx for batched object
// type discovery across the graph tree.
type objectTypeReader interface {
	// ReadObjectTypes maps live objects of typeIDs to their type IDs.
	ReadObjectTypes(ctx context.Context, typeIDs []string, onProgress func(world_block.ObjectTypeProgress)) (map[string]string, []string, error)
}

// New builds a Typer for the World roots in heads, the head first and then
// the earlier roots it retains. It reads the type of every object of a type in
// roots from a snapshot of the head read through store. An object only an
// earlier root holds has no listed type.
func New(ctx context.Context, le *logrus.Entry, store block.StoreOps, heads []*bucket.ObjectRef, roots RootTypes) (*Typer, error) {
	return NewWithOptions(ctx, le, store, heads, roots, nil)
}

// NewWithOptions builds a Typer like New while reporting periodic progress and
// source statistics during the batched type scan.
func NewWithOptions(ctx context.Context, le *logrus.Entry, store block.StoreOps, heads []*bucket.ObjectRef, roots RootTypes, opts *Options) (*Typer, error) {
	// Type each World root with its head's transform.
	if len(heads) == 0 {
		return nil, errors.New("no World head")
	}
	t := &Typer{
		le:          le,
		store:       store,
		ctx:         ctx,
		lookup:      opts != nil && opts.Lookup,
		scanUntyped: opts != nil && opts.ScanUntyped,
		worlds:      make(map[block.RefKey]*nodeType, len(heads)),
		objects:     make(map[string]string),
		roots:       roots,
		xfrms:       make(map[string]block.Transformer),
		untyped:     make(map[string]uint64),
		worldRoots:  make(map[block.RefKey]*worldRoot, len(heads)),
	}
	for _, h := range heads {
		if h.GetRootRef().GetEmpty() {
			continue
		}
		xfrm, table, err := t.headTransformer(h, h.GetRootRef())
		if err != nil {
			return nil, err
		}
		t.worlds[h.GetRootRef().Key()] = &nodeType{
			ctor:      world_block.NewWorldBlock,
			xfrm:      xfrm,
			xfrmConf:  h.GetTransformConf(),
			xfrmTable: table,
			world:     t.worldRoot(h),
		}
	}
	head := heads[0]
	t.head = t.worldRoot(head)

	// Read a listing saved for these heads, and list only the types it lacks.
	// List every type when it is missing, stale or damaged.
	sortedTypes := slices.Sorted(maps.Keys(roots))
	unlisted := sortedTypes
	var listingPath string
	if opts != nil {
		listingPath = opts.ListingPath
	}
	if listingPath != "" {
		start := time.Now()
		objects, missing, err := loadTypeListing(listingPath, heads, sortedTypes)
		if err != nil {
			le.WithError(err).WithField("path", listingPath).Warn("read the type listing file; listing again")
		}
		if objects != nil {
			t.objects = objects
			unlisted = missing
			le.WithFields(logrus.Fields{
				"objects":  len(objects),
				"types":    len(roots),
				"unlisted": unlisted,
				"path":     listingPath,
				"took":     time.Since(start).Round(time.Millisecond).String(),
			}).Info("read the world's object types from the listing file")
			if len(unlisted) == 0 {
				return t, nil
			}
		}
	}

	// Leave the other objects to their lookups.
	if t.lookup {
		return t, nil
	}

	// Open a snapshot of the head with a decoded block cache.
	engine, err := world_block.OpenSnapshot(ctx, le, store, head)
	if err != nil {
		return nil, errors.Wrap(err, "open world snapshot")
	}
	defer engine.Close()
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Configure progress logging interval and optional source stats.
	interval := defaultTypeLogInterval
	var statsFn func() logrus.Fields
	if opts != nil {
		if opts.ProgressInterval > 0 {
			interval = opts.ProgressInterval
		}
		statsFn = opts.Stats
	}

	// Read every unlisted type using the World's batched graph scanner while
	// logging periodic progress with optional cache and remote counters.
	start := time.Now()
	lastLog := start
	reader, ok := tx.(objectTypeReader)
	if !ok {
		return nil, errors.Errorf("world snapshot tx %T does not implement ReadObjectTypes", tx)
	}
	objects, failed, err := reader.ReadObjectTypes(ctx, unlisted, func(p world_block.ObjectTypeProgress) {
		// Throttle progress logs to interval.
		now := time.Now()
		if now.Sub(lastLog) < interval {
			return
		}
		lastLog = now

		// Emit progress counts with optional cache and remote fields.
		fields := logrus.Fields{
			"types-done":    p.TypesDone,
			"types-total":   p.TypesTotal,
			"types-present": p.TypesPresent,
			"types-failed":  p.TypesFailed,
			"objects":       p.Objects,
			"elapsed":       now.Sub(start).Round(time.Second).String(),
		}
		if p.TypeID != "" {
			fields["type"] = p.TypeID
		}
		if statsFn != nil {
			maps.Copy(fields, statsFn())
		}
		le.WithFields(fields).Info("listing world object types")
	})
	if err != nil {
		return nil, err
	}

	// Add the resolved objects to the listed ones and log the summary.
	maps.Copy(t.objects, objects)
	t.failed = failed
	fields := logrus.Fields{
		"objects":      len(t.objects),
		"types":        len(roots),
		"types-failed": len(t.failed),
		"took":         time.Since(start).Round(time.Millisecond).String(),
	}
	if statsFn != nil {
		maps.Copy(fields, statsFn())
	}
	le.WithFields(fields).Info("read the world's object types")

	// Save a complete listing for the next run. A failed save costs only the
	// next run's listing.
	if listingPath != "" && len(t.failed) == 0 {
		start := time.Now()
		size, err := saveTypeListing(listingPath, heads, sortedTypes, t.objects)
		if err != nil {
			le.WithError(err).WithField("path", listingPath).Warn("save the type listing file")
		} else {
			le.WithFields(logrus.Fields{
				"path":  listingPath,
				"bytes": size,
				"took":  time.Since(start).Round(time.Millisecond).String(),
			}).Info("saved the world's object types to the listing file")
		}
	}
	return t, nil
}

// FailedTypes returns the types whose listing failed, sorted. A copy that
// must not hole a reachable object refuses to start while any failed.
func (t *Typer) FailedTypes() []string {
	return slices.Clone(t.failed)
}

// Untyped returns the counts of refs left untyped, by reason.
func (t *Typer) Untyped() map[string]uint64 {
	t.mtx.Lock()
	defer t.mtx.Unlock()
	return maps.Clone(t.untyped)
}

// RootType returns the World's type for a World root, nil for another root.
func (t *Typer) RootType(ref *block.BlockRef) any {
	if nt, ok := t.worlds[ref.Key()]; ok {
		return nt
	}
	return nil
}

// Decode decodes a block by its type and returns its refs, typed where the
// block declares its children's types, and its held-only refs.
func (t *Typer) Decode(ctx context.Context, typ any, ref *block.BlockRef, data []byte) (packcopy.Decoded, bool, error) {
	// Decode only a type the Typer gave.
	var dec packcopy.Decoded
	if st, ok := typ.(*scanType); ok {
		return t.decodeScan(st.xfrm, data), true, nil
	}
	nt, ok := typ.(*nodeType)
	if !ok {
		return dec, false, nil
	}

	// A type that cannot hold refs is a leaf. Look for hashes in its bytes,
	// since the type may be wrong. Bytes the transform refuses may hide any.
	encoded := data
	if leaf := nt.ctor(); !holdsRefs(leaf) {
		if nt.xfrm != nil {
			plain, err := nt.xfrm.DecodeBlock(data)
			if err != nil {
				t.count("undecodable leaf bytes")
				return t.undecoded(nt, encoded)
			}
			data = plain
		}
		if t.scanUntyped {
			t.addScan(&dec, leaf, nt.xfrm, data)
			return dec, true, nil
		}
		dec.Named = namedRefs(data, nil)
		return dec, true, nil
	}

	// Decode the bytes by the type.
	if nt.xfrm != nil {
		var err error
		if data, err = nt.xfrm.DecodeBlock(data); err != nil {
			t.count("undecodable bytes")
			return t.undecoded(nt, encoded)
		}
	}
	blk := nt.ctor()
	if err := blk.UnmarshalVT(data); err != nil {
		t.count("undecodable block")
		return t.undecoded(nt, encoded)
	}

	// Take the refs a write records, then type each from the block.
	edges, err := block.ExtractEdges(blk)
	if err != nil {
		t.count("refs not extracted")
		return t.undecoded(nt, encoded)
	}
	kids, err := t.children(ctx, blk, nt, nt.values)
	if err != nil {
		return dec, false, err
	}

	// Return each recorded ref with the type its holder gives it, then any
	// typed child the write did not record.
	types := make(map[block.RefKey]any, len(kids))
	for _, kid := range kids {
		types[kid.Ref.Key()] = kid.Type
	}
	dec.Refs = make([]packcopy.TypedRef, 0, len(edges.Walk)+len(kids))
	seen := make(map[block.RefKey]struct{}, len(edges.Walk))
	for _, r := range edges.Walk {
		k := r.Key()
		seen[k] = struct{}{}
		dec.Refs = append(dec.Refs, packcopy.TypedRef{Ref: r, Type: types[k]})
	}
	for _, kid := range kids {
		k := kid.Ref.Key()
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			dec.Refs = append(dec.Refs, kid)
		}
	}

	// Keep the held-only refs that no walk follows.
	for _, r := range edges.Held {
		if _, ok := seen[r.Key()]; !ok {
			dec.Held = append(dec.Held, r)
		}
	}

	// Look for refs and hashes that none of them names.
	if t.scanUntyped {
		t.addScan(&dec, blk, nt.xfrm, data)
		return dec, true, nil
	}
	known := make(map[block.RefKey]struct{}, len(dec.Refs)+len(dec.Held))
	for _, r := range dec.Refs {
		known[r.Ref.Key()] = struct{}{}
	}
	for _, r := range dec.Held {
		known[r.Key()] = struct{}{}
	}
	dec.Named = namedRefs(data, known)
	return dec, true, nil
}

// undecoded answers Decode for a block that nt does not decode: what a scan of
// its stored bytes finds, or nothing when the Typer does not scan.
func (t *Typer) undecoded(nt *nodeType, encoded []byte) (packcopy.Decoded, bool, error) {
	if !t.scanUntyped {
		return packcopy.Decoded{}, false, nil
	}
	return t.decodeScan(nt.xfrm, encoded), true, nil
}

// holdsRefs reports whether a block of blk's type can reference other blocks.
func holdsRefs(blk any) bool {
	switch blk.(type) {
	case block.BlockWithRefs, block.BlockWithHeldRefs, block.BlockWithSubBlocks:
		return true
	}
	return false
}

// children returns the typed children of a decoded block.
func (t *Typer) children(ctx context.Context, blk any, nt *nodeType, values block.Ctor) ([]packcopy.TypedRef, error) {
	// Objects declare their roots' types through the World graph. Only tree
	// blocks pass the tree's value constructor down.
	switch b := blk.(type) {
	case *world_block.Object:
		return t.objectRoot(ctx, b, nt)
	case *kvtx_block.KeyValueStore, *kvtx_block_iavl.Node, *kvtx_block_okra.Root, *kvtx_block_okra.Page,
		*kvtx_block_pagetree.Root, *kvtx_block_pagetree.Page:
	default:
		values = nil
	}

	// Type each ref by the constructor its holder declares, or the tree's
	// value constructor for a tree value. A ref with a transform id decodes
	// under the conf the id names among those of its holder.
	var out []packcopy.TypedRef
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
			ctor := holder.GetBlockRefCtor(id)
			if ctor == nil {
				ctor = kvtx_block.TreeValueCtor(blk, id, values)
			}
			if ctor == nil {
				t.count("untyped ref")
				typ := t.scan(nt.xfrm, ref)
				if head, ok := blk.(*bucket.ObjectRef); ok {
					typ = t.scanRoot(head, nt.xfrm)
				}
				out = append(out, packcopy.TypedRef{Ref: ref, Type: typ})
				continue
			}
			xfrm, err := block.ResolveRefTransformer(nt.xfrm, ref)
			if err != nil {
				return nil, errors.Wrapf(err, "ref %s", ref.MarshalString())
			}
			typ := &nodeType{
				ctor:      ctor,
				xfrm:      xfrm,
				xfrmConf:  nt.xfrmConf,
				xfrmTable: nt.xfrmTable,
				values:    values,
				world:     nt.world,
			}
			out = append(out, packcopy.TypedRef{Ref: ref, Type: typ})
		}
	}

	// Type the refs of each inline sub-block. A block that owns a tree, such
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
			kids, err := t.children(ctx, sub, nt, subValues)
			if err != nil {
				return nil, err
			}
			out = append(out, kids...)
		}
	}
	return out, nil
}

// objectRoot returns an Object's root, typed by the object's type.
func (t *Typer) objectRoot(ctx context.Context, o *world_block.Object, nt *nodeType) ([]packcopy.TypedRef, error) {
	// A root in another bucket is not a ref of this block.
	root := o.GetRootRef()
	if root.GetRootRef().GetEmpty() || root.GetBucketId() != "" {
		return nil, nil
	}
	ref := root.GetRootRef()
	if !root.GetTransformConfRef().GetEmpty() {
		t.count("object root with a transform config ref")
		return []packcopy.TypedRef{{Ref: ref, Type: t.scanRoot(root, nt.xfrm)}}, nil
	}

	// Type the root by the object's type.
	typeID, err := t.objectType(ctx, o.GetKey(), nt.world)
	if err != nil {
		return nil, errors.Wrapf(err, "type of object %s", o.GetKey())
	}
	if typeID == "" {
		t.count("object without a listed type")
		return []packcopy.TypedRef{{Ref: ref, Type: t.scanRoot(root, nt.xfrm)}}, nil
	}
	ctor := t.roots[typeID]
	if ctor == nil {
		t.count("object type " + typeID)
		return []packcopy.TypedRef{{Ref: ref, Type: t.scanRoot(root, nt.xfrm)}}, nil
	}

	// Decode the root with its own transform confs when the root declares
	// them, and otherwise under the conf its ref names among the holder's.
	if root.HasTransformTable() {
		xfrm, table, err := t.headTransformer(root, ref)
		if err != nil {
			return nil, err
		}
		return []packcopy.TypedRef{{Ref: ref, Type: &nodeType{ctor: ctor, xfrm: xfrm, xfrmConf: root.GetTransformConf(), xfrmTable: table, objectRoot: true}}}, nil
	}
	xfrm, err := block.ResolveRefTransformer(nt.xfrm, ref)
	if err != nil {
		return nil, errors.Wrapf(err, "object root %s", ref.MarshalString())
	}
	return []packcopy.TypedRef{{Ref: ref, Type: &nodeType{ctor: ctor, xfrm: xfrm, xfrmConf: nt.xfrmConf, xfrmTable: nt.xfrmTable, objectRoot: true}}}, nil
}

// headTransformer returns the transformer of the block ref names under the
// transform confs of head, and the table of those confs, or nil when head
// lists no earlier ones: the head's conf for a ref without a transform id, and
// the conf the id names otherwise. The transformer of a conf table is built
// once per table.
func (t *Typer) headTransformer(head *bucket.ObjectRef, ref *block.BlockRef) (block.Transformer, *bucket.ObjectRef, error) {
	// A head with one conf and no id reads as its conf alone.
	if head.GetTransformConfId() == 0 && len(head.GetEarlierTransformConfs()) == 0 {
		xfrm, err := t.transformer(head.GetTransformConf())
		if err != nil {
			return nil, nil, err
		}
		xfrm, err = block.ResolveRefTransformer(xfrm, ref)
		return xfrm, nil, err
	}

	// Key the cache by the bytes of the conf table.
	table := &bucket.ObjectRef{
		TransformConf:         head.GetTransformConf(),
		TransformConfId:       head.GetTransformConfId(),
		EarlierTransformConfs: head.GetEarlierTransformConfs(),
	}
	data, err := table.MarshalVT()
	if err != nil {
		return nil, nil, err
	}
	key := "head:" + string(data)

	// Reuse a built transformer of the table, or build and keep one.
	t.mtx.Lock()
	xfrm, ok := t.xfrms[key]
	if !ok {
		set, err := block_transform.NewTransformerForHead(controller.ConstructOpts{Logger: t.le}, transform_all.BuildFactorySet(), table)
		if err != nil {
			t.mtx.Unlock()
			return nil, nil, errors.Wrap(err, "build world transform")
		}
		xfrm = set
		t.xfrms[key] = xfrm
	}
	t.mtx.Unlock()

	// Resolve the conf the ref names.
	xfrm, err = block.ResolveRefTransformer(xfrm, ref)
	return xfrm, table, err
}

// transformer returns the transformer for conf, built once per config.
func (t *Typer) transformer(conf *block_transform.Config) (block.Transformer, error) {
	// Key the cache by the config's bytes.
	data, err := conf.MarshalVT()
	if err != nil {
		return nil, err
	}

	// Reuse a built transformer, or build and keep one.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if xfrm, ok := t.xfrms[string(data)]; ok {
		return xfrm, nil
	}
	xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: t.le}, transform_all.BuildFactorySet(), conf)
	if err != nil {
		return nil, errors.Wrap(err, "build world transform")
	}
	t.xfrms[string(data)] = xfrm
	return xfrm, nil
}

// count counts one ref or block left untyped.
func (t *Typer) count(reason string) {
	t.mtx.Lock()
	t.untyped[reason]++
	t.mtx.Unlock()
}

// _ checks the interfaces a copy finds on its Typer.
var (
	_ packcopy.SavingTyper = (*Typer)(nil)
	_ packcopy.BatchTyper  = (*Typer)(nil)
)
