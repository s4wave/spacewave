package provider_spacewave

import (
	"context"
	"path"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/sirupsen/logrus"
)

// CreateSharedObjectWithState creates the account's shared object id in one
// request, with a genesis whose checkpoint holds the encoded World stateData
// and with the opaque transferOrigin the cloud stores beside the object's
// written head. The genesis names the account's current session as the only
// owner, the one owner the cloud accepts. The cloud answers 409 when it lists
// id with other state, and a repeat of a completed create changes nothing.
func (a *ProviderAccount) CreateSharedObjectWithState(
	ctx context.Context,
	le *logrus.Entry,
	id string,
	meta *sobject.SharedObjectMeta,
	stateData []byte,
	transferOrigin []byte,
) error {
	// Sign as the account's session, naming the account and its username.
	cli, sessionPriv, _, err := a.getReadySessionClient(ctx)
	if err != nil {
		return err
	}
	info, err := a.GetAccountState(ctx)
	if err != nil {
		return errors.Wrap(err, "get account state")
	}

	// Build the genesis, sealing its recovery envelopes to the account's own
	// keys: the cloud lists a Space's reader keys only once the Space exists.
	state, err := buildStandaloneSpaceInitState(
		le,
		a.accountID,
		info.GetEntityId(),
		id,
		sessionPriv,
		a.sfs,
		stateData,
		nil,
		sealAccountRecovery(a.accountID, info.GetKeypairs()),
	)
	if err != nil {
		return err
	}
	configState, checkpointState, err := marshalInitialState(state)
	if err != nil {
		return err
	}

	// Name an unnamed Space as ImportMigrationObject does.
	displayName := getSharedObjectDisplayName(meta)
	if displayName == "" && meta.GetBodyType() == "space" {
		displayName = "Untitled Space"
	}

	// Build the create request with the state and origin.
	req, err := buildCreateWithStateRequest(
		displayName,
		meta.GetBodyType(),
		"account",
		a.accountID,
		meta.GetAccountPrivate(),
		configState,
		checkpointState,
	)
	if err != nil {
		return err
	}
	req.TransferOrigin = transferOrigin
	body, err := req.MarshalVT()
	if err != nil {
		return err
	}

	// Create the object.
	_, err = cli.doPostBinary(ctx, path.Join("/api/sobject", id, "create-with-state"), body, nil, SeedReasonMutation)
	if err != nil {
		return errors.Wrap(err, "create shared object with state")
	}

	// Cache the new object's metadata and list entry, as CreateSharedObject
	// does, so a read that follows lists it.
	a.SetSharedObjectMetadata(id, &api.SpaceMetadataResponse{
		OwnerType:   req.GetOwnerType(),
		OwnerId:     req.GetOwnerId(),
		DisplayName: req.GetDisplayName(),
		ObjectType:  req.GetObjectType(),
	})
	a.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    a.buildSharedObjectRef(id),
		Meta:   meta.CloneVT(),
		Source: "created",
	})
	return nil
}

// ResyncSharedObjectState posts, as the account's session, the checkpoint
// after the object's held one, holding the encoded World stateData and storing
// transferOrigin with it. The cloud takes it only while the object's written
// head still equals expectedWrittenHead, and otherwise answers 409. The
// session must hold a grant in the object's current key epoch, as it does
// when its own create wrote the object and nothing changed it since.
func (a *ProviderAccount) ResyncSharedObjectState(
	ctx context.Context,
	le *logrus.Entry,
	id string,
	stateData []byte,
	expectedWrittenHead []byte,
	transferOrigin []byte,
) error {
	// Read the state the checkpoint follows.
	cli, sessionPriv, sessionPeer, err := a.getReadySessionClient(ctx)
	if err != nil {
		return err
	}
	msg, err := cli.ReadSOState(ctx, id, 0, SeedReasonColdSeed)
	if err != nil {
		return err
	}
	state, _, err := soStateSnapshot(msg)
	if err != nil {
		return err
	}

	// Encode stateData under the current key epoch and sign the checkpoint.
	xfrm, err := sobject.NewSOStateParticipantHandle(le, a.sfs, id, state, sessionPriv, sessionPeer).GetTransformer(ctx)
	if err != nil {
		return errors.Wrap(err, "open the Space's key epoch")
	}
	enc, err := xfrm.EncodeBlock(stateData)
	if err != nil {
		return err
	}
	checkpoint, err := state.BuildNextCheckpoint(id, sessionPriv, enc)
	if err != nil {
		return err
	}

	// Post it guarded by the written head.
	return cli.PostTransferCheckpoint(ctx, id, checkpoint, expectedWrittenHead, transferOrigin)
}

// GetTransferOrigin reads the transfer origin the cloud stores with the
// account's shared object id. See SessionClient.GetTransferOrigin.
func (a *ProviderAccount) GetTransferOrigin(ctx context.Context, id string) (*api.GetTransferOriginResponse, error) {
	cli, err := a.GetSessionClient()
	if err != nil {
		return nil, err
	}
	return cli.GetTransferOrigin(ctx, id)
}
