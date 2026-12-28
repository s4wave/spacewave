package sobject

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"slices"
	"strings"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// soQuorumRecoveryEnvelopeContext domain-separates quorum recovery envelopes.
	soQuorumRecoveryEnvelopeContext = "sobject quorum recovery v1"

	// quorumRecoverySharePrefix prefixes compact copy-pasteable Shamir share codes.
	quorumRecoverySharePrefix = "SWREC1-"

	// DefaultQuorumRecoveryThreshold is the CIRCL Shamir degree for default
	// 2-of-3 quorum recovery envelopes (threshold + 1 = 2 shares required).
	DefaultQuorumRecoveryThreshold uint32 = 1

	// DefaultQuorumRecoveryTotalShares is the default number of Shamir shares
	// generated for a Space recovery envelope.
	DefaultQuorumRecoveryTotalShares uint32 = 3
)

// QuorumHealthSnapshot summarizes live quorum reachability and recovery
// envelope metadata for a SharedObject.
type QuorumHealthSnapshot struct {
	// Control holds the current control consensus state.
	Control SOControl
	// QuorumUp reports whether reachable voting weight meets quorum.
	QuorumUp bool
	// Degraded reports whether any voter is unreachable while quorum holds.
	Degraded bool
	// LocalWritesEnabled reports whether the local peer can admit writes.
	LocalWritesEnabled bool
	// TotalWeight is the sum of voting weights in the current config.
	TotalWeight uint64
	// QuorumWeight is the minimum voting weight required for quorum.
	QuorumWeight uint64
	// ReachableWeight is the voting weight currently reachable.
	ReachableWeight uint64
	// HasRecoveryEnvelope reports whether a recovery envelope is present.
	HasRecoveryEnvelope bool
	// SharesHandedOut reports that an owner proved they hold the envelope's
	// shares. Without it nobody may be able to use the envelope.
	SharesHandedOut bool
	// RecoveryEnvelopeID identifies the active recovery envelope.
	RecoveryEnvelopeID string
	// SharesNeeded is the number of shares required to unlock the envelope.
	SharesNeeded uint32
	// TotalShares is the total number of shares generated for the envelope.
	TotalShares uint32
	// UnreachableVoterPeerIDs lists voting peers that are not reachable.
	UnreachableVoterPeerIDs []string
}

// QuorumRecoveryHost is an optional interface on SharedObject implementations
// that can execute Shamir quorum recovery against their SOHost.
type QuorumRecoveryHost interface {
	// ExecuteQuorumRecovery unlocks the Space's Shamir recovery envelope and
	// commits a SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM config change.
	ExecuteQuorumRecovery(
		ctx context.Context,
		shares []string,
		removePeerIDs []string,
		targetControl SOControl,
	) (*QuorumRecoveryResult, error)
	// CreateRecoveryShares makes shares for the local peer to save, as
	// CreateSORecoveryShares does.
	CreateRecoveryShares(ctx context.Context) (*SOQuorumRecoveryEnvelope, []string, error)
	// ConfirmRecoveryShares puts env in use once shares prove the local peer
	// saved them, as ConfirmSORecoveryShares does.
	ConfirmRecoveryShares(ctx context.Context, env *SOQuorumRecoveryEnvelope, shares []string) (bool, error)
}

// BuildSOQuorumRecoveryEnvelope generates a fresh recovery authority keypair,
// splits its sealed payload into totalShares Shamir shares with degree
// threshold (requiring threshold+1 shares to unlock), and returns the
// persistable envelope plus the raw share codes for the owner to store safely.
func BuildSOQuorumRecoveryEnvelope(
	sharedObjectID string,
	threshold uint32,
	totalShares uint32,
) (*SOQuorumRecoveryEnvelope, []string, error) {
	// Validate inputs before generating cryptographic material.
	if sharedObjectID == "" {
		return nil, nil, ErrEmptySharedObjectID
	}
	if totalShares == 0 {
		return nil, nil, errors.New("total shares must be at least 1")
	}
	if totalShares < threshold+1 {
		return nil, nil, envelope.ErrInvalidThreshold
	}

	// Generate the recovery authority keypair and bind its peer ID.
	recoveryPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, nil, errors.Wrap(err, "generate recovery authority key")
	}
	recoveryPeerID, err := peer.IDFromPrivateKey(recoveryPriv)
	if err != nil {
		return nil, nil, errors.Wrap(err, "derive recovery peer id")
	}
	recoveryPem, err := keypem.MarshalPrivKeyPem(recoveryPriv)
	if err != nil {
		return nil, nil, errors.Wrap(err, "marshal recovery private key")
	}
	defer scrub.Scrub(recoveryPem)

	// Marshal the plaintext recovery material and scrub on return.
	material := &SOQuorumRecoveryMaterial{
		SharedObjectId:     sharedObjectID,
		RecoveryPrivKeyPem: recoveryPem,
	}
	materialData, err := material.MarshalVT()
	if err != nil {
		return nil, nil, errors.Wrap(err, "marshal quorum recovery material")
	}
	defer scrub.Scrub(materialData)

	// Generate one share keypair per Shamir grant.
	sharePubs := make([]crypto.PubKey, totalShares)
	shareCodes := make([]string, totalShares)
	grantConfigs := make([]*envelope.EnvelopeGrantConfig, totalShares)
	for i := range totalShares {
		sharePriv, sharePub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "generate recovery share key %d", i)
		}
		rawPriv, err := crypto.MarshalPrivateKey(sharePriv)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "marshal recovery share key %d", i)
		}
		shareCodes[i] = quorumRecoverySharePrefix + base64.RawURLEncoding.EncodeToString(rawPriv)
		scrub.Scrub(rawPriv)
		sharePubs[i] = sharePub
		grantConfigs[i] = &envelope.EnvelopeGrantConfig{
			ShareCount:     1,
			KeypairIndexes: []uint32{i},
		}
	}

	// Seal the recovery material with CIRCL Ristretto255 Shamir secret sharing.
	env, err := envelope.BuildEnvelope(
		rand.Reader,
		soQuorumRecoveryEnvelopeContext,
		materialData,
		sharePubs,
		&envelope.EnvelopeConfig{
			Threshold:    threshold,
			TotalShares:  totalShares,
			GrantConfigs: grantConfigs,
		},
	)
	if err != nil {
		return nil, nil, errors.Wrap(err, "build quorum recovery envelope")
	}
	envData, err := env.MarshalVT()
	if err != nil {
		return nil, nil, errors.Wrap(err, "marshal quorum recovery envelope")
	}

	return &SOQuorumRecoveryEnvelope{
		RecoveryPeerId: recoveryPeerID.String(),
		EnvelopeId:     env.GetEnvelopeId(),
		Threshold:      threshold,
		TotalShares:    totalShares,
		EnvelopeData:   envData,
	}, shareCodes, nil
}

// ParseQuorumRecoveryShare decodes a user-supplied share code (SWREC1-... or
// raw PEM) into a private key for envelope unlocking.
func ParseQuorumRecoveryShare(share string) (crypto.PrivKey, error) {
	trimmed := strings.TrimSpace(share)
	if trimmed == "" {
		return nil, errors.New("empty recovery share")
	}
	if after, ok := strings.CutPrefix(trimmed, quorumRecoverySharePrefix); ok {
		raw, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil {
			return nil, errors.Wrap(err, "decode recovery share")
		}
		defer scrub.Scrub(raw)
		return crypto.UnmarshalPrivateKey(raw)
	}
	return keypem.ParsePrivKeyPem([]byte(trimmed))
}

// UnlockSOQuorumRecoveryEnvelope decrypts env using the supplied share codes.
// When fewer than threshold+1 valid shares are supplied, it returns (nil, result, nil).
func UnlockSOQuorumRecoveryEnvelope(
	sharedObjectID string,
	env *SOQuorumRecoveryEnvelope,
	shareCodes []string,
) (crypto.PrivKey, *envelope.EnvelopeUnlockResult, error) {
	// Validate the envelope and parse each valid share code.
	if env == nil || len(env.GetEnvelopeData()) == 0 {
		return nil, nil, errors.New("quorum recovery envelope is required")
	}
	envMsg := &envelope.Envelope{}
	if err := envMsg.UnmarshalVT(env.GetEnvelopeData()); err != nil {
		return nil, nil, errors.Wrap(err, "unmarshal quorum recovery envelope")
	}
	privKeys := make([]crypto.PrivKey, 0, len(shareCodes))
	for _, code := range shareCodes {
		if strings.TrimSpace(code) == "" {
			continue
		}
		priv, err := ParseQuorumRecoveryShare(code)
		if err != nil {
			continue
		}
		privKeys = append(privKeys, priv)
	}

	// Attempt threshold unlock in Go via net/envelope.
	payload, result, err := envelope.UnlockEnvelope(soQuorumRecoveryEnvelopeContext, envMsg, privKeys)
	if err != nil {
		return nil, nil, errors.Wrap(err, "unlock quorum recovery envelope")
	}
	if !result.GetSuccess() {
		return nil, result, nil
	}
	defer scrub.Scrub(payload)

	// Decode and authenticate the recovery authority key against the config.
	material := &SOQuorumRecoveryMaterial{}
	if err := material.UnmarshalVT(payload); err != nil {
		return nil, nil, errors.Wrap(err, "unmarshal quorum recovery material")
	}
	defer scrub.Scrub(material.RecoveryPrivKeyPem)
	if material.GetSharedObjectId() != sharedObjectID {
		return nil, nil, errors.New("quorum recovery material is bound to another shared object")
	}

	// Parse the recovered private key and verify it matches the config authority.
	recoveryPriv, err := keypem.ParsePrivKeyPem(material.GetRecoveryPrivKeyPem())
	if err != nil {
		return nil, nil, errors.Wrap(err, "parse recovery private key")
	}
	recoveryPeerID, err := peer.IDFromPrivateKey(recoveryPriv)
	if err != nil {
		return nil, nil, errors.Wrap(err, "derive recovered peer id")
	}
	if recoveryPeerID.String() != env.GetRecoveryPeerId() {
		return nil, nil, errors.New("recovered key does not match config recovery authority")
	}
	return recoveryPriv, result, nil
}

// EvaluateQuorumHealth computes the current quorum reachability and recovery
// envelope status from state, health, and selfPeerID.
func EvaluateQuorumHealth(
	state *SOState,
	health *SharedObjectHealth,
	selfPeerID string,
) *QuorumHealthSnapshot {
	// Default to healthy owner control when state has not loaded yet.
	cfg := state.GetConfig()
	snap := &QuorumHealthSnapshot{
		Control:            cfg.GetControl(),
		QuorumUp:           true,
		LocalWritesEnabled: true,
	}
	if rec := cfg.GetQuorumRecovery(); rec.GetRecoveryPeerId() != "" {
		snap.HasRecoveryEnvelope = true
		snap.SharesHandedOut = rec.GetSharesHandedOut()
		snap.RecoveryEnvelopeID = rec.GetEnvelopeId()
		snap.SharesNeeded = rec.GetThreshold() + 1
		snap.TotalShares = rec.GetTotalShares()
	}
	if !cfg.IsGroupControl() {
		return snap
	}

	// Compute total, quorum, and currently reachable voting weight.
	total := cfg.TotalVotingWeight()
	quorumWeight := (total*2)/3 + 1
	connected := make(map[string]struct{}, len(health.GetSyncPeers()))
	for _, sp := range health.GetSyncPeers() {
		if sp.GetConnected() {
			connected[sp.GetPeerId()] = struct{}{}
		}
	}
	var reachable uint64
	var unreachable []string
	for _, p := range cfg.GetParticipants() {
		w := uint64(p.GetVotingWeight())
		if w == 0 {
			continue
		}
		pid := p.GetPeerId()
		if pid == selfPeerID {
			reachable += w
			continue
		}
		if _, ok := connected[pid]; ok {
			reachable += w
			continue
		}
		unreachable = append(unreachable, pid)
	}
	slices.Sort(unreachable)

	// Record degraded status while keeping local data writes enabled.
	quorumUp := HasQuorum(reachable, total)
	snap.TotalWeight = total
	snap.QuorumWeight = quorumWeight
	snap.ReachableWeight = reachable
	snap.QuorumUp = quorumUp
	snap.Degraded = !quorumUp
	snap.UnreachableVoterPeerIDs = unreachable
	return snap
}

// RecoverSOQuorum unlocks the Shamir recovery envelope stored in host's config
// using shareCodes, removes any requested lost peers, and commits a
// SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM config change signed by the recovered key.
func RecoverSOQuorum(
	ctx context.Context,
	host *SOHost,
	shareCodes []string,
	removePeerIDs []string,
	targetControl SOControl,
) (*QuorumRecoveryResult, error) {
	// Read the current state and verify a recovery envelope exists.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get current SO state")
	}
	cfg := state.GetConfig()
	rec := cfg.GetQuorumRecovery()
	if rec == nil || rec.GetRecoveryPeerId() == "" {
		return nil, errors.New("this Space has no quorum recovery envelope")
	}

	// Unlock the recovery authority key with the supplied Shamir shares.
	recoveryPriv, unlockRes, err := UnlockSOQuorumRecoveryEnvelope(host.sharedObjectID, rec, shareCodes)
	if err != nil {
		return nil, err
	}
	if !unlockRes.GetSuccess() {
		return &QuorumRecoveryResult{
			Recovered:        false,
			SharesAvailable:  unlockRes.GetSharesAvailable(),
			SharesNeeded:     unlockRes.GetSharesNeeded(),
			ConfigChainSeqno: cfg.GetConfigChainSeqno(),
		}, nil
	}

	// Build the recovered configuration, preserving the sealed checkpoint.
	nextCfg := cfg.CloneVT()
	if len(removePeerIDs) > 0 {
		removeSet := make(map[string]struct{}, len(removePeerIDs))
		for _, id := range removePeerIDs {
			removeSet[id] = struct{}{}
		}
		kept := make([]*SOParticipantConfig, 0, len(nextCfg.GetParticipants()))
		for _, p := range nextCfg.GetParticipants() {
			if _, drop := removeSet[p.GetPeerId()]; drop {
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == 0 {
			return nil, errors.New("quorum recovery must keep at least one participant")
		}
		nextCfg.Participants = kept
		nextCfg.RosterDroppedPeerIds = slices.DeleteFunc(nextCfg.RosterDroppedPeerIds, func(id string) bool {
			_, drop := removeSet[id]
			return drop
		})
	}
	nextCfg.Control = targetControl
	if targetControl == SOControl_SO_CONTROL_GROUP {
		nextCfg.Participants = DefaultVotingWeights(nextCfg.GetParticipants())
	} else {
		for _, p := range nextCfg.GetParticipants() {
			p.VotingWeight = 0
		}
	}
	nextCfg.SealedCheckpoint = cfg.GetSealedCheckpoint().CloneVT()

	// Sign and apply the quorum recovery config change.
	entry, err := BuildSOConfigChange(
		host.sharedObjectID,
		cfg,
		nextCfg,
		SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM,
		recoveryPriv,
		nil,
	)
	if err != nil {
		return nil, errors.Wrap(err, "build quorum recovery config change")
	}
	if err := host.ApplyConfigChange(ctx, entry, nil); err != nil {
		return nil, errors.Wrap(err, "apply quorum recovery config change")
	}
	return &QuorumRecoveryResult{
		Recovered:        true,
		SharesAvailable:  unlockRes.GetSharesAvailable(),
		SharesNeeded:     unlockRes.GetSharesNeeded(),
		ConfigChainSeqno: entry.GetConfigSeqno(),
	}, nil
}
