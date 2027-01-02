// Package s4wave_canvas defines the Canvas, a World object that places text,
// shapes, drawings and views of other World objects on a two-dimensional
// surface.
//
// A CanvasState holds nodes keyed by ID, user-drawn edges, a reference to the
// freeform stroke tree, the World graph links hidden on this canvas, and layout
// metadata for nodes a projection placed. A WORLD_OBJECT node holds only the
// key and the view path of the object it shows. Moving or resizing the node
// changes this canvas, never the object. An edge is a visual record of the
// canvas and not a World graph relationship. CanvasStorage is the stored form,
// with each node in its own block. CanvasResourceService gets, updates and
// watches the state, and the world subpackage registers the ObjectType that
// serves the Canvas.
package s4wave_canvas

import (
	"context"
	"maps"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// CanvasResource implements the CanvasResourceService SRPC interface.
type CanvasResource struct {
	ws     world.WorldState
	engine world.Engine
	objKey string
	// state is the current logical state. It is replaced, never changed in place.
	state *CanvasState
	// stored is the World revision state was read or written at, or nil while
	// state is not known to be stored.
	stored   *canvasRevision
	watch    *routine.RoutineContainer
	watchErr error
	closed   bool
	bcast    broadcast.Broadcast
	mux      srpc.Mux
}

// canvasRevision is a Canvas state and the object revision that holds it.
type canvasRevision struct {
	// state is the logical state.
	state *CanvasState
	// root is the object's root block holding state.
	root *block.BlockRef
	// rev is the object revision of root, or an earlier one.
	rev uint64
}

// EqualVT reports whether both revisions hold the same state at the same root.
func (r *canvasRevision) EqualVT(other *canvasRevision) bool {
	if r == nil || other == nil {
		return r == other
	}
	return r.rev == other.rev && r.root.EqualVT(other.root) && r.state.EqualVT(other.state)
}

type canvasWatchSnapshot struct {
	state *CanvasState
	err   error
}

// NewCanvasResource creates a new CanvasResource.
func NewCanvasResource(ws world.WorldState, engine world.Engine, objKey string, state *CanvasState) *CanvasResource {
	// Construct the Canvas resource with an initial logical state.
	if state == nil {
		state = &CanvasState{}
	}
	r := &CanvasResource{
		ws:     ws,
		engine: engine,
		objKey: objKey,
		state:  state,
	}

	// Watch the World object when the Canvas resource has a backing World,
	// watching again after a failed read.
	if ws != nil && objKey != "" {
		r.watch = routine.NewRoutineContainer(routine.WithRetry(&backoff.Backoff{}))
		r.watch.SetRoutine(r.watchCanvasWorld)
		r.watch.SetContext(context.Background(), false)
	}

	// Expose the Canvas resource through its RPC mux.
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterCanvasResourceService(mux, r)
	})
	return r
}

// GetMux returns the srpc mux for this resource.
func (r *CanvasResource) GetMux() srpc.Mux {
	return r.mux
}

// Close releases the canvas resource lifecycle.
func (r *CanvasResource) Close() {
	if r.watch != nil {
		r.watch.ClearContext()
	}
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		r.closed = true
		r.watchErr = context.Canceled
		broadcast()
	})
}

// GetCanvasState returns the current canvas state.
func (r *CanvasResource) GetCanvasState(_ context.Context, _ *GetCanvasStateRequest) (*GetCanvasStateResponse, error) {
	var state *CanvasState
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		state = r.state.CloneVT()
	})
	return &GetCanvasStateResponse{State: state}, nil
}

// UpdateCanvas applies a batch update to the canvas. With a World engine it
// applies to the stored state, so an edit made elsewhere since the last watch
// event stands.
func (r *CanvasResource) UpdateCanvas(ctx context.Context, req *UpdateCanvasRequest) (*UpdateCanvasResponse, error) {
	// Without a World engine this resource holds the only copy of the state.
	if r.engine == nil {
		var updated *CanvasState
		r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			updated = applyCanvasUpdate(r.state, req)
			r.state = updated
			broadcast()
		})
		return &UpdateCanvasResponse{State: updated.CloneVT()}, nil
	}

	// Commit the update, then publish it unless a later revision already was.
	updated, err := r.commitUpdate(ctx, req)
	if err != nil {
		return nil, errors.Wrap(err, "persist canvas state")
	}
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if r.stored != nil && r.stored.rev > updated.rev {
			return
		}
		r.state = updated.state
		r.stored = updated
		broadcast()
	})
	return &UpdateCanvasResponse{State: updated.state.CloneVT()}, nil
}

// applyCanvasUpdate returns current with the changes req makes.
func applyCanvasUpdate(current *CanvasState, req *UpdateCanvasRequest) *CanvasState {
	// Prepare a copy of the state to receive updates.
	updated := current.CloneVT()
	if updated.Nodes == nil {
		updated.Nodes = make(map[string]*CanvasNode)
	}

	// Set/update nodes.
	maps.Copy(updated.Nodes, req.GetSetNodes())

	// Remove nodes.
	for _, id := range req.GetRemoveNodeIds() {
		delete(updated.Nodes, id)
		delete(updated.LayoutMetadata, id)
	}

	// Add edges.
	updated.Edges = append(updated.Edges, req.GetAddEdges()...)

	// Remove edges by ID.
	removeEdges := req.GetRemoveEdgeIds()
	if len(removeEdges) > 0 {
		removeSet := make(map[string]struct{}, len(removeEdges))
		for _, id := range removeEdges {
			removeSet[id] = struct{}{}
		}
		filtered := updated.Edges[:0]
		for _, e := range updated.Edges {
			if _, ok := removeSet[e.GetId()]; !ok {
				filtered = append(filtered, e)
			}
		}
		updated.Edges = filtered
	}

	// Add hidden graph links, deduplicating by structured identity.
	if addHidden := req.GetAddHiddenGraphLinks(); len(addHidden) > 0 {
		existing := make(map[hiddenGraphLinkKey]struct{}, len(updated.HiddenGraphLinks)+len(addHidden))
		for _, link := range updated.HiddenGraphLinks {
			existing[newHiddenGraphLinkKey(link)] = struct{}{}
		}
		for _, link := range addHidden {
			if link == nil {
				continue
			}
			key := newHiddenGraphLinkKey(link)
			if _, ok := existing[key]; ok {
				continue
			}
			updated.HiddenGraphLinks = append(updated.HiddenGraphLinks, link.CloneVT())
			existing[key] = struct{}{}
		}
	}

	// Remove hidden graph links by structured identity.
	if removeHidden := req.GetRemoveHiddenGraphLinks(); len(removeHidden) > 0 {
		removeSet := make(map[hiddenGraphLinkKey]struct{}, len(removeHidden))
		for _, link := range removeHidden {
			removeSet[newHiddenGraphLinkKey(link)] = struct{}{}
		}
		filtered := updated.HiddenGraphLinks[:0]
		for _, link := range updated.HiddenGraphLinks {
			if _, ok := removeSet[newHiddenGraphLinkKey(link)]; !ok {
				filtered = append(filtered, link)
			}
		}
		updated.HiddenGraphLinks = filtered
	}

	// Set layout metadata for updated nodes.
	if setLayout := req.GetSetLayoutMetadata(); len(setLayout) > 0 {
		if updated.LayoutMetadata == nil {
			updated.LayoutMetadata = make(map[string]*CanvasLayoutMetadata, len(setLayout))
		}
		for id, meta := range setLayout {
			if meta == nil {
				continue
			}
			updated.LayoutMetadata[id] = meta.CloneVT()
		}
	}

	// Remove layout metadata for deleted nodes.
	for _, id := range req.GetRemoveLayoutMetadataNodeIds() {
		delete(updated.LayoutMetadata, id)
	}

	return updated
}

// WatchCanvasState streams canvas state changes.
func (r *CanvasResource) WatchCanvasState(_ *WatchCanvasStateRequest, strm SRPCCanvasResourceService_WatchCanvasStateStream) error {
	return broadcast.WatchBroadcastWithEqual(
		strm.Context(),
		&r.bcast,
		r.snapshotCanvasWatchLocked,
		func(snap *canvasWatchSnapshot) error {
			if snap.err != nil {
				return snap.err
			}
			return strm.Send(&WatchCanvasStateResponse{State: snap.state.CloneVT()})
		},
		canvasWatchSnapshotsEqual,
	)
}

// watchCanvasWorld publishes the Canvas state each time its object changes.
func (r *CanvasResource) watchCanvasWorld(ctx context.Context) error {
	err := s4wave_world.WatchWorldObject(ctx, r.ws, r.objKey, r.readCanvasWorldState, func(stored *canvasRevision, changed bool) error {
		if changed {
			r.setCanvasWatchState(stored)
		}
		return nil
	})
	r.setCanvasWatchError(err)
	return err
}

// readCanvasWorldState reads the Canvas state from its World object.
func (r *CanvasResource) readCanvasWorldState(ctx context.Context, objState world.ObjectState) (*canvasRevision, error) {
	// Read the revision first, so a write between the two reads leaves it early
	// and never late.
	_, rev, err := objState.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}

	// Read the Canvas logical state from the World object root.
	stored := &canvasRevision{rev: rev}
	_, _, err = world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		var uerr error
		stored.root = bcs.GetRef().Clone()
		stored.state, uerr = UnmarshalCanvasState(ctx, bcs)
		return uerr
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// setCanvasWatchState publishes the revision the watch read.
func (r *CanvasResource) setCanvasWatchState(stored *canvasRevision) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// A closed resource publishes nothing more.
		if r.closed {
			return
		}

		// Publish the state with the revision that holds it.
		r.state = stored.state
		r.stored = stored
		r.watchErr = nil
		broadcast()
	})
}

func (r *CanvasResource) setCanvasWatchError(err error) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if r.closed {
			return
		}
		r.watchErr = err
		broadcast()
	})
}

func (r *CanvasResource) snapshotCanvasWatchLocked() *canvasWatchSnapshot {
	if r.watchErr != nil {
		return &canvasWatchSnapshot{err: r.watchErr}
	}
	return &canvasWatchSnapshot{state: r.state.CloneVT()}
}

func canvasWatchSnapshotsEqual(a, b *canvasWatchSnapshot) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.err != nil || b.err != nil {
		if a.err == nil || b.err == nil {
			return false
		}
		return a.err.Error() == b.err.Error()
	}
	if a.state == nil || b.state == nil {
		return a.state == b.state
	}
	return a.state.EqualVT(b.state)
}

// commitUpdate applies req to the stored Canvas state in one write transaction
// and returns the committed revision.
func (r *CanvasResource) commitUpdate(ctx context.Context, req *UpdateCanvasRequest) (*canvasRevision, error) {
	// Open a write transaction and access the Canvas World object.
	wtx, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer wtx.Discard()
	writeState, found, err := wtx.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(writeState)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}

	// Take the published revision, whose state is the stored one while the
	// object keeps its root.
	var published *canvasRevision
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		published = r.stored
	})

	// Apply the update to the stored state, reading it only when another writer
	// changed it.
	next := &canvasRevision{}
	ref, _, err := world.AccessObjectState(ctx, writeState, true, func(bcs *block.Cursor) error {
		// Find the state at the object's root. A root with no block is empty.
		current := &CanvasState{}
		if root := bcs.GetRef(); published != nil && published.root.EqualVT(root) {
			current = published.state
		} else if !root.GetEmpty() {
			stored, err := UnmarshalCanvasState(ctx, bcs)
			if err != nil {
				return err
			}
			current = stored
		}

		// Write the updated state over it.
		next.state = applyCanvasUpdate(current, req)
		return WriteCanvasState(ctx, bcs, current, next.state)
	})
	if err != nil {
		return nil, err
	}

	// Commit the new root at its revision.
	next.root = ref.GetRootRef().Clone()
	if _, next.rev, err = writeState.GetRootRef(ctx); err != nil {
		return nil, err
	}
	if err := wtx.Commit(ctx); err != nil {
		return nil, err
	}
	return next, nil
}

type hiddenGraphLinkKey struct {
	subject   string
	predicate string
	object    string
	label     string
}

func newHiddenGraphLinkKey(link *HiddenGraphLink) hiddenGraphLinkKey {
	return hiddenGraphLinkKey{
		subject:   link.GetSubject(),
		predicate: link.GetPredicate(),
		object:    link.GetObject(),
		label:     link.GetLabel(),
	}
}

var _ SRPCCanvasResourceServiceServer = (*CanvasResource)(nil)
