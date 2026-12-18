package provider_transfer

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

// SpacewaveTransferSource implements TransferSource for a spacewave cloud account.
type SpacewaveTransferSource struct {
	// account is the provider account behind this endpoint.
	account *provider_spacewave.ProviderAccount
	// providerID identifies the provider in transferred references.
	providerID string
	// accountID identifies the account in transferred references.
	accountID string
	// b mounts transfer stores on the endpoint bus.
	b bus.Bus
}

// NewSpacewaveTransferSource creates a new SpacewaveTransferSource.
func NewSpacewaveTransferSource(
	account *provider_spacewave.ProviderAccount,
	providerID, accountID string,
	b bus.Bus,
) *SpacewaveTransferSource {
	return &SpacewaveTransferSource{
		account:    account,
		providerID: providerID,
		accountID:  accountID,
		b:          b,
	}
}

// GetOrigin returns the origin identifying the source account and its local
// storage volume.
func (s *SpacewaveTransferSource) GetOrigin() *TransferOrigin {
	var volumeID string
	if vol := s.account.GetVolume(); vol != nil {
		volumeID = vol.GetID()
	}
	return &TransferOrigin{
		SourceProviderId: s.providerID,
		SourceAccountId:  s.accountID,
		SourceVolumeId:   volumeID,
	}
}

// LeavesSharedObjects returns false: the cloud deletes a Space for every
// member.
func (s *SpacewaveTransferSource) LeavesSharedObjects() bool {
	return false
}

// GetVolume returns the Volume whose identity this endpoint transfers.
func (s *SpacewaveTransferSource) GetVolume() volume.Volume {
	return s.account.GetVolume()
}

// AccountSessionObjectStoreID returns the ID of the object store on the
// volume that holds the account's session keys.
func (s *SpacewaveTransferSource) AccountSessionObjectStoreID() string {
	return s.account.AccountSessionObjectStoreID()
}

// GetSharedObjectList returns the list of shared objects from the cloud.
func (s *SpacewaveTransferSource) GetSharedObjectList(ctx context.Context) (*sobject.SharedObjectList, error) {
	// Resolve the current signer before the cloud request.
	cli, err := s.account.GetSessionClient()
	if err != nil {
		return nil, err
	}
	data, err := cli.ListSharedObjects(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list shared objects from cloud")
	}

	// Decode the cloud list with this provider identity.
	return provider_spacewave.DecodeSharedObjectList(data, s.providerID)
}

// ReplaySharedObject returns the World of a Space after its last operation.
func (s *SpacewaveTransferSource) ReplaySharedObject(ctx context.Context, le *logrus.Entry, ref *sobject.SharedObjectRef) (*space_world.InnerState, func(), error) {
	return replaySharedObject(ctx, le, s.b, s.account.GetStepFactorySet(), s.account, ref)
}

// GetBlockStore returns the block store ops for reading blocks from a shared object.
func (s *SpacewaveTransferSource) GetBlockStore(ctx context.Context, ref *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	// Mount the source block store and return its release function.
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

// DeleteSharedObject deletes a shared object from the source cloud account.
func (s *SpacewaveTransferSource) DeleteSharedObject(ctx context.Context, soID string) error {
	return s.account.DeleteSharedObject(ctx, soID)
}

// _ verifies the endpoint contracts.
var (
	_ TransferSource                       = (*SpacewaveTransferSource)(nil)
	_ CleanupSource                        = (*SpacewaveTransferSource)(nil)
	_ provider.AccountSessionStoreProvider = (*SpacewaveTransferSource)(nil)
)
