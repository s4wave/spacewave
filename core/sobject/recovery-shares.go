package sobject

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	"github.com/s4wave/spacewave/net/peer"
)

// CreateSORecoveryShares makes a recovery envelope for host's shared object
// and the share codes that open it, for signer to save. It stores nothing. The
// codes work once ConfirmSORecoveryShares puts the envelope in the config, so
// an owner who loses them before that loses nothing. RecoveryShares.tla models
// both steps.
func CreateSORecoveryShares(ctx context.Context, host *SOHost, signer crypto.PrivKey) (*SOQuorumRecoveryEnvelope, []string, error) {
	// Show codes only to a peer that can put them in use.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "get current SO state")
	}
	if err := checkRecoverySigner(state.GetConfig(), signer); err != nil {
		return nil, nil, err
	}

	// Build the envelope.
	return BuildSOQuorumRecoveryEnvelope(
		host.GetSharedObjectID(),
		DefaultQuorumRecoveryThreshold,
		DefaultQuorumRecoveryTotalShares,
	)
}

// ConfirmSORecoveryShares puts env, which CreateSORecoveryShares made, in the
// config of host's shared object and records that its shares were handed out.
// The codes prove that signer saved them: ConfirmSORecoveryShares returns
// false, and changes nothing, unless they open env. The envelope replaces any
// older one, whose shares stop working. Under group control it returns
// ErrAwaitingGroup, and the shares work once the group agrees. Confirming the
// envelope the config already holds does nothing.
func ConfirmSORecoveryShares(
	ctx context.Context,
	host *SOHost,
	env *SOQuorumRecoveryEnvelope,
	codes []string,
	signer crypto.PrivKey,
) (bool, error) {
	// Require the codes to open the envelope.
	sharedObjectID := host.GetSharedObjectID()
	if err := checkNewRecoveryEnvelope(env); err != nil {
		return false, err
	}
	_, res, err := UnlockSOQuorumRecoveryEnvelope(sharedObjectID, env, codes)
	if err != nil {
		return false, err
	}
	if !res.GetSuccess() {
		return false, nil
	}
	if err := checkRecoveryCodes(sharedObjectID, env, codes, res); err != nil {
		return false, err
	}

	// Stop when the config already holds the envelope.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return false, errors.Wrap(err, "get current SO state")
	}
	current := state.GetConfig()
	if err := checkRecoverySigner(current, signer); err != nil {
		return false, err
	}
	issued := env.CloneVT()
	issued.SharesHandedOut = true
	if current.GetQuorumRecovery().EqualVT(issued) {
		return true, nil
	}

	// Commit the envelope and the handout in one change.
	next := current.CloneVT()
	next.QuorumRecovery = issued
	if err := ChangeSOConfig(ctx, host, state, next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_CONTROL, signer, nil, nil); err != nil {
		return false, err
	}
	return true, nil
}

// checkRecoverySigner checks that signer may replace the recovery envelope of
// cfg: an owner under owner control, or a voter under group control.
func checkRecoverySigner(cfg *SharedObjectConfig, signer crypto.PrivKey) error {
	// Identify the signer.
	id, err := peer.IDFromPrivateKey(signer)
	if err != nil {
		return err
	}

	// Check it against who controls the shared object.
	if cfg.IsGroupControl() {
		if cfg.VotingWeight(id.String()) == 0 {
			return errors.New("only a voter can change the recovery shares")
		}
		return nil
	}
	if !isOwnerPeer(cfg, id.String()) {
		return errors.New("only an owner can change the recovery shares")
	}
	return nil
}

// checkNewRecoveryEnvelope checks that env's public fields describe the
// envelope sealed in it and the default sharing, so that recovery later asks
// for the number of shares that opens it.
func checkNewRecoveryEnvelope(env *SOQuorumRecoveryEnvelope) error {
	// Require the default number of shares.
	if env.GetThreshold() != DefaultQuorumRecoveryThreshold || env.GetTotalShares() != DefaultQuorumRecoveryTotalShares {
		return errors.New("recovery envelope does not have the default number of shares")
	}

	// Compare the fields with the sealed envelope.
	sealed := &envelope.Envelope{}
	if err := sealed.UnmarshalVT(env.GetEnvelopeData()); err != nil {
		return errors.Wrap(err, "unmarshal quorum recovery envelope")
	}
	if sealed.GetEnvelopeId() != env.GetEnvelopeId() ||
		sealed.GetThreshold() != env.GetThreshold() ||
		len(sealed.GetKeypairs()) != int(env.GetTotalShares()) ||
		len(sealed.GetGrants()) != int(env.GetTotalShares()) {
		return errors.New("recovery envelope fields differ from the sealed envelope")
	}
	return nil
}

// checkRecoveryCodes checks that codes, which opened env with the result res,
// each hold one share, so that nobody opens env with fewer codes than its
// threshold says. The shares of a code that is not in codes stay sealed, and go
// unchecked.
func checkRecoveryCodes(
	sharedObjectID string,
	env *SOQuorumRecoveryEnvelope,
	codes []string,
	res *envelope.EnvelopeUnlockResult,
) error {
	// Require as many grants as the threshold needs shares.
	if len(res.GetUnlockedGrantIndexes()) < int(env.GetThreshold()+1) {
		return errors.New("recovery envelope opens with fewer grants than its threshold")
	}

	// Open the envelope with each code alone.
	for _, code := range codes {
		_, alone, err := UnlockSOQuorumRecoveryEnvelope(sharedObjectID, env, []string{code})
		if err != nil {
			return err
		}
		if alone.GetSharesAvailable() > 1 {
			return errors.New("one recovery code holds more than one share")
		}
	}
	return nil
}
