package provider_transfer

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// LocalTransferSource implements TransferSource for a local provider account.
type LocalTransferSource struct {
	// account is the provider account behind this endpoint.
	account *provider_local.ProviderAccount
	// b mounts transfer stores on the endpoint bus.
	b bus.Bus
}

// NewLocalTransferSource creates a new LocalTransferSource.
func NewLocalTransferSource(
	account *provider_local.ProviderAccount,
	b bus.Bus,
) *LocalTransferSource {
	return &LocalTransferSource{account: account, b: b}
}

// GetVolume returns the Volume whose identity this endpoint transfers.
func (s *LocalTransferSource) GetVolume() volume.Volume {
	return s.account.GetVolume()
}

// AccountSessionObjectStoreID returns the ID of the object store on the
// volume that holds the account's session keys.
func (s *LocalTransferSource) AccountSessionObjectStoreID() string {
	return s.account.AccountSessionObjectStoreID()
}

// GetOrigin returns the origin identifying the source account and its local
// storage volume.
func (s *LocalTransferSource) GetOrigin() *TransferOrigin {
	var volumeID string
	if vol := s.account.GetVolume(); vol != nil {
		volumeID = vol.GetID()
	}
	return &TransferOrigin{
		SourceProviderId: s.account.GetProviderID(),
		SourceAccountId:  s.account.GetAccountID(),
		SourceVolumeId:   volumeID,
	}
}

// LeavesSharedObjects returns true: a local delete removes the Space from
// this account only and sends no leave, so other members keep reading it.
func (s *LocalTransferSource) LeavesSharedObjects() bool {
	return true
}

// GetSharedObjectList returns the list of shared objects on the source account.
func (s *LocalTransferSource) GetSharedObjectList(ctx context.Context) (*sobject.SharedObjectList, error) {
	// Open the local provider account's shared-object list.
	ctr, rel, err := s.account.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Read a stable snapshot of the local shared-object list.
	val, err := ctr.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	return val.CloneVT(), nil
}

// ReplaySharedObject returns the World of a Space after its last operation.
func (s *LocalTransferSource) ReplaySharedObject(ctx context.Context, le *logrus.Entry, ref *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	return replaySharedObject(ctx, le, s.b, s.account.GetStepFactorySet(), s.account, ref)
}

// GetBlockStore returns the block store ops for reading blocks from a shared object.
func (s *LocalTransferSource) GetBlockStore(ctx context.Context, ref *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	// Build a block-store reference for the source shared object.
	bsRef := &bstore.BlockStoreRef{
		ProviderResourceRef: ref.GetProviderResourceRef().CloneVT(),
	}
	bsRef.ProviderResourceRef.Id = ref.GetBlockStoreId()
	bs, rel, err := s.account.MountBlockStore(ctx, bsRef, nil)
	if err != nil {
		return nil, nil, err
	}
	return bs, rel, nil
}

// DeleteSharedObject deletes a shared object from the source account.
func (s *LocalTransferSource) DeleteSharedObject(ctx context.Context, soID string) error {
	return s.account.DeleteSharedObject(ctx, soID)
}

// _ verifies the endpoint contracts.
var (
	_ TransferSource                       = (*LocalTransferSource)(nil)
	_ CleanupSource                        = (*LocalTransferSource)(nil)
	_ provider.AccountSessionStoreProvider = (*LocalTransferSource)(nil)
)
