package resource_world

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/db/blocktype"
	"github.com/s4wave/spacewave/db/world"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// declareFunc reads what root bodies of one type declare, in body order.
type declareFunc func(ctx context.Context, bodies [][]byte) ([]*s4wave_world.ObjectDeclaration, error)

// typeTraits is what a World type's bodies declare about their objects.
type typeTraits struct {
	// traits are the type's declared traits (nil when nobody declares any).
	traits *s4wave_objecttype_registry.ObjectTypeTraits
	// internal reports a type of bookkeeping objects browsers hide.
	internal bool
	// blockType is the host block type that decodes the type's bodies, nil
	// when a plugin or nobody owns the type.
	blockType blocktype.BlockType
	// declare reads bodies' declarations (nil when traits declare nothing).
	declare declareFunc
}

// declares reports a type whose bodies declare anything a listing shows.
func (t typeTraits) declares() bool {
	return t.declare != nil && t.traits.Declares()
}

// lookupTypeTraits resolves typeID's traits once. A host block type declares
// them through the World trait interfaces and the host decodes its bodies. A
// type a plugin registered declares them in its registration metadata and the
// plugin decodes its bodies. A type nobody knows declares nothing, so its
// objects list by key and it is not internal.
func lookupTypeTraits(ctx context.Context, b bus.Bus, typeID string) (typeTraits, error) {
	// A Resource mounted without a bus knows no types.
	if b == nil {
		return typeTraits{}, nil
	}

	// Decode in the host when its block types include typeID.
	bt, err := lookupHostBlockType(ctx, b, typeID)
	if err != nil || bt != nil {
		return blockTypeTraits(bt), err
	}

	// Otherwise read the registering plugin's metadata from the registry.
	md, err := s4wave_objecttype_registry.ExLookupObjectTypeMetadata(ctx, b, typeID)
	if err != nil {
		return typeTraits{}, err
	}
	return pluginTypeTraits(b, typeID, md), nil
}

// lookupHostBlockType returns the host block type registered as typeID, or
// nil. A block type is a stateless constructor, so it outlives the directive
// reference.
func lookupHostBlockType(ctx context.Context, b bus.Bus, typeID string) (blocktype.BlockType, error) {
	// Ask the host's block type controllers once, keeping only the value.
	btv, _, ref, err := bus.ExecOneOffTyped[blocktype.LookupBlockTypeValue](ctx, b, blocktype.NewLookupBlockType(typeID), bus.ReturnWhenIdle(), nil)
	if err != nil {
		return nil, err
	}
	if ref != nil {
		ref.Release()
	}
	if btv == nil {
		return nil, nil
	}
	return btv.GetValue(), nil
}

// blockTypeTraits returns the traits a host block type declares, or none for
// a nil one.
func blockTypeTraits(bt blocktype.BlockType) typeTraits {
	if bt == nil {
		return typeTraits{}
	}
	tr := newTypeTraits(s4wave_objecttype_registry.BlockTypeMetadata(bt), func(_ context.Context, bodies [][]byte) ([]*s4wave_world.ObjectDeclaration, error) {
		return s4wave_world.DeclareBodies(bt, bodies), nil
	})
	tr.blockType = bt
	return tr
}

// pluginTypeTraits returns the traits registered metadata md declares, which
// the plugin that registered typeID reads from bodies. A nil md is a type
// nobody registered, which declares nothing.
func pluginTypeTraits(b bus.Bus, typeID string, md *s4wave_objecttype_registry.ObjectTypeMetadata) typeTraits {
	if md == nil {
		return typeTraits{}
	}
	return newTypeTraits(md, func(ctx context.Context, bodies [][]byte) ([]*s4wave_world.ObjectDeclaration, error) {
		return declarePluginBodies(ctx, b, typeID, bodies)
	})
}

// newTypeTraits builds the traits md declares, read through declare.
func newTypeTraits(md *s4wave_objecttype_registry.ObjectTypeMetadata, declare declareFunc) typeTraits {
	return typeTraits{
		traits:   md.GetTraits(),
		internal: md.GetVisibility() == s4wave_objecttype_registry.ObjectTypeVisibility_OBJECT_TYPE_VISIBILITY_INTERNAL,
		declare:  declare,
	}
}

// declarePluginBodies asks the plugin that registered typeID what bodies
// declare. A plugin that is gone or fails declares nothing, so one failing
// plugin leaves only its own objects listed by key.
func declarePluginBodies(ctx context.Context, b bus.Bus, typeID string, bodies [][]byte) ([]*s4wave_world.ObjectDeclaration, error) {
	// Find the registered type. A plugin that is gone is not registered.
	ot, otRef, err := objecttype.ExLookupObjectType(ctx, b, typeID)
	if err != nil {
		return nil, err
	}
	if otRef != nil {
		defer otRef.Release()
	}

	// Ask its owner, treating a failure as nothing declared.
	if d, ok := ot.(objecttype.BodyDeclarer); ok {
		out, err := d.DeclareBodies(ctx, bodies)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return s4wave_objecttype_registry.EmptyDeclarations(len(bodies)), nil
}

// traitKey names one type in the registry scope of one World engine.
type traitKey struct {
	// engineID is the engine whose demanded plugins scope the registry.
	engineID string
	// typeID is the World object type.
	typeID string
}

// typeTraitEntry is one type's traits, current as of the registry's last
// answer. The cache's mutex guards tr.
type typeTraitEntry struct {
	// tr is the type's traits.
	tr typeTraits
	// release stops the registry watch, nil for a host block type.
	release func()
}

// typeTraitCache holds each type's traits for the life of the Resource that
// owns it. A host block type resolves once, since the host's block types do
// not change while the process runs. Any other type holds a registry metadata
// watch, so a plugin registering, replacing or releasing the type changes the
// entry when the registry answers, without an expiry. close releases every
// watch, and a cache used after close resolves each lookup afresh. The cache
// holds one entry per type and engine it was asked about.
type typeTraitCache struct {
	// b resolves block types and registry lookups.
	b bus.Bus
	// mtx guards m, closed and each entry's traits.
	mtx sync.Mutex
	// m holds the resolved entries.
	m map[traitKey]*typeTraitEntry
	// closed reports that close released the watches.
	closed bool
}

// newTypeTraitCache builds an empty cache over the bus.
func newTypeTraitCache(b bus.Bus) *typeTraitCache {
	return &typeTraitCache{b: b, m: make(map[traitKey]*typeTraitEntry)}
}

// get returns the traits of typeID in the engine scope ctx carries, resolving
// and watching it on first use.
func (c *typeTraitCache) get(ctx context.Context, typeID string) (typeTraits, error) {
	// Reuse an entry; a closed cache or one without a bus resolves afresh.
	key := traitKey{engineID: objecttype.EngineIDFromContext(ctx), typeID: typeID}
	c.mtx.Lock()
	if entry := c.m[key]; entry != nil {
		tr := entry.tr
		c.mtx.Unlock()
		return tr, nil
	}
	closed := c.closed
	c.mtx.Unlock()
	if closed || c.b == nil {
		return lookupTypeTraits(ctx, c.b, typeID)
	}

	// Resolve a host block type once, or watch the registry for anything
	// else. The watch delivers the current registration before it returns.
	entry, err := c.resolve(ctx, key)
	if err != nil {
		return typeTraits{}, err
	}

	// Keep the first entry resolved for the key, and release a duplicate
	// watch or one a close raced with.
	c.mtx.Lock()
	kept, drop := entry, c.closed
	if prev := c.m[key]; prev != nil {
		kept, drop = prev, true
	} else if !drop {
		c.m[key] = entry
	}
	tr := kept.tr
	c.mtx.Unlock()
	if drop && entry.release != nil {
		entry.release()
	}
	return tr, nil
}

// resolve builds the entry for key: a host block type's traits, or a watch
// on the registry metadata that keeps the entry current.
func (c *typeTraitCache) resolve(ctx context.Context, key traitKey) (*typeTraitEntry, error) {
	// A host block type never changes, so it needs no watch.
	bt, err := lookupHostBlockType(ctx, c.b, key.typeID)
	if err != nil {
		return nil, err
	}
	if bt != nil {
		return &typeTraitEntry{tr: blockTypeTraits(bt)}, nil
	}

	// Follow the registration of any other type.
	entry := &typeTraitEntry{}
	update := func(md *s4wave_objecttype_registry.ObjectTypeMetadata) {
		tr := pluginTypeTraits(c.b, key.typeID, md)
		c.mtx.Lock()
		entry.tr = tr
		c.mtx.Unlock()
	}
	entry.release, err = s4wave_objecttype_registry.ExWatchObjectTypeMetadata(ctx, c.b, key.typeID, key.engineID, update)
	if err != nil {
		return nil, err
	}
	return entry, nil
}

// close releases every registry watch. Later lookups resolve afresh.
func (c *typeTraitCache) close() {
	// Detach the entries under the lock, then release outside it, since a
	// release can deliver a final value that takes the lock.
	c.mtx.Lock()
	entries := c.m
	c.m, c.closed = nil, true
	c.mtx.Unlock()
	for _, entry := range entries {
		if entry.release != nil {
			entry.release()
		}
	}
}

// entries returns counts as SDK entries marked with their types' traits.
func (c *typeTraitCache) entries(ctx context.Context, counts []*world.TypeCount) ([]*s4wave_world.TypeCountEntry, error) {
	out := make([]*s4wave_world.TypeCountEntry, len(counts))
	for i, tc := range counts {
		tr, err := c.get(ctx, tc.GetTypeId())
		if err != nil {
			return nil, err
		}
		out[i] = &s4wave_world.TypeCountEntry{TypeId: tc.GetTypeId(), Count: tc.GetCount(), Internal: tr.internal}
	}
	return out, nil
}

// listTypeCountEntries returns the type counts of ws with their traits.
func listTypeCountEntries(ctx context.Context, traits *typeTraitCache, ws world.WorldState) ([]*s4wave_world.TypeCountEntry, error) {
	counts, err := ws.ListTypeCounts(ctx)
	if err != nil {
		return nil, err
	}
	return traits.entries(ctx, counts)
}

// watchTypeCountEntries sends every type count of ws with its traits, then the
// counts each change moves, as world.WatchTypeCounts steps them.
func watchTypeCountEntries(ctx context.Context, traits *typeTraitCache, ws world.WorldState, send func(*s4wave_world.WatchTypeCountsResponse) error) error {
	return world.WatchTypeCounts(ctx, ws, func(seqno uint64, counts []*world.TypeCount) error {
		entries, err := traits.entries(ctx, counts)
		if err != nil {
			return err
		}
		return send(&s4wave_world.WatchTypeCountsResponse{TypeCounts: entries, Seqno: seqno})
	})
}

// objectDeclarations returns what each key's body declares, in key order, when
// the type declares anything, and nil otherwise. It reads each budgeted page
// of bodies once and hands the page to the type's owner in one call. A
// missing or withheld body declares nothing, so the client shows its key.
func objectDeclarations(ctx context.Context, ws world.WorldState, bodyCursor *world.ObjectBodyCursor, tr typeTraits, keys []string) ([]*s4wave_world.ObjectDeclaration, error) {
	if !tr.declares() || len(keys) == 0 {
		return nil, nil
	}
	out := make([]*s4wave_world.ObjectDeclaration, 0, len(keys))
	for start := 0; start < len(keys); {
		// Read one budgeted page of bodies, reusing unchanged bodies on read-only mounts.
		var (
			bodies   []*world.ObjectBody
			consumed uint32
			err      error
		)
		if bodyCursor != nil && ws.GetReadOnly() {
			bodies, consumed, _, err = bodyCursor.ReadStatePage(ctx, ws, keys[start:], objectBodiesBatchBudget)
		} else {
			bodies, consumed, _, err = ws.GetObjectBodiesBatchPage(ctx, keys[start:], objectBodiesBatchBudget)
		}
		if err != nil {
			return nil, err
		}

		// Declare the page's present bodies in one call.
		var raw [][]byte
		var at []int
		for i, body := range bodies {
			if body.Exists && len(body.Body) != 0 {
				raw = append(raw, body.Body)
				at = append(at, i)
			}
		}
		page := s4wave_objecttype_registry.EmptyDeclarations(len(bodies))
		if len(raw) != 0 {
			ds, err := tr.declare(ctx, raw)
			if err != nil {
				return nil, err
			}
			for k, i := range at {
				if k < len(ds) && ds[k] != nil {
					page[i] = ds[k]
				}
			}
		}
		out = append(out, page...)
		if consumed == 0 {
			break
		}
		start += int(consumed)
	}
	return out, nil
}

// declarationTitles returns the titles of ds when the type declares titles.
func declarationTitles(tr typeTraits, ds []*s4wave_world.ObjectDeclaration) []string {
	if !tr.traits.GetTitled() || ds == nil {
		return nil
	}
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.GetTitle()
	}
	return out
}

// declarationStates returns the states of ds when the type declares states.
func declarationStates(tr typeTraits, ds []*s4wave_world.ObjectDeclaration) []string {
	if !tr.traits.GetStateful() || ds == nil {
		return nil
	}
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.GetState()
	}
	return out
}
