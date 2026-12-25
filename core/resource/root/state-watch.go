package resource_root

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/db/volume"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
)

// errServerClosed is returned for state atom use after Close.
var errServerClosed = errors.New("root resource server is closed")

// getStateAtomStoreIndex returns the state atom index, opening its object store
// on first use. The wait for the store, and for another caller that is opening
// the store, ends with ctx. Close ends it with errServerClosed.
func (s *CoreRootServer) getStateAtomStoreIndex(
	ctx context.Context,
) (*session.StateAtomStoreIndex, error) {
	// Serialize lazy index creation.
	unlock, err := s.stateAtomStoreIndexMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Let Close cancel this acquisition, then reject closed servers.
	acquireCtx, acquireCancel := context.WithCancel(ctx)
	defer acquireCancel()
	s.stateAtomStoreAcquire.Store(&acquireCancel)
	defer s.stateAtomStoreAcquire.Store(nil)
	if s.stateAtomStoreClosed.Load() {
		return nil, errServerClosed
	}

	// Reuse the existing state-atom index when available.
	if s.stateAtomStoreIndex != nil {
		return s.stateAtomStoreIndex, nil
	}

	// Prepare the state-atom index acquisition result.
	var (
		stateAtomStoreIndex *session.StateAtomStoreIndex
		release             func()
	)

	// Build the index through the test hook or plugin object store.
	if builder := s.stateAtomStoreIndexBuilder; builder != nil {
		stateAtomStoreIndex, release, err = builder(acquireCtx)
	} else {
		var objStoreHandle volume.BuildObjectStoreAPIValue
		var diRef directive.Reference
		objStoreHandle, _, diRef, err = volume.ExBuildObjectStoreAPI(
			acquireCtx,
			s.b,
			false,
			StateAtomObjectStoreID,
			bldr_plugin.PluginVolumeID,
			nil,
		)
		if err == nil {
			stateAtomStoreIndex = session.NewStateAtomStoreIndex(objStoreHandle.GetObjectStore())
			release = diRef.Release
		}
	}

	// Report an acquisition that Close canceled as a closed server.
	if err != nil {
		if s.stateAtomStoreClosed.Load() && ctx.Err() == nil {
			return nil, errServerClosed
		}
		return nil, err
	}

	// Retain the state-atom index and its object-store release callback.
	s.stateAtomStoreIndex = stateAtomStoreIndex
	s.releaseStateAtomStoreIndex = release
	return s.stateAtomStoreIndex, nil
}

// closeStateAtomStoreIndex refuses new acquisitions, cancels the one in
// progress, waits for it to return and releases the index.
func (s *CoreRootServer) closeStateAtomStoreIndex() {
	// Mark the root closed, then cancel an acquisition that began before.
	s.stateAtomStoreClosed.Store(true)
	if cancel := s.stateAtomStoreAcquire.Load(); cancel != nil {
		(*cancel)()
	}

	// Detach the state-atom index. A lock on a background context cannot fail.
	unlock, err := s.stateAtomStoreIndexMtx.Lock(context.Background())
	if err != nil {
		return
	}
	release := s.releaseStateAtomStoreIndex
	s.stateAtomStoreIndex = nil
	s.releaseStateAtomStoreIndex = nil
	unlock()

	// Release the detached object-store index after unlocking.
	if release != nil {
		release()
	}
}

// WatchStateAtoms streams the known root state atom store ids on change.
func (s *CoreRootServer) WatchStateAtoms(
	_ *s4wave_root.WatchStateAtomsRequest,
	strm s4wave_root.SRPCRootResourceService_WatchStateAtomsStream,
) error {
	stateAtomStoreIndex, err := s.getStateAtomStoreIndex(strm.Context())
	if err != nil {
		return err
	}

	return stateAtomStoreIndex.WatchStoreIDs(
		strm.Context(),
		func(storeIDs []string) error {
			return strm.Send(&s4wave_root.WatchStateAtomsResponse{
				StoreIds:   storeIDs,
				StoreCount: uint32(len(storeIDs)), //nolint:gosec // storeIDs is the bounded response collection.
			})
		},
	)
}

func (s *CoreRootServer) trackStateAtomStoreID(ctx context.Context, storeID string) {
	stateAtomStoreIndex, err := s.getStateAtomStoreIndex(ctx)
	if err != nil {
		s.le.WithError(errors.Wrap(err, "build state atom store index")).Debug(
			"failed to track root state atom store id",
		)
		return
	}
	stateAtomStoreIndex.TrackStoreID(storeID)
}
