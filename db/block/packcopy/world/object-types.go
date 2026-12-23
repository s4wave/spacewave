package packcopy_world

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// worldRoot is one root of the World, whose graph types the Objects reached
// from it. The same key can have another type in another root, when the object
// was deleted and made again.
//
// A root's change log also holds the last few states of the objects it
// changed, and nothing records the type of one deleted since. Such a state is
// typed by its key's type in the root, or left untyped. The copy then keeps
// the refs its pack recorded, and lists a hole when the pack recorded none and
// the type does not decode it.
type worldRoot struct {
	// head is the root with the transform confs its blocks use.
	head *bucket.ObjectRef

	// mtx guards the fields below and is held through a lookup.
	mtx sync.Mutex
	// engine and tx read the root, nil until the first lookup.
	engine *world_block.Engine
	tx     world.WorldState
	// close ends tx.
	close func()
	// found holds the types a batch looked up by object key, empty for an
	// object without one. A decode takes its object's type out.
	found map[string]string
}

// worldRoot returns the World root of head, the same one for the same ref.
func (t *Typer) worldRoot(head *bucket.ObjectRef) *worldRoot {
	// Find the root by its ref, or add it.
	key := head.GetRootRef().MarshalString()
	t.mtx.Lock()
	defer t.mtx.Unlock()
	root, ok := t.worldRoots[key]
	if !ok {
		root = &worldRoot{head: head, found: make(map[string]string)}
		t.worldRoots[key] = root
	}
	return root
}

// Close ends the type lookups.
func (t *Typer) Close() {
	t.mtx.Lock()
	defer t.mtx.Unlock()
	for _, root := range t.worldRoots {
		root.mtx.Lock()
		if root.engine != nil {
			root.close()
			root.engine.Close()
			root.engine, root.tx, root.close = nil, nil, nil
		}
		root.mtx.Unlock()
	}
}

// objectType returns the type ID of the object key in root, empty for none.
func (t *Typer) objectType(ctx context.Context, key string, root *worldRoot) (string, error) {
	// A typer that listed the head knows the types it was asked for.
	if !t.lookup {
		return t.objects[key], nil
	}
	if typeID, ok := t.listed(key, root); ok || root == nil {
		return typeID, nil
	}

	// Take the type a batch looked up, or look it up alone. A type whose
	// graph blocks no source holds is unknown.
	root.mtx.Lock()
	defer root.mtx.Unlock()
	if typeID, ok := root.found[key]; ok {
		delete(root.found, key)
		return typeID, nil
	}
	types, err := t.lookupTypes(ctx, root, []string{key})
	if block.IsNotAvailable(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return types[0], nil
}

// listed returns the type the listing gives the object key in root.
func (t *Typer) listed(key string, root *worldRoot) (string, bool) {
	if root != t.head {
		return "", false
	}
	typeID, ok := t.objects[key]
	return typeID, ok
}

// lookupTypes reads the types of keys from root's graph. The caller holds
// root.mtx.
func (t *Typer) lookupTypes(ctx context.Context, root *worldRoot, keys []string) ([]string, error) {
	// Open the root on its first lookup, for as long as the Typer lives.
	if root.engine == nil {
		engine, err := world_block.OpenSnapshot(t.ctx, t.le, t.store, root.head)
		if err != nil {
			return nil, errors.Wrap(err, "open world snapshot")
		}
		tx, err := engine.NewTransaction(t.ctx, false)
		if err != nil {
			engine.Close()
			return nil, err
		}
		root.engine, root.tx, root.close = engine, tx, tx.Discard
	}
	return world_types.GetObjectTypeBatch(ctx, root.tx, keys)
}

// Waits reports whether data is an Object whose root's type needs a lookup.
func (t *Typer) Waits(typ any, data []byte) bool {
	_, ok := t.unlisted(typ, data)
	return ok
}

// unlisted returns the key of the Object in data when its type needs a lookup.
func (t *Typer) unlisted(typ any, data []byte) (string, bool) {
	// Only an Object of a World root has one.
	nt, ok := typ.(*nodeType)
	if !ok || !t.lookup || nt.world == nil {
		return "", false
	}
	obj, ok := nt.ctor().(*world_block.Object)
	if !ok {
		return "", false
	}

	// Read its key. Decode reports a block that does not decode.
	if nt.xfrm != nil {
		var err error
		if data, err = nt.xfrm.DecodeBlock(data); err != nil {
			return "", false
		}
	}
	if err := obj.UnmarshalVT(data); err != nil {
		return "", false
	}
	_, listed := t.listed(obj.GetKey(), nt.world)
	return obj.GetKey(), !listed
}

// Prepare looks up the types of the Objects in blocks together, so the graph
// pages they share are read once.
func (t *Typer) Prepare(ctx context.Context, blocks []packcopy.TypedData) error {
	// Collect the unlisted objects of each root.
	keys := make(map[*worldRoot][]string)
	for _, b := range blocks {
		if key, ok := t.unlisted(b.Type, b.Data); ok {
			root := b.Type.(*nodeType).world
			keys[root] = append(keys[root], key)
		}
	}

	// Look them up. When a graph block is missing, each object is looked up
	// alone, so only those under the missing block stay untyped.
	for root, keys := range keys {
		root.mtx.Lock()
		types, err := t.lookupTypes(ctx, root, keys)
		for i, typeID := range types {
			root.found[keys[i]] = typeID
		}
		root.mtx.Unlock()
		if err != nil && !block.IsNotAvailable(err) {
			return errors.Wrap(err, "look up object types")
		}
	}
	return nil
}
