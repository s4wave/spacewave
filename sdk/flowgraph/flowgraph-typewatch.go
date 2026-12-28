package s4wave_flowgraph

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
)

// watchedType identifies one registry entry a graph depends on.
type watchedType struct {
	// node is set for a node type, and clear for an object type.
	node bool
	// typeID is the type's ID in that registry.
	typeID string
}

// typeWatches holds one registry watch for each object type a graph's bound
// objects have and for each plugin node type its nodes use. A registration or
// release of any watched type sends one wake-up, so a stream of graph snapshots
// can derive its bindings and drafts again without polling.
type typeWatches struct {
	// b is the bus the registries answer on. b may be nil, in which case no
	// types are watched.
	b bus.Bus
	// engineID scopes each lookup to the granting World engine.
	engineID string
	// wake holds a pending registry change. It has room for one, since a second
	// change before the reader looks needs no second read.
	wake chan struct{}
	// releases holds the function that stops the watch of each type.
	// Only the stream's own goroutine reads or writes it.
	releases map[watchedType]func()
}

// newTypeWatches creates an empty set of watches.
func newTypeWatches(b bus.Bus, engineID string) *typeWatches {
	return &typeWatches{
		b:        b,
		engineID: engineID,
		wake:     make(chan struct{}, 1),
		releases: make(map[watchedType]func()),
	}
}

// notify records a registry change without blocking the registry's callback.
func (w *typeWatches) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// sync watches the type of each object the snapshot binds and each plugin node
// type it uses, and stops watching the types it no longer uses. It reports
// whether it added a watch, in which case the caller reads the snapshot again: a
// registry change before the watch began was not delivered. Adding watches
// discards the wake-ups they produced for the registrations already present.
func (w *typeWatches) sync(ctx context.Context, snapshot *FlowgraphSnapshot) (bool, error) {
	// Collect the types the snapshot depends on.
	if w.b == nil {
		return false, nil
	}
	want := make(map[watchedType]struct{})
	for _, binding := range snapshot.GetBindings() {
		if typeID := binding.GetTypeId(); typeID != "" {
			want[watchedType{typeID: typeID}] = struct{}{}
		}
	}
	for _, node := range snapshot.GetState().GetNodes() {
		if typeID := node.GetTypeId(); isPluginNodeTypeID(typeID) {
			want[watchedType{node: true, typeID: typeID}] = struct{}{}
		}
	}

	// Release the watches of types it no longer uses.
	for key, release := range w.releases {
		if _, ok := want[key]; !ok {
			release()
			delete(w.releases, key)
		}
	}

	// Watch each new type.
	var added bool
	for key := range want {
		if _, ok := w.releases[key]; ok {
			continue
		}
		release, err := w.watch(ctx, key)
		if err != nil {
			return false, err
		}
		w.releases[key] = release
		added = true
	}

	// Drop the wake-ups of the registrations already present.
	if added {
		select {
		case <-w.wake:
		default:
		}
	}
	return added, nil
}

// watch follows one type in its registry and returns the function that stops.
func (w *typeWatches) watch(ctx context.Context, key watchedType) (func(), error) {
	if key.node {
		return ExWatchFlowgraphNodeType(ctx, w.b, w.engineID, key.typeID, w.notify)
	}
	return s4wave_objecttype_registry.ExWatchObjectTypeMetadata(ctx, w.b, key.typeID, w.engineID, func(*s4wave_objecttype_registry.ObjectTypeMetadata) {
		w.notify()
	})
}

// close stops every watch.
func (w *typeWatches) close() {
	for key, release := range w.releases {
		release()
		delete(w.releases, key)
	}
}
