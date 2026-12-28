package s4wave_flowgraph

import (
	"context"
	"errors"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// FlowgraphResource exposes an authored graph through its granted World capability.
type FlowgraphResource struct {
	// ws preserves the granting mount's snapshot and write authority.
	ws world.WorldState
	// engine opens transactions when the granting mount permits edits.
	engine world.Engine
	// bus resolves the object types of bound objects. It may be nil, in
	// which case every bound object's type is unregistered.
	bus bus.Bus
	// engineID scopes the object type lookup to the granting World engine.
	engineID string
	// key identifies this independently addressed graph.
	key string
	// sessionPeerID identifies the granting Session that opens node streams.
	sessionPeerID peer.ID
	// runControl applies Cancel and Resume. When nil, both calls fail.
	runControl RunControl
	// mux serves the graph's Resource operations.
	mux srpc.Mux
}

// NewFlowgraphResource constructs a graph Resource without retaining object
// handles. b and engineID resolve the object types of the nodes' bound objects.
// sessionPeerID selects the granting Session for port calls. An empty
// sessionPeerID disables port calls. runControl applies run Cancel and
// Resume; a nil runControl makes both calls fail.
func NewFlowgraphResource(ws world.WorldState, engine world.Engine, b bus.Bus, engineID, key string, sessionPeerID peer.ID, runControl RunControl) *FlowgraphResource {
	r := &FlowgraphResource{ws: ws, engine: engine, bus: b, engineID: engineID, key: key, sessionPeerID: sessionPeerID, runControl: runControl}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterFlowgraphResourceService(mux, r)
	})
	return r
}

// GetMux returns the graph's Resource invoker.
func (r *FlowgraphResource) GetMux() srpc.Mux {
	return r.mux
}

// GetFlowgraph reads the granted snapshot or a fresh committed graph.
func (r *FlowgraphResource) GetFlowgraph(ctx context.Context, _ *GetFlowgraphRequest) (*GetFlowgraphResponse, error) {
	// Read the body and placement edges through one granted state.
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	snapshot, err := r.readSnapshot(ctx, ws)
	if err != nil {
		return nil, err
	}
	return &GetFlowgraphResponse{Snapshot: snapshot}, nil
}

// readSnapshot reads the graph, derives the binding of each bound node from the
// same World state, and marks the nodes whose type nothing supplies and what
// the Devices report about the placed ones.
func (r *FlowgraphResource) readSnapshot(ctx context.Context, ws world.WorldState) (*FlowgraphSnapshot, error) {
	// Read the body, then the bindings it names from the same state.
	snapshot, err := ReadFlowgraph(ctx, ws, r.key)
	if err != nil {
		return nil, err
	}
	snapshot.Bindings, err = ReadBindings(ctx, ws, r.bus, r.engineID, snapshot.GetState())
	if err != nil {
		return nil, err
	}

	// Then read what each node still lacks before it runs.
	snapshot.Drafts, err = ReadDrafts(ctx, r.bus, r.engineID, snapshot.GetState())
	if err != nil {
		return nil, err
	}
	snapshot.PlacementStatuses, err = ReadPlacementStatuses(ctx, ws, r.key, snapshot)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

// readState returns the granted read-only snapshot or a fresh committed read.
// The caller calls release when the read completes.
func (r *FlowgraphResource) readState(ctx context.Context) (world.WorldState, func(), error) {
	if r.ws.GetReadOnly() || r.engine == nil {
		return r.ws, func() {}, nil
	}
	read, err := r.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	return read, read.Discard, nil
}

// UpdateFlowgraph commits one authored change and returns that change's snapshot.
// An edit composed against another revision commits nothing and returns the
// current snapshot marked stale.
func (r *FlowgraphResource) UpdateFlowgraph(ctx context.Context, request *UpdateFlowgraphRequest) (*UpdateFlowgraphResponse, error) {
	// Require the granting mount's write capability before opening a transaction.
	if r.ws.GetReadOnly() || r.engine == nil {
		return nil, tx.ErrNotWrite
	}
	write, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer write.Discard()

	// Apply the edit to the current graph. A stale edit carries the graph it
	// lost to and writes nothing.
	snapshot, err := UpdateBoundFlowgraph(ctx, write, r.bus, r.engineID, r.key, request)
	stale, isStale := errors.AsType[*StaleRevisionError](err)
	if isStale {
		snapshot = stale.Current
	} else if err != nil {
		return nil, err
	}

	// Read what each node lacks before the commit, so a failed lookup never
	// reports an error for an edit that was written.
	snapshot.Drafts, err = ReadDrafts(ctx, r.bus, r.engineID, snapshot.GetState())
	if err != nil {
		return nil, err
	}
	snapshot.PlacementStatuses, err = ReadPlacementStatuses(ctx, write, r.key, snapshot)
	if err != nil {
		return nil, err
	}
	if isStale {
		return &UpdateFlowgraphResponse{Snapshot: snapshot, Stale: true}, nil
	}

	// Wait for the durable commit.
	if err := write.Commit(ctx); err != nil {
		return nil, err
	}
	return &UpdateFlowgraphResponse{Snapshot: snapshot}, nil
}

// ListFlowgraphChanges reads the graph's revisions from the World changelog.
func (r *FlowgraphResource) ListFlowgraphChanges(ctx context.Context, request *ListFlowgraphChangesRequest) (*ListFlowgraphChangesResponse, error) {
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return ReadFlowgraphChanges(ctx, ws, r.key, request.GetLimit())
}

// RestoreFlowgraphRevision restores an earlier revision from the World
// changelog as a new committed revision. A stale expected revision commits
// nothing and returns the current snapshot marked stale. Refuses with
// ErrChangelogDisabled when the World keeps no changelog.
func (r *FlowgraphResource) RestoreFlowgraphRevision(ctx context.Context, request *RestoreFlowgraphRevisionRequest) (*RestoreFlowgraphRevisionResponse, error) {
	// Require the granting mount's write capability before opening a transaction.
	if r.ws.GetReadOnly() || r.engine == nil {
		return nil, tx.ErrNotWrite
	}
	write, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer write.Discard()

	// Restore the selected changelog revision as a new authored edit.
	resp, err := RestoreFlowgraphRevision(ctx, write, r.bus, r.engineID, r.key, request)
	stale, isStale := errors.AsType[*StaleRevisionError](err)
	var snapshot *FlowgraphSnapshot
	if isStale {
		snapshot = stale.Current
	} else if err != nil {
		return nil, err
	} else {
		snapshot = resp.GetSnapshot()
	}

	// Read what each node lacks before the commit so readback matches UpdateFlowgraph.
	snapshot.Drafts, err = ReadDrafts(ctx, r.bus, r.engineID, snapshot.GetState())
	if err != nil {
		return nil, err
	}
	snapshot.PlacementStatuses, err = ReadPlacementStatuses(ctx, write, r.key, snapshot)
	if err != nil {
		return nil, err
	}
	if isStale {
		return &RestoreFlowgraphRevisionResponse{
			Snapshot:          snapshot,
			RestoredFromSeqno: request.GetTargetSeqno(),
			Stale:             true,
		}, nil
	}

	// Wait for the durable commit.
	if err := write.Commit(ctx); err != nil {
		return nil, err
	}
	resp.Snapshot = snapshot
	return resp, nil
}

// PrepareFlowgraphRevision stages a validated candidate graph revision without
// modifying the live Flowgraph or any active running selection.
func (r *FlowgraphResource) PrepareFlowgraphRevision(
	ctx context.Context,
	request *PrepareFlowgraphRevisionRequest,
) (*PrepareFlowgraphRevisionResponse, error) {
	// Require write authority before staging a prepared revision.
	if r.ws.GetReadOnly() || r.engine == nil {
		return nil, tx.ErrNotWrite
	}
	write, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer write.Discard()

	// Stage the validated candidate revision; a stale edit returns Current without writing.
	resp, err := PrepareFlowgraphRevision(ctx, write, r.bus, r.engineID, r.key, request)
	stale, isStale := errors.AsType[*StaleRevisionError](err)
	if isStale {
		current := stale.Current
		current.Drafts, err = ReadDrafts(ctx, r.bus, r.engineID, current.GetState())
		if err != nil {
			return nil, err
		}
		current.PlacementStatuses, err = ReadPlacementStatuses(ctx, write, r.key, current)
		if err != nil {
			return nil, err
		}
		return &PrepareFlowgraphRevisionResponse{Stale: true, Current: current}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := write.Commit(ctx); err != nil {
		return nil, err
	}
	return resp, nil
}

// ListFlowgraphPreparedRevisions lists staged candidate revisions prepared for
// this graph alongside its active live revision.
func (r *FlowgraphResource) ListFlowgraphPreparedRevisions(
	ctx context.Context,
	request *ListFlowgraphPreparedRevisionsRequest,
) (*ListFlowgraphPreparedRevisionsResponse, error) {
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return ListPreparedRevisions(ctx, ws, r.key, request.GetIncludeWithdrawn())
}

// WithdrawFlowgraphPreparedRevision withdraws a pending prepared revision so
// subsequent resumes report it unavailable.
func (r *FlowgraphResource) WithdrawFlowgraphPreparedRevision(
	ctx context.Context,
	request *WithdrawFlowgraphPreparedRevisionRequest,
) (*WithdrawFlowgraphPreparedRevisionResponse, error) {
	// Require write authority before updating the prepared revision.
	if r.ws.GetReadOnly() || r.engine == nil {
		return nil, tx.ErrNotWrite
	}
	write, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer write.Discard()

	// Mark the prepared revision withdrawn and commit atomically.
	resp, err := WithdrawPreparedRevision(ctx, write, r.key, request.GetPreparedId())
	if err != nil {
		return nil, err
	}
	if err := write.Commit(ctx); err != nil {
		return nil, err
	}
	return resp, nil
}

// WatchFlowgraph streams committed graph changes until the stream is canceled.
// It also sends a snapshot when a bound object appears, changes type or is
// deleted, when a Device reports a node's state or could now take a waiting one,
// or when a plugin registers or releases the type of a bound object or of a
// node, since each of those changes what the snapshot derives for a node.
func (r *FlowgraphResource) WatchFlowgraph(_ *WatchFlowgraphRequest, stream SRPCFlowgraphResourceService_WatchFlowgraphStream) error {
	// Follow the registries for the graph's types while the stream runs.
	ctx := stream.Context()
	watches := newTypeWatches(r.bus, r.engineID)
	defer watches.close()
	var sent *FlowgraphSnapshot
	for {
		// Read the snapshot from one World state and record the objects
		// and edges read, so a change to any of those after the read
		// ends the wait below.
		snapshot, reads, seqno, err := r.readWatched(ctx)
		if err != nil {
			return err
		}

		// Send the snapshot only when it differs from the last one sent, since
		// a bound object's own edits and a Device's other reports do not
		// change the graph's view of them.
		if !snapshot.EqualVT(sent) {
			if err := stream.Send(&WatchFlowgraphResponse{Snapshot: snapshot}); err != nil {
				return err
			}
			sent = snapshot
		}

		// Watch the registries for the types the graph uses, and read
		// again after a new watch since the watch saw no change before
		// the watch began.
		added, err := watches.sync(ctx, snapshot)
		if err != nil {
			return err
		}
		if added {
			continue
		}
		if err := waitGraphChange(ctx, r.ws, watches.wake, reads, seqno); err != nil {
			return err
		}
	}
}

// waitGraphChange returns when a World change after seqno touches reads or a
// registry change arrives on wake, and returns the context's error when ctx
// ends.
func waitGraphChange(ctx context.Context, ws world.WorldState, wake <-chan struct{}, reads *world.ReadSet, seqno uint64) error {
	// End the World wait when the registry wakes the stream.
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-wake:
			cancel()
		case <-waitCtx.Done():
		}
	}()

	// Wait for a change to the reads, then stop the registry waker.
	_, err := reads.WaitChange(waitCtx, ws, seqno)
	cancel()
	<-done

	// A registry wake ends the wait without an error.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && waitCtx.Err() == nil {
		return err
	}
	return nil
}

// readWatched reads a snapshot and records its reads: the graph, its placement
// edges, each bound object with its type edge, and the Devices its placement
// statuses read. It returns the seqno the reads observed.
func (r *FlowgraphResource) readWatched(ctx context.Context) (*FlowgraphSnapshot, *world.ReadSet, uint64, error) {
	// Open the read and note the seqno it observes.
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	defer release()
	seqno, err := ws.GetSeqno(ctx)
	if err != nil {
		return nil, nil, 0, err
	}

	// Read the snapshot through the recorded state.
	reads := world.NewReadSet()
	snapshot, err := r.readSnapshot(ctx, reads.Track(ws))
	if err != nil {
		return nil, nil, 0, err
	}
	return snapshot, reads, seqno, nil
}

// _ is a type assertion.
var _ SRPCFlowgraphResourceServiceServer = (*FlowgraphResource)(nil)
