package sobject

import (
	"crypto/rand"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// BuildGenesisSOState returns the state of a new shared object owned solely by
// privKey, with the signed genesis config change its config history starts
// from and a default 2-of-3 Shamir quorum recovery envelope. The checkpoint
// holds stateData encrypted with a fresh key of epoch 0, granted to the owner.
func BuildGenesisSOState(
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	sharedObjectID string,
	privKey crypto.PrivKey,
	stateData []byte,
) (*SOState, *SOConfigChange, error) {
	state, genesis, _, err := BuildGenesisSOStateWithRecovery(le, sfs, sharedObjectID, privKey, stateData)
	return state, genesis, err
}

// BuildGenesisSOStateWithRecovery builds the genesis state with a default
// 2-of-3 Shamir quorum recovery envelope and returns the share codes for the
// owner to store safely.
func BuildGenesisSOStateWithRecovery(
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	sharedObjectID string,
	privKey crypto.PrivKey,
	stateData []byte,
) (*SOState, *SOConfigChange, []string, error) {
	// Derive the owner peer ID and generate the default recovery envelope.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, nil, nil, err
	}
	recoveryEnv, shareCodes, err := BuildSOQuorumRecoveryEnvelope(
		sharedObjectID,
		DefaultQuorumRecoveryThreshold,
		DefaultQuorumRecoveryTotalShares,
	)
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "build genesis quorum recovery envelope")
	}

	// Sign and verify the genesis configuration declaring the owner.
	initial := &SharedObjectConfig{
		Participants: []*SOParticipantConfig{{
			PeerId: peerID.String(),
			Role:   SOParticipantRole_SOParticipantRole_OWNER,
		}},
		QuorumRecovery: recoveryEnv,
	}
	var (
		ownerBundle *peer.PeerKeyBundle
		ownerKemPub crypto.KemPubKey
		genesisKeys []*peer.PeerKeyBundle
	)
	if bpk, ok := privKey.(peer.BundlePrivKey); ok && bpk.GetKeyBundle() != nil {
		ownerBundle = bpk.GetKeyBundle()
		_, ownerKemPub, err = ownerBundle.Verify()
		if err != nil {
			return nil, nil, nil, errors.Wrap(err, "verify owner key bundle")
		}
		genesisKeys = []*peer.PeerKeyBundle{ownerBundle.CloneVT()}
	}
	genesis, err := BuildSOConfigChangeWithBundles(sharedObjectID, initial, initial, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS, privKey, nil, genesisKeys)
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "build genesis config")
	}
	cfg, err := VerifyConfigChange(sharedObjectID, initial, genesis)
	if err != nil {
		return nil, nil, nil, err
	}

	// Grant a fresh key of epoch 0 to the owner.
	encKey := make([]byte, 32)
	if _, err := rand.Read(encKey); err != nil {
		return nil, nil, nil, errors.Wrap(err, "generate encryption key")
	}
	defer scrub.Scrub(encKey)
	transformConf, err := block_transform.NewConfig([]config.Config{
		&transform_blockenc.Config{
			BlockEnc: blockenc.DefaultBlockEnc,
			Key:      encKey,
		},
	})
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "build transform config")
	}
	var grant *SOGrant
	if ownerKemPub != nil {
		grant, err = EncryptSOGrantWithKem(privKey, peerID, ownerKemPub, sharedObjectID, &SOGrantInner{TransformConf: transformConf})
	} else {
		grant, err = EncryptSOGrant(privKey, privKey.GetPublic(), sharedObjectID, &SOGrantInner{TransformConf: transformConf})
	}
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "encrypt genesis grant")
	}

	// Sign the checkpoint holding the encrypted initial state.
	var stateDataEnc []byte
	if len(stateData) != 0 {
		xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: le}, sfs, transformConf)
		if err != nil {
			return nil, nil, nil, errors.Wrap(err, "build transformer")
		}
		stateDataEnc, err = xfrm.EncodeBlock(stateData)
		if err != nil {
			return nil, nil, nil, errors.Wrap(err, "encrypt initial state")
		}
	}
	checkpoint, err := BuildGenesisSOCheckpoint(privKey, sharedObjectID, cfg.GetConfigChainHash(), stateDataEnc)
	if err != nil {
		return nil, nil, nil, err
	}

	// Assemble and validate the genesis state.
	state := &SOState{
		Config:     cfg,
		Checkpoint: checkpoint,
		KeyEpochs:  []*SOKeyEpoch{{Grants: []*SOGrant{grant}}},
	}
	if err := state.Validate(sharedObjectID); err != nil {
		return nil, nil, nil, err
	}
	return state, genesis, shareCodes, nil
}
