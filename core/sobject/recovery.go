package sobject

import (
	"crypto/rand"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	bifrost_peer "github.com/s4wave/spacewave/net/peer"
)

// soEntityRecoveryEnvelopeContext is the application context string for SO recovery envelopes.
const soEntityRecoveryEnvelopeContext = "sobject entity recovery v1"

// BuildSOEntityRecoveryEnvelope builds an entity recovery envelope for the current SO grant material.
func BuildSOEntityRecoveryEnvelope(
	entityID string,
	keyEpoch uint64,
	cfg *SharedObjectConfig,
	material *SOEntityRecoveryMaterial,
	recipientPubs []bifrost_crypto.PubKey,
) (*SOEntityRecoveryEnvelope, error) {
	// Validate recovery inputs and recipients.
	if entityID == "" {
		return nil, errors.New("entity id is required")
	}
	if cfg == nil {
		return nil, errors.New("shared object config is required")
	}
	if material == nil {
		return nil, errors.New("recovery material is required")
	}
	if len(recipientPubs) == 0 {
		return nil, errors.New("at least one recipient pubkey is required")
	}

	// Marshal and scrub the recovery material.
	materialData, err := material.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal recovery material")
	}
	defer scrub.Scrub(materialData)

	// Build one envelope grant for each recipient.
	grantConfigs := make([]*envelope.EnvelopeGrantConfig, len(recipientPubs))
	for i := range recipientPubs {
		grantConfigs[i] = &envelope.EnvelopeGrantConfig{
			ShareCount:     1,
			KeypairIndexes: []uint32{uint32(i)}, //nolint:gosec
		}
	}
	config := &envelope.EnvelopeConfig{
		Threshold:    0,
		GrantConfigs: grantConfigs,
	}

	// Encrypt the recovery payload for all recipients.
	env, err := envelope.BuildEnvelope(
		rand.Reader,
		soEntityRecoveryEnvelopeContext,
		materialData,
		recipientPubs,
		config,
	)
	if err != nil {
		return nil, errors.Wrap(err, "build recovery envelope")
	}

	// Marshal the encrypted envelope.
	envData, err := env.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal recovery envelope")
	}

	// Return the envelope with config-chain identity.
	return &SOEntityRecoveryEnvelope{
		EntityId:         entityID,
		KeyEpoch:         keyEpoch,
		ConfigChainSeqno: cfg.GetConfigChainSeqno(),
		ConfigChainHash:  cfg.GetConfigChainHash(),
		EnvelopeData:     envData,
	}, nil
}

// UnlockSOEntityRecoveryEnvelope decrypts a recovery envelope into recovery material.
func UnlockSOEntityRecoveryEnvelope(entityPrivKeys []bifrost_crypto.PrivKey, env *SOEntityRecoveryEnvelope) (*SOEntityRecoveryMaterial, error) {
	// Validate and decode the recovery envelope.
	if env == nil {
		return nil, errors.New("recovery envelope is required")
	}
	if len(entityPrivKeys) == 0 {
		return nil, ErrSharedObjectRecoveryCredentialRequired
	}

	// Read and authenticate the envelope payload.
	data := env.GetEnvelopeData()
	if len(data) == 0 {
		return nil, errors.New("recovery envelope data is required")
	}

	// Decode the recovery envelope message.
	envMsg := &envelope.Envelope{}
	if err := envMsg.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal recovery envelope")
	}

	// Unlock the envelope with entity keys.
	payload, result, err := envelope.UnlockEnvelope(
		soEntityRecoveryEnvelopeContext,
		envMsg,
		entityPrivKeys,
	)
	if err != nil {
		return nil, errors.Wrap(err, "unlock recovery envelope")
	}
	if !result.GetSuccess() {
		return nil, ErrSharedObjectRecoveryCredentialRequired
	}
	defer scrub.Scrub(payload)

	// Decode the recovered material.
	material := &SOEntityRecoveryMaterial{}
	if err := material.UnmarshalVT(payload); err != nil {
		return nil, errors.Wrap(err, "unmarshal recovery material")
	}
	return material, nil
}

// BuildSelfEnrollPeerConfigChange builds a SELF_ENROLL_PEER config change for a
// missing same-entity session peer. The peer repeats the username the owner
// recorded for its entity.
func BuildSelfEnrollPeerConfigChange(
	sharedObjectID string,
	currentCfg *SharedObjectConfig,
	signerPriv bifrost_crypto.PrivKey,
	signerPeerID string,
	entityID string,
	role SOParticipantRole,
) (*SOConfigChange, error) {
	// Validate self-enrollment inputs.
	if currentCfg == nil {
		return nil, errors.New("current config is required")
	}
	if signerPriv == nil {
		return nil, errors.New("signer private key is required")
	}
	if signerPeerID == "" {
		return nil, errors.New("signer peer id is required")
	}
	if entityID == "" {
		return nil, errors.New("entity id is required")
	}
	if err := ValidateSOParticipantRole(role, false); err != nil {
		return nil, err
	}

	// Append the enrolling peer to the next configuration.
	nextCfg := currentCfg.CloneVT()
	nextCfg.Participants = append(nextCfg.Participants, &SOParticipantConfig{
		PeerId:   signerPeerID,
		Role:     role,
		EntityId: entityID,
		Username: EntityUsername(currentCfg, entityID),
	})

	// Sign the self-enrollment configuration change, carrying any PQ bundle.
	var keyBundles []*bifrost_peer.PeerKeyBundle
	if bpk, ok := signerPriv.(bifrost_peer.BundlePrivKey); ok && bpk.GetKeyBundle().SizeVT() != 0 {
		keyBundles = []*bifrost_peer.PeerKeyBundle{bpk.GetKeyBundle()}
	}
	return BuildSOConfigChangeWithBundles(
		sharedObjectID,
		currentCfg,
		nextCfg,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER,
		signerPriv,
		nil,
		keyBundles,
	)
}

// BuildSelfEnrollPeerGrant builds a self-issued grant for the newly enrolled
// peer using recovered grant material.
func BuildSelfEnrollPeerGrant(
	signerPriv bifrost_crypto.PrivKey,
	peerID bifrost_peer.ID,
	sharedObjectID string,
	material *SOEntityRecoveryMaterial,
) (*SOGrant, error) {
	return BuildSelfEnrollPeerGrantWithResolver(signerPriv, bifrost_peer.NewMemoryKeyResolver(), peerID, sharedObjectID, material)
}

// BuildSelfEnrollPeerGrantWithResolver seals a self-issued grant for peerID
// using hybrid PQ KEM wrapping via resolver when available, falling back to
// legacy Ed25519 Curve25519 encryption.
func BuildSelfEnrollPeerGrantWithResolver(
	signerPriv bifrost_crypto.PrivKey,
	resolver bifrost_peer.KeyResolver,
	peerID bifrost_peer.ID,
	sharedObjectID string,
	material *SOEntityRecoveryMaterial,
) (*SOGrant, error) {
	// Validate required inputs before resolving recipient keys.
	if signerPriv == nil {
		return nil, errors.New("signer private key is required")
	}
	if peerID == "" {
		return nil, errors.New("peer id is required")
	}
	if sharedObjectID == "" {
		return nil, errors.New("shared object id is required")
	}
	if material.GetGrantInner().SizeVT() == 0 {
		return nil, errors.New("recovery grant material is required")
	}

	// Prefer hybrid PQ KEM sealing from the signer's own bundle when self-enrolling.
	if bpk, ok := signerPriv.(bifrost_peer.BundlePrivKey); ok && bpk.GetKeyBundle().SizeVT() != 0 {
		bundle := bpk.GetKeyBundle()
		if bundleID, idErr := bifrost_peer.IDFromBundle(bundle); idErr == nil && bundleID == peerID {
			if _, kemPub, verErr := bundle.Verify(); verErr == nil && kemPub != nil {
				return EncryptSOGrantWithKem(signerPriv, peerID, kemPub, sharedObjectID, material.GetGrantInner())
			}
		}
	}

	// Prefer hybrid PQ KEM sealing when resolver holds a verified KEM key.
	if resolver != nil {
		if kemPub, err := resolver.ResolveKEMKey(peerID); err == nil {
			return EncryptSOGrantWithKem(signerPriv, peerID, kemPub, sharedObjectID, material.GetGrantInner())
		}
	}

	// Fall back to legacy Ed25519 public-key wrapping.
	pub, err := resolver.ResolveSigningKey(peerID)
	if err != nil {
		return nil, errors.Wrap(err, "resolve peer public key")
	}
	return EncryptSOGrant(signerPriv, pub, sharedObjectID, material.GetGrantInner())
}
