package sobject

import (
	"bytes"
	"crypto/sha256"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// soConfigChangeSignatureContext is the signature context of every control record.
// The signed body binds the object, so the context needs no per-record data.
const soConfigChangeSignatureContext = "sobject config change"

// HashSOConfigChange returns the identity of a control record: the SHA-256 of
// its encoding with signatures and commit cleared, which is also the signed
// body and the value a group decides.
func HashSOConfigChange(entry *SOConfigChange) ([]byte, error) {
	data, err := configChangeSignedBody(entry)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(data)
	return h[:], nil
}

// configChangeSignedBody encodes the record with signatures and commit cleared.
func configChangeSignedBody(entry *SOConfigChange) ([]byte, error) {
	// Encode a copy without its authorization.
	clone := entry.CloneVT()
	clone.Signatures = nil
	clone.Commit = nil
	data, err := clone.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal config change body")
	}
	return data, nil
}

// VerifyConfigChain verifies a config change chain from genesis to current.
// Each entry must have:
// 1. The shared object ID
// 2. Monotonically increasing config_seqno (starting from 0)
// 3. previous_hash matching the hash of the prior entry (genesis has zero
// previous_hash)
// 4. Authorization by the prior config, or for genesis by an owner of its own
// config, which must start under owner control.
func VerifyConfigChain(sharedObjectID string, entries []*SOConfigChange) error {
	// Require a chain before validating its bootstrap entry.
	if len(entries) == 0 {
		return errors.New("config chain is empty")
	}

	// Genesis entry must have seqno 0.
	genesis := entries[0]
	if genesis.GetSharedObjectId() != sharedObjectID {
		return errors.New("genesis entry is bound to another shared object")
	}
	if genesis.GetConfigSeqno() != 0 {
		return errors.Errorf("genesis entry has seqno %d, expected 0", genesis.GetConfigSeqno())
	}
	if len(genesis.GetPreviousHash()) != 0 {
		return errors.New("genesis entry must have empty previous_hash")
	}
	if genesis.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS {
		return errors.Errorf("genesis entry has change type %s, expected GENESIS", genesis.GetChangeType().String())
	}

	// Track the current effective config for authorization checks. After an
	// entry is accepted, the config-chain head becomes that entry's hash/seqno
	// even though entry.Config still carries the pre-head metadata snapshot.
	// Genesis must grant owner authority before any later change can be signed.
	currentConfig := genesis.GetConfig()
	if len(currentConfig.GetParticipants()) == 0 {
		return errors.Wrap(ErrEmptyParticipants, "genesis entry")
	}
	if err := currentConfig.Validate(); err != nil {
		return errors.Wrap(err, "genesis entry")
	}
	if err := validateConfigChangeKeyBundles(genesis, currentConfig); err != nil {
		return errors.Wrap(err, "genesis entry")
	}
	if currentConfig.IsGroupControl() {
		return errors.New("genesis entry must start under owner control")
	}
	if err := verifyConfigChangeAuthority(genesis, currentConfig); err != nil {
		return errors.Wrap(err, "genesis entry")
	}

	// Establish the effective genesis head before verifying later transitions.
	currentConfig, err := appliedConfig(genesis)
	if err != nil {
		return errors.Wrap(err, "hash genesis entry")
	}

	// Verify each transition under the preceding configuration.
	for i := 1; i < len(entries); i++ {
		currentConfig, err = VerifyConfigChange(sharedObjectID, currentConfig, entries[i])
		if err != nil {
			return errors.Wrapf(err, "entry[%d]", i)
		}
	}

	return nil
}

// VerifyConfigChange verifies one authorized transition against the held configuration
// and returns an independent configuration with its resulting chain head.
// The resulting configuration must pass Validate, so a nonempty result keeps an OWNER.
// An empty held head permits sequence zero for locally authorized bootstrap.
// SELF_ENROLL_PEER requires a separate authenticated peer-to-entity binding.
// A MERGE entry must carry the config its branch yields on current.
func VerifyConfigChange(sharedObjectID string, current *SharedObjectConfig, entry *SOConfigChange) (*SharedObjectConfig, error) {
	if err := linkConfigChange(sharedObjectID, current, entry); err != nil {
		return nil, err
	}
	if err := verifyConfigChangeAuthority(entry, current); err != nil {
		return nil, errors.Wrap(err, "verify config change")
	}
	if err := verifyConfigMerge(sharedObjectID, current, entry); err != nil {
		return nil, err
	}
	return configChangeResult(entry)
}

// linkConfigChange checks that entry follows current. It does not check who
// authorized the entry.
func linkConfigChange(sharedObjectID string, current *SharedObjectConfig, entry *SOConfigChange) error {
	// Require both configurations before checking the chain.
	if current == nil || entry.GetConfig().SizeVT() == 0 {
		return errors.New("config change requires current and next configurations")
	}
	if entry.GetSharedObjectId() != sharedObjectID {
		return errors.New("config change is bound to another shared object")
	}
	if !bytes.Equal(entry.GetPreviousHash(), current.GetConfigChainHash()) {
		return ErrConfigChainHeadMismatch
	}

	// The entry takes the next sequence number.
	var expected uint64
	if len(current.GetConfigChainHash()) != 0 {
		expected = current.GetConfigChainSeqno() + 1
		if expected == 0 {
			return errors.New("config change sequence exhausted")
		}
	}
	if entry.GetConfigSeqno() != expected {
		return errors.Errorf("config change seqno %d does not match expected %d", entry.GetConfigSeqno(), expected)
	}
	return nil
}

// configChangeResult returns the configuration entry yields, with its chain
// head, after checking it is valid.
func configChangeResult(entry *SOConfigChange) (*SharedObjectConfig, error) {
	// Derive the accepted head from the signed entry without changing its input.
	next, err := appliedConfig(entry)
	if err != nil {
		return nil, errors.Wrap(err, "hash config change entry")
	}

	// An authorized signer still cannot produce an unusable configuration.
	if err := next.Validate(); err != nil {
		return nil, errors.Wrap(err, "config change result")
	}
	if err := validateConfigChangeKeyBundles(entry, next); err != nil {
		return nil, errors.Wrap(err, "config change key bundles")
	}
	return next, nil
}

// validateConfigChangeKeyBundles verifies every PeerKeyBundle attached to
// entry and requires each bundle's derived peer ID to name a participant in cfg.
func validateConfigChangeKeyBundles(entry *SOConfigChange, cfg *SharedObjectConfig) error {
	// Skip work when no bundles are attached.
	bundles := entry.GetKeyBundles()
	if len(bundles) == 0 {
		return nil
	}

	// Index the resulting config's participants once.
	participants := make(map[string]struct{}, len(cfg.GetParticipants()))
	for _, p := range cfg.GetParticipants() {
		participants[p.GetPeerId()] = struct{}{}
	}

	// Verify each attached bundle and bind it to a participant in cfg.
	for i, bundle := range bundles {
		if _, _, err := bundle.Verify(); err != nil {
			return errors.Wrapf(err, "key_bundles[%d]", i)
		}
		bundleID, err := peer.IDFromBundle(bundle)
		if err != nil {
			return errors.Wrapf(err, "key_bundles[%d]: derive peer ID", i)
		}
		if _, ok := participants[bundleID.String()]; !ok {
			return errors.Errorf("key_bundles[%d]: bundle peer %s is not a participant", i, bundleID.String())
		}
	}
	return nil
}

// VerifyConfigChainSuffix authenticates a candidate configuration from a held,
// nonempty checkpoint. Every transition must be authorized by its predecessor.
// Genesis and self-enrollment are unavailable on this peer verification path.
// A suffix that does not follow the checkpoint starts at the fork of a merge
// that absorbs the checkpoint (see ConfigSuffixBase). The suffix must end above
// the checkpoint, as a merge on the winning head does, so a merge never
// rolls a replica back.
// Empty suffixes require every candidate field to equal the checkpoint,
// independent of participant order.
// VerifyConfigChainSuffix verifies configuration authority only, not root or
// content acceptance.
func VerifyConfigChainSuffix(sharedObjectID string, current, candidate *SharedObjectConfig, entries []*SOConfigChange) error {
	// Trust must already exist at the receiver before remote history is examined.
	if len(current.GetConfigChainHash()) == 0 {
		return errors.New("config suffix requires a nonempty trusted checkpoint")
	}
	if err := current.Validate(); err != nil {
		return errors.Wrap(err, "trusted config")
	}

	// Start at the checkpoint, or at the fork of a merge that absorbs it.
	held := current.GetConfigChainSeqno()
	forked := len(entries) != 0 && !bytes.Equal(entries[0].GetPreviousHash(), current.GetConfigChainHash())
	current, err := ConfigSuffixBase(current, entries)
	if err != nil {
		return err
	}

	// Advance only through authorized changes linked to the evolving head.
	for i, entry := range entries {
		if !isPeerConfigChange(entry.GetChangeType()) {
			return errors.Errorf("entry[%d]: unsupported peer config change %s", i, entry.GetChangeType())
		}
		next, err := VerifyConfigChange(sharedObjectID, current, entry)
		if err != nil {
			return errors.Wrapf(err, "entry[%d]", i)
		}
		current = next
	}
	if forked && current.GetConfigChainSeqno() <= held {
		return errors.New("merged config suffix ends at or below the held head")
	}

	// Bind both the effective configuration and the computed head to the candidate.
	if !EqualSOConfigs(current, candidate) {
		return errors.New("config suffix does not match candidate configuration")
	}
	return nil
}

// isPeerConfigChange reports whether a change of type t may reach a peer
// through sync, or be absorbed by a merge: every type but genesis and
// self-enrollment, which need their own proof.
func isPeerConfigChange(t SOConfigChangeType) bool {
	switch t {
	case SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_TRANSFER_OWNERSHIP,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_ROSTER,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_CONTROL,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SKIP_OPERATION,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM:
		return true
	default:
		return false
	}
}

// isGroupConfigChange reports whether a group may decide a change of type t:
// every peer change but a merge or quorum recovery.
func isGroupConfigChange(t SOConfigChangeType) bool {
	return isPeerConfigChange(t) &&
		t != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE &&
		t != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM
}

// VerifyConfigLineage authenticates changes, oldest first, that lead to an
// authenticated target configuration. Each change links by hash to the next
// and the last produced target, so target's head authenticates every earlier
// change. Each change after the first must also be authorized by the
// configuration before it. It returns the configuration the first change
// produced, or target when lineage is empty.
func VerifyConfigLineage(sharedObjectID string, target *SharedObjectConfig, lineage []*SOConfigChange) (*SharedObjectConfig, error) {
	// An empty lineage holds only the target.
	if len(lineage) == 0 {
		return target, nil
	}
	if len(lineage) > MaxConfigSuffixEntries {
		return nil, ErrConfigHistoryUnavailable
	}

	// Derive the base from the first change. A genesis verifies on its own.
	first := lineage[0]
	if first.GetSharedObjectId() != sharedObjectID {
		return nil, errors.New("config lineage is bound to another shared object")
	}
	if first.GetChangeType() == SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS {
		if err := VerifyConfigChain(sharedObjectID, lineage[:1]); err != nil {
			return nil, err
		}
	}
	base, err := appliedConfig(first)
	if err != nil {
		return nil, err
	}

	// Advance through the remaining changes to the target.
	current := base
	for i, entry := range lineage[1:] {
		current, err = VerifyConfigChange(sharedObjectID, current, entry)
		if err != nil {
			return nil, errors.Wrapf(err, "lineage[%d]", i+1)
		}
	}
	if !EqualSOConfigs(current, target) {
		return nil, errors.New("config lineage does not lead to the target configuration")
	}
	return base, nil
}

// appliedConfig returns a copy of the config entry carries with entry as its
// chain head.
func appliedConfig(entry *SOConfigChange) (*SharedObjectConfig, error) {
	hash, err := HashSOConfigChange(entry)
	if err != nil {
		return nil, err
	}
	return configWithAppliedConfigChainHead(entry.GetConfig(), entry.GetConfigSeqno(), hash), nil
}

// configWithAppliedConfigChainHead clones a configuration with a verified head.
func configWithAppliedConfigChainHead(
	cfg *SharedObjectConfig,
	seqno uint64,
	hash []byte,
) *SharedObjectConfig {
	// Preserve an absent configuration for callers validating optional input.
	if cfg == nil {
		return nil
	}

	// Keep returned head metadata independent of caller-owned buffers.
	next := cfg.CloneVT()
	next.ConfigChainSeqno = seqno
	next.ConfigChainHash = bytes.Clone(hash)
	return next
}

// BuildSOConfigChange constructs and signs a SOConfigChange entry.
//
// currentConfig is the config before the change (used for previous_hash and seqno).
// nextConfig is the desired config after the change.
// changeType describes the kind of mutation in this entry.
// signerPrivKey is the private key of an OWNER in the current config, or the
// self-enrolling peer for SELF_ENROLL_PEER changes.
// revInfo is optional revocation metadata (only for REMOVE_PARTICIPANT changes).
func BuildSOConfigChange(
	sharedObjectID string,
	currentConfig *SharedObjectConfig,
	nextConfig *SharedObjectConfig,
	changeType SOConfigChangeType,
	signerPrivKey crypto.PrivKey,
	revInfo *SORevocationInfo,
) (*SOConfigChange, error) {
	return BuildSOConfigChangeWithBundles(sharedObjectID, currentConfig, nextConfig, changeType, signerPrivKey, revInfo, nil)
}

// BuildSOConfigChangeWithBundles constructs and signs a SOConfigChange entry,
// carrying optional self-signed PQ PeerKeyBundles for newly admitted peers.
func BuildSOConfigChangeWithBundles(
	sharedObjectID string,
	currentConfig *SharedObjectConfig,
	nextConfig *SharedObjectConfig,
	changeType SOConfigChangeType,
	signerPrivKey crypto.PrivKey,
	revInfo *SORevocationInfo,
	keyBundles []*peer.PeerKeyBundle,
) (*SOConfigChange, error) {
	// Build the unsigned config change, attach optional PQ bundles, and sign it.
	entry := newSOConfigChange(sharedObjectID, currentConfig, nextConfig, changeType)
	entry.RevocationInfo = revInfo
	for _, b := range keyBundles {
		if b != nil {
			entry.KeyBundles = append(entry.KeyBundles, b.CloneVT())
		}
	}
	if err := signSOConfigChange(entry, signerPrivKey); err != nil {
		return nil, err
	}
	return entry, nil
}

// newSOConfigChange links an unsigned entry to the head of the current configuration.
// An empty head yields the genesis sequence number zero.
func newSOConfigChange(
	sharedObjectID string,
	currentConfig, nextConfig *SharedObjectConfig,
	changeType SOConfigChangeType,
) *SOConfigChange {
	var nextSeqno uint64
	if len(currentConfig.GetConfigChainHash()) != 0 {
		nextSeqno = currentConfig.GetConfigChainSeqno() + 1
	}
	return &SOConfigChange{
		SharedObjectId: sharedObjectID,
		ConfigSeqno:    nextSeqno,
		Config:         nextConfig.CloneVT(),
		ChangeType:     changeType,
		PreviousHash:   currentConfig.GetConfigChainHash(),
	}
}

// signSOConfigChange adds a signature over the entry body.
func signSOConfigChange(entry *SOConfigChange, signerPrivKey crypto.PrivKey) error {
	// Sign the body and append the signature.
	data, err := configChangeSignedBody(entry)
	if err != nil {
		return err
	}
	sig, err := peer.NewSignature(soConfigChangeSignatureContext, signerPrivKey, hash.HashType_HashType_SHA256, data, true)
	if err != nil {
		return errors.Wrap(err, "sign config change")
	}
	entry.Signatures = append(entry.Signatures, sig)
	return nil
}

// verifyConfigChangeAuthority checks that cfg authorizes the entry. Under
// group control a commit of cfg's voters decides it, with no signature, in
// the instance after the checkpoint it seals. Under
// owner control it carries at least one signature, each valid over the body,
// from a distinct signer, and each signer an OWNER of cfg. A SELF_ENROLL_PEER
// entry carries exactly one signature, by the enrolling peer, under either.
func verifyConfigChangeAuthority(entry *SOConfigChange, cfg *SharedObjectConfig) error {
	// A group decides every change except self-enrollment and quorum recovery.
	selfEnroll := entry.GetChangeType() == SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER
	recoverQuorum := entry.GetChangeType() == SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM
	if cfg.IsGroupControl() && !selfEnroll && !recoverQuorum {
		if len(entry.GetSignatures()) != 0 {
			return errors.New("group control record must not carry signatures")
		}
		sealed := entry.GetConfig().GetSealedCheckpoint()
		if sealed == nil {
			return errors.New("group control record must seal a checkpoint")
		}
		entryHash, err := HashSOConfigChange(entry)
		if err != nil {
			return err
		}
		return VerifyCommit(entry.GetSharedObjectId(), cfg, sealed.GetHeight()+1, entryHash, entry.GetCommit())
	}

	// Require signatures in the count the change type allows, and no commit.
	if len(entry.GetCommit()) != 0 {
		return errors.New("signed control record must not carry a commit")
	}
	sigs := entry.GetSignatures()
	if len(sigs) == 0 {
		return errors.New("missing signature")
	}
	if selfEnroll && len(sigs) != 1 {
		return errors.New("self-enroll must carry exactly one signature")
	}
	if recoverQuorum && len(sigs) != 1 {
		return errors.New("quorum recovery must carry exactly one signature")
	}

	// Verify each signature over the body from a distinct authorized signer.
	data, err := configChangeSignedBody(entry)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(sigs))
	for i, sig := range sigs {
		// Authenticate the signer over the body.
		sigPeerID, err := sig.Verify(soConfigChangeSignatureContext, data)
		if err != nil {
			return errors.Wrapf(err, "signatures[%d]", i)
		}
		signer := sigPeerID.String()
		if _, ok := seen[signer]; ok {
			return errors.Errorf("signatures[%d]: duplicate signer %s", i, signer)
		}
		seen[signer] = struct{}{}

		// Check the signer against the authorizing configuration.
		if selfEnroll {
			if err := validateSelfEnrollPeerChange(entry, cfg, signer); err != nil {
				return err
			}
		} else if recoverQuorum {
			if err := validateQuorumRecoveryChange(entry, cfg, signer); err != nil {
				return err
			}
		} else if !isOwnerPeer(cfg, signer) {
			return errors.Errorf("signer %s is not an OWNER in the config", signer)
		}
	}
	return nil
}

// validateQuorumRecoveryChange checks that signer matches the recovery
// authority committed in cfg and that the sealed checkpoint is preserved.
func validateQuorumRecoveryChange(entry *SOConfigChange, cfg *SharedObjectConfig, signer string) error {
	// Verify the signer matches the committed recovery authority.
	rec := cfg.GetQuorumRecovery()
	if rec == nil || rec.GetRecoveryPeerId() == "" {
		return errors.New("config has no quorum recovery authority")
	}
	if signer != rec.GetRecoveryPeerId() {
		return errors.Errorf("signer %s does not match quorum recovery authority %s", signer, rec.GetRecoveryPeerId())
	}

	// Preserve the sealed checkpoint so recovery never rolls back history.
	if sealed := cfg.GetSealedCheckpoint(); sealed.SizeVT() != 0 {
		if !sealed.EqualVT(entry.GetConfig().GetSealedCheckpoint()) {
			return errors.New("quorum recovery must preserve the sealed checkpoint")
		}
	}
	return nil
}

// isOwnerPeer reports whether a peer holds owner authority in the configuration.
func isOwnerPeer(cfg *SharedObjectConfig, peerID string) bool {
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == peerID && IsOwner(p.GetRole()) {
			return true
		}
	}
	return false
}

// participantRoleForEntity returns the strongest role granted to an entity.
func participantRoleForEntity(cfg *SharedObjectConfig, entityID string) SOParticipantRole {
	role := SOParticipantRole_SOParticipantRole_UNKNOWN
	for _, p := range cfg.GetParticipants() {
		if p.GetEntityId() != entityID {
			continue
		}
		if p.GetRole() > role {
			role = p.GetRole()
		}
	}
	return role
}

// EntityUsername returns the username recorded for an entity's participants,
// or empty when none records one.
func EntityUsername(cfg *SharedObjectConfig, entityID string) string {
	for _, p := range cfg.GetParticipants() {
		if p.GetEntityId() == entityID && p.GetUsername() != "" {
			return p.GetUsername()
		}
	}
	return ""
}

// validateSelfEnrollPeerChange checks enrollment shape and existing entity role bounds.
// The caller must independently authenticate the peer-to-entity relationship.
func validateSelfEnrollPeerChange(entry *SOConfigChange, cfg *SharedObjectConfig, signerPeerID string) error {
	// Enrollment preserves all configuration metadata.
	if cfg == nil {
		return errors.New("current config is required")
	}
	nextCfg := entry.GetConfig()
	if nextCfg == nil {
		return errors.New("next config is required")
	}
	prevRest, nextRest := cfg.CloneVT(), nextCfg.CloneVT()
	prevRest.Participants, nextRest.Participants = nil, nil
	if !prevRest.EqualVT(nextRest) {
		return errors.New("self-enroll may not mutate config metadata")
	}

	// Index the participant sets to check that exactly one peer is added.
	prevParticipants := cfg.GetParticipants()
	nextParticipants := nextCfg.GetParticipants()
	if len(nextParticipants) != len(prevParticipants)+1 {
		return errors.New("self-enroll must add exactly one participant")
	}
	prevByPeer := make(map[string]*SOParticipantConfig, len(prevParticipants))
	for _, p := range prevParticipants {
		prevByPeer[p.GetPeerId()] = p
	}
	nextByPeer := make(map[string]*SOParticipantConfig, len(nextParticipants))
	for _, p := range nextParticipants {
		nextByPeer[p.GetPeerId()] = p
	}

	// Preserve every existing participant and its authority.
	for peerID, prevParticipant := range prevByPeer {
		nextParticipant, ok := nextByPeer[peerID]
		if !ok {
			return errors.New("self-enroll must preserve existing participants")
		}
		if !prevParticipant.EqualVT(nextParticipant) {
			return errors.New("self-enroll may not modify existing participants")
		}
	}

	// Find the sole added participant, which must not already be a participant.
	if _, exists := prevByPeer[signerPeerID]; exists {
		return errors.New("self-enroll signer is already a participant")
	}
	addedParticipants := slices.DeleteFunc(
		slices.Clone(nextParticipants),
		func(p *SOParticipantConfig) bool {
			_, ok := prevByPeer[p.GetPeerId()]
			return ok
		},
	)
	if len(addedParticipants) != 1 {
		return errors.New("self-enroll must add exactly one new participant")
	}
	addedParticipant := addedParticipants[0]

	// Bind the added participant to the signature and an existing entity.
	if addedParticipant.GetPeerId() != signerPeerID {
		return errors.New("self-enroll signer must match the added participant")
	}
	if addedParticipant.GetEntityId() == "" {
		return errors.New("self-enroll participant requires entity_id")
	}
	// Note: this validator only verifies the config-chain shape and same-entity
	// role bounds. Callers must separately verify that signerPeerID actually
	// belongs to addedParticipant.entity_id. The cloud path enforces that by
	// binding the authenticated account header to SELF_ENROLL_PEER requests.
	// Any future non-cloud / P2P path must provide an equivalent peer-to-entity
	// binding before accepting this change type.

	// Bound the enrollment role by the entity's existing authority.
	currentRole := participantRoleForEntity(cfg, addedParticipant.GetEntityId())
	if currentRole == SOParticipantRole_SOParticipantRole_UNKNOWN {
		return errors.New("self-enroll entity is not a current participant")
	}
	if addedParticipant.GetRole() > currentRole {
		return errors.New("self-enroll role escalation is not allowed")
	}
	if addedParticipant.GetVotingWeight() != 0 {
		return errors.New("self-enroll may not grant a vote")
	}

	// Only an admitting owner records an account claim.
	if addedParticipant.GetAccountClaim().SizeVT() != 0 {
		return errors.New("self-enroll may not claim an account")
	}

	// The enrolling peer may not rename its entity.
	if addedParticipant.GetUsername() != EntityUsername(cfg, addedParticipant.GetEntityId()) {
		return errors.New("self-enroll username must match the entity's recorded username")
	}

	return nil
}
