package provider_transfer

import (
	"bytes"
	"context"
	"os"

	"github.com/pkg/errors"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// CloudOriginEnv names the switch that turns the cloud transfer origin off.
// With SPACEWAVE_TRANSFER_CLOUD_ORIGIN=off the cloud target neither reads nor
// writes a transfer origin, as before the cloud stored one: it judges a
// listed Space by its config and World alone, and reads any configured Space
// not at the source's head as TargetHoldsNoOrigin.
//
// The switch disables only the transfer-origin reads and writes. It does not
// reach the shared recovery-envelope sealer that OpenFriendDM and cloud Space
// init also use, which this branch moved those paths onto, so going back on
// them means rolling back the build.
//
// Delete the switch and this file after the cloud origin has run in
// production.
const CloudOriginEnv = "SPACEWAVE_TRANSFER_CLOUD_ORIGIN"

// cloudOriginOff reports whether CloudOriginEnv turns the cloud origin off.
func cloudOriginOff() bool {
	return os.Getenv(CloudOriginEnv) == "off"
}

// cloudGenesis is the Expect of a listed Space with no config, on the target
// without origins: the write posts a genesis config, which the cloud refuses
// on a configured Space, then its checkpoint.
type cloudGenesis struct{}

// readNoOrigin judges a listed Space by its config and World alone, for the
// target without origins and for a Space the cloud stores no origin for. A
// configured Space counts as written only when its World is the source's
// current one, which needs no write. Any other configured Space has no origin
// to identify its source, and the transfer never writes that Space. A listed
// Space with no config is arriving, since a write to that Space loses nothing
// and the cloud refuses a second genesis.
func (t *SpacewaveTransferTarget) readNoOrigin(ctx context.Context, le *logrus.Entry, ref *sobject.SharedObjectRef, origin *TransferOrigin) (*TargetSpace, error) {
	// A Space with no config is still arriving.
	configured, err := t.configured(ctx, ref.GetProviderResourceRef().GetId())
	if err != nil {
		return nil, err
	}
	if !configured {
		return &TargetSpace{Holds: TargetHoldsArriving, Expect: cloudGenesis{}}, nil
	}

	// A configured Space holds the source's current World, or a World the
	// cloud cannot attribute.
	head, err := t.replayHead(ctx, le, ref)
	if err != nil {
		return nil, err
	}
	if head == nil || len(origin.GetSourceHead()) == 0 || !bytes.Equal(head, origin.GetSourceHead()) {
		return &TargetSpace{Holds: TargetHoldsNoOrigin}, nil
	}
	return &TargetSpace{Holds: TargetHoldsWritten, Head: head}, nil
}

// configured reports whether the cloud holds a config chain for the Space.
func (t *SpacewaveTransferTarget) configured(ctx context.Context, sharedObjectID string) (bool, error) {
	// Resolve the current signer before the cloud request.
	cli, err := t.account.GetSessionClient()
	if err != nil {
		return false, err
	}

	// Fetch the config chain with the current signer.
	data, err := cli.GetConfigChain(ctx, sharedObjectID)
	if err != nil {
		return false, errors.Wrap(err, "read the listed Space's config")
	}

	// Decode it and report whether it holds any change.
	chain := &sobject.SOConfigChainResponse{}
	if err := chain.UnmarshalVT(data); err != nil {
		return false, errors.Wrap(err, "read the listed Space's config")
	}
	return len(chain.GetConfigChanges()) != 0, nil
}

// replayHead returns the head of the World the cloud's Space at ref replays,
// nil when the cloud holds its config but no checkpoint, as after a write
// that stopped between the two.
func (t *SpacewaveTransferTarget) replayHead(ctx context.Context, le *logrus.Entry, ref *sobject.SharedObjectRef) ([]byte, error) {
	// Resolve the current signer before the cloud request.
	soID := ref.GetProviderResourceRef().GetId()
	cli, err := t.account.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Read the checkpoint state the cloud currently holds, refusing to mount
	// a Space without a checkpoint to replay.
	msg, err := cli.ReadSOState(ctx, soID, 0, provider_spacewave.SeedReasonColdSeed)
	if err != nil {
		return nil, errors.Wrap(err, "read the listed Space's state")
	}
	if msg.GetSnapshot().GetCheckpoint().SizeVT() == 0 {
		return nil, nil
	}

	// Replay its World, which a session that cannot open its keys cannot.
	world, release, err := replaySharedObject(ctx, le, t.account.SpaceBus(), t.account.GetStepFactorySet(), t.account, ref)
	if err != nil {
		return nil, keysClosed(errors.Wrap(err, "replay the listed Space"))
	}
	defer release()
	return worldHead(world)
}

// addNoOrigin creates the Space on the cloud, which lists it with no config.
// The cloud refuses a create over a listed id with different metadata, which
// returns sobject.ErrSharedObjectExists. It takes an identical repeat as a
// retry, so this returns arriving, and the genesis write that follows
// returns ErrTargetChanged on a Space already configured.
func (t *SpacewaveTransferTarget) addNoOrigin(ctx context.Context, ref *sobject.SharedObjectRef, meta *sobject.SharedObjectMeta) (*TargetSpace, error) {
	// Resolve the current signer before the cloud request.
	soID := ref.GetProviderResourceRef().GetId()
	cli, err := t.account.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Create the cloud Space, refusing an id the cloud lists.
	err = cli.CreateSharedObject(ctx, soID, provider_spacewave.CreateDisplayName(meta), meta.GetBodyType(), "", "", meta.GetAccountPrivate())
	if provider_spacewave.IsCloudErrorStatus(err, 409) {
		return nil, sobject.ErrSharedObjectExists
	}
	if err != nil {
		return nil, err
	}
	return &TargetSpace{Holds: TargetHoldsArriving, Expect: cloudGenesis{}}, nil
}

// writeNoOrigin initializes the cloud Space with the genesis config and key
// epoch owned by owner, then its checkpoint. The cloud refuses a genesis
// config on a Space that has one, which returns ErrTargetChanged, so the
// write is a compare-and-set on a Space with no config.
func (t *SpacewaveTransferTarget) writeNoOrigin(ctx context.Context, le *logrus.Entry, sharedObjectID string, owner crypto.PrivKey, stateData []byte) error {
	// Build the genesis.
	state, genesis, err := sobject.BuildGenesisSOState(le, t.account.GetStepFactorySet(), sharedObjectID, owner, stateData)
	if err != nil {
		return err
	}
	genesisData, err := genesis.MarshalVT()
	if err != nil {
		return err
	}

	// Post its config, which the cloud refuses on a configured Space, then
	// its checkpoint.
	cli, err := t.account.GetSessionClient()
	if err != nil {
		return err
	}
	err = cli.PostConfigState(ctx, sharedObjectID, genesisData, nil, state.CurrentKeyEpoch(), nil)
	if provider_spacewave.IsCloudErrorStatus(err, 409) {
		return ErrTargetChanged
	}
	if err != nil {
		return err
	}
	return cli.PostCheckpoint(ctx, sharedObjectID, state.GetCheckpoint())
}
