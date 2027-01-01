package resource_session

import (
	"context"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// errStorageBackendsUnsupported is returned when a provider account does not
// implement storage backend management.
var errStorageBackendsUnsupported = errors.New("storage backends are not supported by this provider account")

// WatchStorageBackends streams the account's storage backends and the Spaces
// placed on each whenever the account settings change.
func (r *SessionResource) WatchStorageBackends(
	req *s4wave_session.WatchStorageBackendsRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchStorageBackendsStream,
) error {
	// Resolve the provider account's storage-backend capability.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return err
	}

	// Stream a response whenever the shared AccountSettings snapshot changes.
	var prev *s4wave_session.WatchStorageBackendsResponse
	return prov.GetAccountSettingsStore().Watch(
		strm.Context(),
		func(settings *account_settings.AccountSettings, _ uint64) error {
			// Build the storage-backend snapshot and send only material changes.
			resp := buildStorageBackendsResponse(settings)
			if prev != nil && resp.EqualVT(prev) {
				return nil
			}
			if err := strm.Send(resp); err != nil {
				return err
			}
			prev = resp
			return nil
		},
	)
}

// buildStorageBackendsResponse lists each backend with its placed Spaces.
func buildStorageBackendsResponse(settings *account_settings.AccountSettings) *s4wave_session.WatchStorageBackendsResponse {
	// List each backend with the Spaces placed on it.
	backends := make([]*s4wave_session.StorageBackendInfo, 0, len(settings.GetStorageBackends()))
	for _, backend := range settings.GetStorageBackends() {
		info := &s4wave_session.StorageBackendInfo{Backend: backend}
		for _, blockStoreID := range settings.PlacedBlockStoreIDs(backend.GetId()) {
			spaceID, name := settings.FindSpaceByBlockStore(blockStoreID)
			if spaceID == "" {
				spaceID = blockStoreID
			}
			info.PlacedSpaces = append(info.PlacedSpaces, &s4wave_session.PlacedSpace{SpaceId: spaceID, Name: name})
		}
		backends = append(backends, info)
	}

	// Return the backend list with the default selection.
	return &s4wave_session.WatchStorageBackendsResponse{
		StorageBackends:         backends,
		DefaultStorageBackendId: settings.GetDefaultStorageBackendId(),
	}
}

// CheckStorageBackend runs the connectivity check against a saved backend,
// or against an unsaved location and credentials.
func (r *SessionResource) CheckStorageBackend(
	ctx context.Context,
	req *s4wave_session.CheckStorageBackendRequest,
) (*s4wave_session.CheckStorageBackendResponse, error) {
	// Resolve the provider account's storage-backend capability.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return nil, err
	}

	// Check a saved backend by id.
	if id := req.GetStorageBackendId(); id != "" {
		result, err := prov.StorageBackends().CheckStorageBackend(ctx, id)
		if err != nil {
			return nil, err
		}
		return &s4wave_session.CheckStorageBackendResponse{Result: result}, nil
	}

	// Check an unsaved S3 location and credentials.
	if err := req.GetS3().Validate(); err != nil {
		return nil, err
	}
	result := provider_storage.CheckS3Location(ctx, req.GetS3(), req.GetCredentials())
	return &s4wave_session.CheckStorageBackendResponse{Result: result}, nil
}

// AddStorageBackend saves a backend after its connectivity check passes.
func (r *SessionResource) AddStorageBackend(
	ctx context.Context,
	req *s4wave_session.AddStorageBackendRequest,
) (*s4wave_session.AddStorageBackendResponse, error) {
	// Save the backend after the account's connectivity check.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return nil, err
	}
	var id string
	var check *block_store_s3.CheckResult
	if req.GetGdrive().SizeVT() != 0 || req.GetGdriveCreateFolder() != "" || req.GetReuseCredentialBackendId() != "" {
		id, check, err = prov.StorageBackends().AddGdriveStorageBackend(ctx, req.GetDisplayName(), req.GetGdrive(), provider_storage.GdriveSignIn{
			ClientID:       req.GetCredentials().GetGdriveClientId(),
			ClientSecret:   req.GetCredentials().GetGdriveClientSecret(),
			RefreshToken:   req.GetCredentials().GetGdriveRefreshToken(),
			ReuseBackendID: req.GetReuseCredentialBackendId(),
			CreateFolder:   req.GetGdriveCreateFolder(),
		}, req.GetSetDefault())
	} else {
		id, check, err = prov.StorageBackends().AddStorageBackend(ctx, req.GetDisplayName(), req.GetS3(), req.GetCredentials(), req.GetSetDefault())
	}
	if err != nil {
		return nil, err
	}

	// Return the saved backend id and its check result.
	return &s4wave_session.AddStorageBackendResponse{StorageBackendId: id, Check: check}, nil
}

// RemoveStorageBackend removes a backend that holds no Space.
func (r *SessionResource) RemoveStorageBackend(
	ctx context.Context,
	req *s4wave_session.RemoveStorageBackendRequest,
) (*s4wave_session.RemoveStorageBackendResponse, error) {
	// Remove the unused backend from the account.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return nil, err
	}
	if err := prov.StorageBackends().RemoveStorageBackend(ctx, req.GetStorageBackendId()); err != nil {
		return nil, err
	}

	// Acknowledge the removal.
	return &s4wave_session.RemoveStorageBackendResponse{}, nil
}

// SetDefaultStorageBackend selects the backend new Spaces use.
func (r *SessionResource) SetDefaultStorageBackend(
	ctx context.Context,
	req *s4wave_session.SetDefaultStorageBackendRequest,
) (*s4wave_session.SetDefaultStorageBackendResponse, error) {
	// Select the default backend on the account.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return nil, err
	}
	if err := prov.StorageBackends().SetDefaultStorageBackend(ctx, req.GetStorageBackendId()); err != nil {
		return nil, err
	}

	// Acknowledge the selection.
	return &s4wave_session.SetDefaultStorageBackendResponse{}, nil
}

// SetStorageBackendPricing overrides the price list storage reclaim uses for
// a backend.
func (r *SessionResource) SetStorageBackendPricing(
	ctx context.Context,
	req *s4wave_session.SetStorageBackendPricingRequest,
) (*s4wave_session.SetStorageBackendPricingResponse, error) {
	// Record the price list on the account.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return nil, err
	}
	if err := prov.StorageBackends().SetStorageBackendPricing(ctx, req.GetStorageBackendId(), req.GetPricing()); err != nil {
		return nil, err
	}

	// Acknowledge the change.
	return &s4wave_session.SetStorageBackendPricingResponse{}, nil
}

// storageBackendProvider returns the session's storage-backend capability.
func (r *SessionResource) storageBackendProvider() (provider_storage.BackendProvider, error) {
	prov, ok := r.session.GetProviderAccount().(provider_storage.BackendProvider)
	if !ok || prov == nil {
		return nil, errStorageBackendsUnsupported
	}
	return prov, nil
}

// placeNewSpaceBlockStore places a new Space's block store on the requested
// or default storage backend. Returns the placed block store id, or empty when
// the Space stays on the provider's default storage.
func (r *SessionResource) placeNewSpaceBlockStore(
	ctx context.Context,
	soID string,
	req *s4wave_session.CreateSpaceRequest,
) (string, error) {
	// Resolve the session's storage-backend capability.
	prov, ok := r.session.GetProviderAccount().(provider_storage.BackendProvider)
	if !ok || prov == nil {
		if req.GetStorageBackendId() != "" {
			return "", errStorageBackendsUnsupported
		}
		return "", nil
	}

	// Resolve the target backend for the new Space.
	backendID, err := prov.StorageBackends().ResolveNewSpaceStorageBackend(ctx, req.GetStorageBackendId(), req.GetAccountStorage())
	if err != nil || backendID == "" {
		return "", err
	}

	// Place the Space's block store on the resolved backend.
	blockStoreID := prov.SobjectBlockStoreID(soID)
	if err := prov.StorageBackends().PlaceBlockStore(ctx, &account_settings.BlockStorePlacement{
		BlockStoreId:     blockStoreID,
		StorageBackendId: backendID,
	}); err != nil {
		return "", err
	}
	return blockStoreID, nil
}

// releaseNewSpaceBlockStore removes the placement of a Space that failed to
// create. The placement references no data, so a failure only logs.
func (r *SessionResource) releaseNewSpaceBlockStore(ctx context.Context, blockStoreID string) {
	prov, err := r.storageBackendProvider()
	if err != nil {
		return
	}
	if err := prov.StorageBackends().PlaceBlockStore(context.WithoutCancel(ctx), &account_settings.BlockStorePlacement{
		BlockStoreId: blockStoreID,
	}); err != nil {
		r.le.WithError(err).Warn("unable to remove placement of uncreated space")
	}
}

// WatchSpaceStorage streams where a Space's blocks are stored and the
// progress of their upload.
func (r *SessionResource) WatchSpaceStorage(
	req *s4wave_session.WatchSpaceStorageRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchSpaceStorageStream,
) error {
	// Stream the Space's upload status until the stream ends.
	prov, err := r.storageBackendProvider()
	if err != nil {
		return err
	}
	var prev *s4wave_session.WatchSpaceStorageResponse
	return prov.WatchStorageUploadStatus(strm.Context(), req.GetSharedObjectId(), func(status provider_storage.UploadStatus) error {
		// Build the response from the upload status.
		resp := &s4wave_session.WatchSpaceStorageResponse{
			StorageBackendId:   status.Backend.GetId(),
			StorageBackendName: status.Backend.GetDisplayName(),
			PendingBlocks:      int64(status.Pending),
			PendingBytes:       status.PendingBytes,
		}
		if err := status.Failure(); err != nil {
			resp.UploadError = err.Error()
		}

		// Send the response when it differs from the previous one.
		if prev != nil && resp.EqualVT(prev) {
			return nil
		}
		prev = resp
		return strm.Send(resp)
	})
}

// MoveSpaceStorage moves a Space's blocks to a storage backend or to the
// provider's default storage, and streams the progress until the destination
// holds every block.
func (r *SessionResource) MoveSpaceStorage(
	req *s4wave_session.MoveSpaceStorageRequest,
	strm s4wave_session.SRPCSessionResourceService_MoveSpaceStorageStream,
) error {
	prov, err := r.storageBackendProvider()
	if err != nil {
		return err
	}
	return prov.MoveStorage(
		strm.Context(),
		req.GetSharedObjectId(),
		req.GetStorageBackendId(),
		func(progress provider_storage.MoveProgress) error {
			resp := &s4wave_session.MoveSpaceStorageResponse{
				Phase:         moveSpaceStoragePhase(progress.Phase),
				BlocksFetched: int64(progress.Fetched),
				BlocksTotal:   int64(progress.Total),
				PendingBlocks: int64(progress.Upload.Pending),
				PendingBytes:  progress.Upload.PendingBytes,
			}
			if err := progress.Upload.Failure(); err != nil {
				resp.UploadError = err.Error()
			}
			return strm.Send(resp)
		},
	)
}

// moveSpaceStoragePhase converts a move phase to its wire value.
func moveSpaceStoragePhase(phase provider_storage.MovePhase) s4wave_session.MoveSpaceStoragePhase {
	switch phase {
	case provider_storage.MovePhaseFetch:
		return s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_FETCH
	case provider_storage.MovePhaseUpload:
		return s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_UPLOAD
	case provider_storage.MovePhaseDone:
		return s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_DONE
	default:
		return s4wave_session.MoveSpaceStoragePhase_MoveSpaceStoragePhase_UNKNOWN
	}
}
