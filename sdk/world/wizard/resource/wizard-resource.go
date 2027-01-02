package wizard_resource

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	resource_server "github.com/s4wave/spacewave/resource/server"
	wizard "github.com/s4wave/spacewave/sdk/world/wizard"
)

// WizardResource implements the WizardResourceService SRPC interface.
type WizardResource struct {
	ws            world.WorldState
	engine        world.Engine
	objKey        string
	ctxCancel     context.CancelFunc
	cloneRoutine  *routine.RoutineContainer
	stateWatch    *routine.RoutineContainer
	state         *wizard.WizardState
	stateRev      uint64
	stateWatchErr error
	stateClosed   bool
	cloneProgress *wizard.GitCloneProgress
	// cloneRequest is the request cloneProgress reports, guarded by bcast.
	cloneRequest *wizard.StartGitCloneRequest
	bcast        broadcast.Broadcast
	mux          srpc.Mux
}

var wizardStateWatchBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{
		InitialInterval: 100,
		MaxInterval:     1000,
	},
}

type wizardStateWatchSnapshot struct {
	state *wizard.WizardState
	err   error
}

// NewWizardResource creates a new WizardResource. engine may be nil, as for
// every object type factory. The wizard then serves its state and clone
// progress and refuses each write with ErrNoWorldEngine.
func NewWizardResource(ws world.WorldState, engine world.Engine, objKey string, state *wizard.WizardState) *WizardResource {
	// Initialize the wizard state and clone lifecycle.
	if state == nil {
		state = &wizard.WizardState{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cloneRoutine := routine.NewRoutineContainer()
	cloneRoutine.SetContext(ctx, false)

	// Retain the World and clone progress in the wizard resource.
	r := &WizardResource{
		ws:           ws,
		engine:       engine,
		objKey:       objKey,
		ctxCancel:    cancel,
		cloneRoutine: cloneRoutine,
		state:        state,
		cloneProgress: &wizard.GitCloneProgress{
			State: wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_IDLE,
		},
	}

	// Watch persisted wizard changes when a World object is available.
	if ws != nil && objKey != "" {
		r.stateWatch = routine.NewRoutineContainer(routine.WithRetry(wizardStateWatchBackoff))
		r.stateWatch.SetRoutine(r.watchWizardWorld)
		r.stateWatch.SetContext(ctx, false)
	}

	// Register the wizard service on the resource mux.
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return wizard.SRPCRegisterWizardResourceService(mux, r)
	})
	return r
}

// GetMux returns the srpc mux for this resource.
func (r *WizardResource) GetMux() srpc.Mux {
	return r.mux
}

// Close releases the wizard resource lifecycle.
func (r *WizardResource) Close() {
	r.cloneRoutine.ClearContext()
	if r.stateWatch != nil {
		r.stateWatch.ClearContext()
	}
	r.ctxCancel()
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		r.stateClosed = true
		r.stateWatchErr = context.Canceled
		broadcast()
	})
}

// WatchWizardState streams wizard state changes.
func (r *WizardResource) WatchWizardState(_ *wizard.WatchWizardStateRequest, strm wizard.SRPCWizardResourceService_WatchWizardStateStream) error {
	return broadcast.WatchBroadcastWithEqual(
		strm.Context(),
		&r.bcast,
		r.snapshotWizardStateWatchLocked,
		func(snap *wizardStateWatchSnapshot) error {
			if snap.err != nil {
				return snap.err
			}
			return strm.Send(&wizard.WatchWizardStateResponse{State: snap.state.CloneVT()})
		},
		wizardStateWatchSnapshotsEqual,
	)
}

// watchWizardWorld publishes the wizard state each time its object changes.
func (r *WizardResource) watchWizardWorld(ctx context.Context) error {
	for {
		seen, err := r.readWizardWorld(ctx)
		if err == nil {
			err = world.WaitObjectChange(ctx, r.ws, seen)
		}
		if err != nil {
			r.setWizardStateWatchError(err)
			return err
		}
	}
}

// readWizardWorld publishes the wizard state and returns the object root it
// was read at. The revision is read before the state, so a later change ends
// the wait on that revision.
func (r *WizardResource) readWizardWorld(ctx context.Context) (*world.ObjectRootRef, error) {
	// Look up the wizard object and its revision.
	objState, found, err := r.ws.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}
	root, rev, err := objState.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}

	// Decode and publish the state at the observed revision.
	state, err := r.readWizardWorldState(ctx, objState)
	if err != nil {
		return nil, err
	}
	r.setWizardStateWatchState(state, rev)
	return &world.ObjectRootRef{ObjectKey: r.objKey, RootRef: root, Rev: rev, Exists: true}, nil
}

func (r *WizardResource) readWizardWorldState(ctx context.Context, objState world.ObjectState) (*wizard.WizardState, error) {
	// Decode the wizard state through a read cursor.
	var state *wizard.WizardState
	_, _, err := world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		var uerr error
		state, uerr = wizard.UnmarshalWizardState(ctx, bcs)
		return uerr
	})
	if err != nil {
		return nil, err
	}

	// Supply the initial state for an empty wizard object.
	if state == nil {
		state = &wizard.WizardState{}
	}

	return state, nil
}

func (r *WizardResource) setWizardStateWatchState(state *wizard.WizardState, rev uint64) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore wizard revisions that cannot update the live resource.
		if r.stateClosed || rev < r.stateRev {
			return
		}

		// Publish the accepted wizard revision and wake state watchers.
		r.state = state.CloneVT()
		r.stateRev = rev
		r.stateWatchErr = nil
		broadcast()
	})
}

func (r *WizardResource) setWizardStateWatchError(err error) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if r.stateClosed {
			return
		}
		r.stateWatchErr = err
		broadcast()
	})
}

func (r *WizardResource) snapshotWizardStateWatchLocked() *wizardStateWatchSnapshot {
	if r.stateWatchErr != nil {
		return &wizardStateWatchSnapshot{err: r.stateWatchErr}
	}
	return &wizardStateWatchSnapshot{state: r.state.CloneVT()}
}

func wizardStateWatchSnapshotsEqual(a, b *wizardStateWatchSnapshot) bool {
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

// UpdateWizardState sets the fields the request names and keeps the others as
// the wizard object holds them.
func (r *WizardResource) UpdateWizardState(ctx context.Context, req *wizard.UpdateWizardStateRequest) (*wizard.UpdateWizardStateResponse, error) {
	// Persist the updated wizard state and obtain its revision.
	updated, rev, err := r.persistUpdate(ctx, req)
	if err != nil {
		return nil, err
	}

	// Publish the persisted wizard revision to state watchers.
	r.setWizardStateWatchState(updated, rev)
	return &wizard.UpdateWizardStateResponse{State: updated.CloneVT()}, nil
}

// StartGitClone starts the Git repository clone workflow for this wizard. A
// repeat of the request that is running returns its progress. Another request
// is refused until the running clone ends.
func (r *WizardResource) StartGitClone(ctx context.Context, req *wizard.StartGitCloneRequest) (*wizard.StartGitCloneResponse, error) {
	// Require a repository destination and clone configuration.
	if req.GetObjectKey() == "" {
		return nil, errors.Wrap(world.ErrEmptyObjectKey, "object_key")
	}
	if req.GetName() == "" {
		return nil, errors.New("name is required")
	}
	if len(req.GetConfigData()) == 0 {
		return nil, errors.New("config_data is required")
	}

	// Refuse before any network clone when the wizard is already gone.
	if err := r.requireWizard(ctx); err != nil {
		return nil, err
	}

	// Reserve the wizard clone and publish its initial progress.
	var progress *wizard.GitCloneProgress
	var cloneReq *wizard.StartGitCloneRequest
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Preserve the progress of a clone already running, and report it to a
		// repeat of the same request.
		if r.cloneProgress.GetState() == wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_RUNNING {
			if req.EqualVT(r.cloneRequest) {
				progress = r.cloneProgress.CloneVT()
			}
			return
		}

		// Retain the clone request and notify progress watchers.
		cloneReq = req.CloneVT()
		r.cloneRequest = cloneReq
		r.cloneProgress = &wizard.GitCloneProgress{
			State:     wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_RUNNING,
			Message:   "Starting clone...",
			ObjectKey: req.GetObjectKey(),
		}
		progress = r.cloneProgress.CloneVT()
		broadcast()
	})
	if cloneReq == nil {
		if progress != nil {
			return &wizard.StartGitCloneResponse{Progress: progress}, nil
		}
		return nil, errors.New("another git clone is running")
	}

	// Run the reserved clone within the wizard lifecycle.
	r.cloneRoutine.SetRoutine(func(runCtx context.Context) error {
		r.runGitClone(runCtx, cloneReq)
		return nil
	})

	return &wizard.StartGitCloneResponse{Progress: progress}, nil
}

// requireWizard returns ErrWizardGone when the wizard object no longer
// exists. It reads through a short read transaction, so it never waits on or
// holds the World writer.
func (r *WizardResource) requireWizard(ctx context.Context) error {
	// Open a read transaction, discarded on return.
	rtx, err := r.newTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer rtx.Discard()

	// Look up the wizard object.
	found, err := rtx.HasObject(ctx, r.objKey)
	if err != nil {
		return err
	}
	if !found {
		return ErrWizardGone
	}
	return nil
}

// WatchGitCloneProgress streams Git clone progress for this wizard resource.
func (r *WizardResource) WatchGitCloneProgress(_ *wizard.WatchGitCloneProgressRequest, strm wizard.SRPCWizardResourceService_WatchGitCloneProgressStream) error {
	err := broadcast.WatchBroadcastVT(
		strm.Context(),
		&r.bcast,
		func() *wizard.GitCloneProgress {
			return r.cloneProgress.CloneVT()
		},
		func(progress *wizard.GitCloneProgress) error {
			if err := strm.Send(&wizard.WatchGitCloneProgressResponse{Progress: progress}); err != nil {
				return err
			}
			switch progress.GetState() {
			case wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_DONE,
				wizard.GitCloneProgressState_GIT_CLONE_PROGRESS_STATE_FAILED:
				return errGitCloneProgressComplete
			default:
				return nil
			}
		},
	)
	if err == errGitCloneProgressComplete {
		return nil
	}
	return err
}

// replaceSpaceIndexIfWizardIsCurrent points the Space index at objectKey when
// the index references exactly this wizard, writing through ws.
func (r *WizardResource) replaceSpaceIndexIfWizardIsCurrent(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
) error {
	// Read a writable copy of the Space settings.
	settings, err := space_world.LookupSpaceSettingsBody(ctx, ws)
	if err != nil {
		return err
	}
	if settings != nil {
		settings = settings.CloneVT()
	}
	if settings == nil {
		settings = &space_world.SpaceSettings{}
	}

	// Replace the Space index only while the index references exactly this
	// wizard. An index at a path under the wizard stays, as the TypeScript
	// finish does.
	if settings.GetIndexPath() != r.objKey {
		return nil
	}

	// Persist the repository as the new Space index.
	settings.IndexPath = objectKey
	_, _, err = world.AccessWorldObject(
		ctx,
		ws,
		space_world.SpaceSettingsObjectKey,
		true,
		func(bcs *block.Cursor) error {
			bcs.SetBlock(settings.CloneVT(), true)
			return nil
		},
	)
	if err != nil {
		return err
	}

	return world_types.SetObjectType(
		ctx,
		ws,
		space_world.SpaceSettingsObjectKey,
		space_world.SpaceSettingsTypeID,
	)
}

func (r *WizardResource) setGitCloneProgress(progress *wizard.GitCloneProgress) {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		r.cloneProgress = progress.CloneVT()
		broadcast()
	})
}

// newTransaction opens a World transaction through the wizard's engine. The
// engine is optional, as for every object type factory, so a wizard opened
// without one returns ErrNoWorldEngine for each step that reads or writes
// through a transaction.
func (r *WizardResource) newTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if r.engine == nil {
		return nil, ErrNoWorldEngine
	}
	return r.engine.NewTransaction(ctx, write)
}

// persistUpdate applies req to the wizard object in one write transaction and
// returns the written state and its revision. It reads the state inside the
// transaction, so an update from another resource of this wizard is kept.
func (r *WizardResource) persistUpdate(ctx context.Context, req *wizard.UpdateWizardStateRequest) (*wizard.WizardState, uint64, error) {
	// Open a write transaction, discarded unless it commits.
	wtx, err := r.newTransaction(ctx, true)
	if err != nil {
		return nil, 0, err
	}
	defer wtx.Discard()

	// Acquire the existing wizard object for the write.
	writeState, found, err := wtx.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(writeState)
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return nil, 0, world.ErrObjectNotFound
	}

	// Apply the requested fields to the state the object holds.
	state, err := r.readWizardWorldState(ctx, writeState)
	if err != nil {
		return nil, 0, err
	}
	state = state.CloneVT()
	if req.GetStep() >= 0 {
		state.Step = req.GetStep()
	}
	if req.GetName() != "" {
		state.Name = req.GetName()
	}
	if req.GetHasConfigData() {
		state.ConfigData = req.GetConfigData()
	}

	// Write the wizard block through its object cursor.
	_, _, err = world.AccessObjectState(ctx, writeState, true, func(bcs *block.Cursor) error {
		bcs.SetBlock(state, true)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	// Commit the written revision to the World.
	_, rev, err := writeState.GetRootRef(ctx)
	if err != nil {
		return nil, 0, err
	}
	if err := wtx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return state, rev, nil
}

var _ wizard.SRPCWizardResourceServiceServer = (*WizardResource)(nil)
