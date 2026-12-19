package provider_transfer

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// SpacewaveTransferTarget implements TransferTarget for a spacewave cloud
// account. The cloud stores each transfer write's origin with the Space's
// written head, the head after that write, which every later change to the
// Space moves: an operation, a checkpoint, a key epoch or a membership change.
//
// The target keeps three invariants:
//
//   - A target reports written only for a Space whose cloud state is still
//     the one this source wrote, at the head it recorded.
//   - A re-sync applies only when the cloud head still equals the recorded
//     written head.
//   - Nothing deletes a source Space unless the target, asked again, reports
//     it written.
//
// The first holds because ReadSharedObject reports TargetHoldsWritten only
// for this source's stored origin while the cloud reports the Space
// unchanged since that write. A Space the cloud stores no origin for, as the
// target without origins or an older client writes, falls back to that
// target's reader, readNoOrigin, which reports it written only when its
// replayed World is the source's current one, and otherwise holds no origin.
// The second holds because the cloud takes a re-sync only with an expected
// written head equal to its own. The third holds because the transfer's
// cleanup re-reads the Space through ReadSharedObject before each delete.
type SpacewaveTransferTarget struct {
	// account is the provider account behind this endpoint.
	account *provider_spacewave.ProviderAccount
	// providerID identifies the provider in transferred references.
	providerID string
	// accountID identifies the account in transferred references.
	accountID string
	// b mounts the target session object store during identity migration.
	b bus.Bus
	// noOrigin selects the target that neither reads nor writes the cloud
	// origin; see cloudOriginOff.
	noOrigin bool
}

// NewSpacewaveTransferTarget creates a new SpacewaveTransferTarget.
func NewSpacewaveTransferTarget(
	account *provider_spacewave.ProviderAccount,
	providerID, accountID string,
	b bus.Bus,
) *SpacewaveTransferTarget {
	return &SpacewaveTransferTarget{
		account:    account,
		providerID: providerID,
		accountID:  accountID,
		b:          b,
		noOrigin:   cloudOriginOff(),
	}
}

// GetVolume returns the Volume whose identity this endpoint transfers.
func (t *SpacewaveTransferTarget) GetVolume() volume.Volume {
	return t.account.GetVolume()
}

// TransferKeypair re-encrypts auto-unlock session keys on the cloud account
// volume to match source's peer key, then copies source's peer keypair onto
// the cloud account volume.
func (t *SpacewaveTransferTarget) TransferKeypair(ctx context.Context, source volume.Volume) error {
	return RekeyAutoUnlockSessions(
		ctx,
		t.b,
		provider_spacewave.SessionObjectStoreID(t.accountID),
		source,
		t.account.GetVolume(),
	)
}

// GetBlockStore returns the block store ops for writing blocks to the target.
// Creates the block store if it does not exist.
func (t *SpacewaveTransferTarget) GetBlockStore(ctx context.Context, ref *sobject.SharedObjectRef) (block.StoreOps, func(), error) {
	// Ensure the cloud account has a block-store bucket for the shared object.
	blockStoreID := ref.GetBlockStoreId()
	if _, err := t.account.CreateBlockStore(ctx, blockStoreID); err != nil &&
		!errors.Is(err, bstore.ErrBlockStoreExists) &&
		!provider_spacewave.IsCloudErrorStatus(err, 409) {
		return nil, nil, err
	}

	// Retarget the block-store reference to the target account.
	bsRef := &bstore.BlockStoreRef{
		ProviderResourceRef: ref.GetProviderResourceRef().CloneVT(),
	}
	bsRef.ProviderResourceRef.Id = blockStoreID
	bsRef.ProviderResourceRef.ProviderId = t.providerID
	bsRef.ProviderResourceRef.ProviderAccountId = t.accountID

	// Mount the target block store and return its release function.
	bs, rel, err := t.account.MountBlockStore(ctx, bsRef, nil)
	if err != nil {
		return nil, nil, err
	}
	return bs, rel, nil
}

// cloudCreate is the Expect of a Space the cloud does not list: the write
// creates it with its state and origin in one request, which the cloud
// refuses with 409 once it lists the id with other state.
type cloudCreate struct {
	// meta is the source's metadata for the Space.
	meta *sobject.SharedObjectMeta
}

// cloudResync is the Expect of a Space this source wrote and nothing changed
// since: the write is a checkpoint the cloud takes only while the Space's
// written head is still head.
type cloudResync struct {
	// head is the written head the cloud reported with the origin.
	head []byte
}

// WaitSharedOperation waits until the account's copy of the shared Space
// holds the operation at pos, watching the mounted Space's state, which the
// cloud pushes.
func (t *SpacewaveTransferTarget) WaitSharedOperation(ctx context.Context, sharedObjectID string, pos *sobject.SOOperationPosition) (bool, error) {
	entry, err := t.listed(ctx, sharedObjectID)
	if err != nil || entry.GetSource() != "shared" {
		return false, err
	}
	return true, waitOperation(ctx, t.account, entry.GetRef(), pos)
}

// listed returns the account's confirmed list entry of the Space, nil when
// the account does not list it.
func (t *SpacewaveTransferTarget) listed(ctx context.Context, sharedObjectID string) (*sobject.SharedObjectListEntry, error) {
	// Read the account's list of Spaces.
	ctr, rel, err := t.account.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, err
	}
	list, err := sobject.WaitConfirmedSharedObjectList(ctx, ctr)
	rel()
	if err != nil {
		return nil, err
	}

	// Find the Space.
	for _, e := range list.GetSharedObjects() {
		if e.GetRef().GetProviderResourceRef().GetId() == sharedObjectID {
			return e, nil
		}
	}
	return nil, nil
}

// ReadSharedObject reads what the cloud holds under sharedObjectID. A Space
// the cloud stores this source's origin for, unchanged since that write, is
// written at the origin's source head. A Space with another source's origin,
// changed since, or that only its managers may read, is another's. A Space
// with no stored origin, as an older client or a cloud without origins
// writes, reads as the target without origins reads it (readNoOrigin).
func (t *SpacewaveTransferTarget) ReadSharedObject(ctx context.Context, le *logrus.Entry, sharedObjectID string, origin *TransferOrigin) (*TargetSpace, error) {
	// Find the Space and judge it by how the cloud lists it.
	entry, err := t.listed(ctx, sharedObjectID)
	if err != nil {
		return nil, err
	}
	switch {
	case entry == nil:
		return &TargetSpace{Holds: TargetHoldsNothing}, nil
	case entry.GetSource() == "shared":
		return &TargetSpace{Holds: TargetHoldsShared}, nil
	case t.noOrigin:
		return t.readNoOrigin(ctx, le, entry.GetRef(), origin)
	}

	// Read the stored origin. Only a manager reads it, and a Space with no
	// origin answers 404 or an empty one, which the reader without origins
	// judges.
	stored, err := t.account.GetTransferOrigin(ctx, sharedObjectID)
	switch {
	case provider_spacewave.IsCloudErrorStatus(err, 403):
		return &TargetSpace{Holds: TargetHoldsOther}, nil
	case provider_spacewave.IsCloudErrorStatus(err, 404):
		return t.readNoOrigin(ctx, le, entry.GetRef(), origin)
	case err != nil:
		return nil, err
	case len(stored.GetTransferOrigin()) == 0:
		return t.readNoOrigin(ctx, le, entry.GetRef(), origin)
	}

	// Only this source's write counts, while nothing changed the Space since.
	src := &TransferOrigin{}
	if err := src.UnmarshalVT(stored.GetTransferOrigin()); err != nil ||
		!sameSource(src, origin) ||
		!stored.GetUnchanged() ||
		len(src.GetSourceHead()) == 0 ||
		len(stored.GetWrittenHead()) == 0 {
		return &TargetSpace{Holds: TargetHoldsOther}, nil
	}
	return &TargetSpace{
		Holds:  TargetHoldsWritten,
		Head:   src.GetSourceHead(),
		Expect: cloudResync{head: stored.GetWrittenHead()},
	}, nil
}

// AddSharedObject records the Space to create with its state. The cloud lists
// a Space only with its config, checkpoint and origin, all in the one request
// WriteSharedObjectState sends, so this lists nothing yet, and a listing that
// appears in between makes that write return ErrTargetChanged.
func (t *SpacewaveTransferTarget) AddSharedObject(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	meta *sobject.SharedObjectMeta,
	origin *TransferOrigin,
) (*TargetSpace, error) {
	if t.noOrigin {
		return t.addNoOrigin(ctx, ref, meta)
	}
	return &TargetSpace{Holds: TargetHoldsArriving, Expect: cloudCreate{meta: meta}}, nil
}

// WriteSharedObjectState writes the Space as the read's expect chose: a
// create with its state and origin, or a checkpoint over this source's own
// unchanged write, guarded by its written head. Each is a compare-and-set the
// cloud refuses with 409 when the Space changed, which returns
// ErrTargetChanged. A re-sync from a session that cannot open the Space's
// current keys returns ErrTargetKeysClosed. The Space's owner is the
// account's own session, the only owner the cloud accepts, so the transfer's
// owner key is unused.
func (t *SpacewaveTransferTarget) WriteSharedObjectState(
	ctx context.Context,
	le *logrus.Entry,
	sharedObjectID string,
	owner crypto.PrivKey,
	stateData []byte,
	origin *TransferOrigin,
	expect *TargetSpace,
) error {
	// The target without origins writes as before.
	if _, ok := expect.GetExpect().(cloudGenesis); ok {
		return t.writeNoOrigin(ctx, le, sharedObjectID, owner, stateData)
	}

	// Encode the origin the cloud stores with the write.
	src, err := origin.MarshalVT()
	if err != nil {
		return err
	}

	// Write as the read chose.
	switch exp := expect.GetExpect().(type) {
	case cloudCreate:
		err = t.account.CreateSharedObjectWithState(ctx, le, sharedObjectID, exp.meta, stateData, src)
	case cloudResync:
		err = t.account.ResyncSharedObjectState(ctx, le, sharedObjectID, stateData, exp.head, src)
	default:
		return ErrTargetChanged
	}
	if provider_spacewave.IsCloudErrorStatus(err, 409) {
		return ErrTargetChanged
	}
	return keysClosed(err)
}

// keysClosed returns ErrTargetKeysClosed wrapping err when err is the
// session failing to open a Space's keys: no grant for its key epoch, or one
// that does not open. It returns any other err as is.
func keysClosed(err error) error {
	if errors.Is(err, sobject.ErrKeyEpochUnavailable) ||
		errors.Is(err, sobject.ErrKeyEpochUnreadable) ||
		errors.Is(err, sobject.ErrCannotDecode) {
		return errors.Wrap(ErrTargetKeysClosed, err.Error())
	}
	return err
}

// _ verifies the endpoint contracts.
var _ TransferTarget = (*SpacewaveTransferTarget)(nil)
