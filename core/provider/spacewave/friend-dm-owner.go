package provider_spacewave

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	spacewave_chat "github.com/s4wave/spacewave/sdk/chat"
)

// FriendDmChannelObjectKey is the one canonical ChatChannel object key in a
// friend DM Space. Each DM has its own World, so the key is deterministic per
// Space without creating a second transcript.
const FriendDmChannelObjectKey = "chat/channel/dm"

// FriendDmOpenResult contains the mounted-space identity for a friend DM.
type FriendDmOpenResult struct {
	// SharedObjectRef references the friend DM Space.
	SharedObjectRef *sobject.SharedObjectRef
	// SharedObjectMeta is the friend DM Space's metadata.
	SharedObjectMeta *sobject.SharedObjectMeta
}

// OpenFriendDM authorizes, creates, or opens the canonical friend DM Space.
// Only the Cloud-selected account owner mutates participant grants. Every
// authenticated writer or owner ensures the deterministic channel.
func (a *ProviderAccount) OpenFriendDM(
	ctx context.Context,
	targetAccountID string,
) (*FriendDmOpenResult, error) {
	// Resolve the authenticated cloud client.
	cli, err := a.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Load and validate the friend-DM bootstrap record.
	targetAccountID = strings.TrimSpace(targetAccountID)
	bootstrap, err := cli.GetFriendDM(ctx, targetAccountID)
	if err != nil {
		return nil, err
	}

	// Resolve local account and session identity.
	priv := cli.GetSessionSigner().PrivKey()
	localAccountID := a.GetAccountID()
	localPeerID := a.GetCurrentSessionPeerID().String()
	if err := validateFriendDmBootstrap(
		bootstrap,
		localAccountID,
		targetAccountID,
		localPeerID,
	); err != nil {
		return nil, err
	}

	// Create the canonical Space when bootstrap is not ready.
	if !bootstrap.Ready {
		created, err := a.createFriendDM(ctx, cli, bootstrap, targetAccountID, priv)
		if err != nil {
			return nil, err
		}
		bootstrap = created
	}
	if !bootstrap.Ready {
		return nil, errors.New("friend dm is not ready")
	}

	// Mount the canonical shared object.
	ref := a.buildSharedObjectRef(bootstrap.SharedObjectId)
	swSO, relSO, err := a.mountSpaceSO(ctx, bootstrap.SharedObjectId)
	if err != nil {
		return nil, err
	}
	defer relSO()

	// Read participant state before applying owner-authorized actions.
	state, err := swSO.host.getHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "read friend dm state")
	}

	// Reconcile grants and the deterministic channel for writable participants.
	localParticipant := participantConfigForPeer(state.GetConfig(), localPeerID)
	if localParticipant != nil && sobject.CanWriteOps(localParticipant.GetRole()) {
		if bootstrap.OwnerAccountId == localAccountID &&
			sobject.IsOwner(localParticipant.GetRole()) {
			if err := swSO.reconcileFriendDmParticipants(
				ctx,
				bootstrap.Accounts,
				localPeerID,
			); err != nil {
				return nil, errors.Wrap(err, "reconcile friend dm participants")
			}
		}
		if err := ensureFriendDmChannel(
			ctx,
			a.p.b,
			ref,
			swSO.GetPeerID(),
		); err != nil {
			return nil, errors.Wrap(err, "ensure friend dm channel")
		}
	}

	// Build the shared-object metadata response.
	meta, err := space.NewSharedObjectMeta("Friend DM")
	if err != nil {
		return nil, errors.Wrap(err, "build friend dm metadata")
	}

	// Return the mounted Space identity.
	return &FriendDmOpenResult{
		SharedObjectRef:  ref,
		SharedObjectMeta: meta,
	}, nil
}

// createFriendDM creates the canonical friend DM Space that bootstrap lists
// as not ready, as its owner, and returns the ready bootstrap. A 409 that is
// not stale recovery envelopes means another writer created it first, so this
// returns what the Cloud then holds. The genesis seals recovery envelopes to the
// accounts' recovery keypairs in bootstrap. When the Cloud answers 409
// stale_recovery_envelopes, those keypairs changed since the bootstrap read:
// this loads the bootstrap again, seals again and retries, at most
// maxStaleRecoveryRetries times.
func (a *ProviderAccount) createFriendDM(
	ctx context.Context,
	cli *SessionClient,
	bootstrap *api.GetFriendDmResponse,
	targetAccountID string,
	priv crypto.PrivKey,
) (*api.GetFriendDmResponse, error) {
	// Create the Space, sealing to fresh keypairs after a stale rejection.
	localAccountID := a.GetAccountID()
	localPeerID := a.GetCurrentSessionPeerID().String()
	var created *api.GetFriendDmResponse
	err := retryStaleRecovery(
		ctx,
		a.GetLogger(),
		func(ctx context.Context) error {
			// Load the bootstrap again for the accounts' current keypairs.
			fresh, err := cli.GetFriendDM(ctx, targetAccountID)
			if err != nil {
				return err
			}
			if err := validateFriendDmBootstrap(fresh, localAccountID, targetAccountID, localPeerID); err != nil {
				return err
			}
			bootstrap = fresh
			return nil
		},
		func(ctx context.Context) error {
			// Another writer may have created the Space since the read.
			if bootstrap.Ready {
				created = bootstrap
				return nil
			}
			if bootstrap.OwnerAccountId != localAccountID {
				return errors.New("friend dm is not ready and caller is not owner")
			}

			// Build the signed initial state sealed to the bootstrap's keypairs.
			stateData, err := buildInitialWorldStateData(true)
			if err != nil {
				return err
			}
			state, err := buildStandaloneSpaceInitState(
				a.GetLogger(),
				localAccountID,
				"",
				bootstrap.SharedObjectId,
				priv,
				buildStandaloneSpaceInitStepFactorySet(),
				stateData,
				bootstrap.Accounts,
				sealFriendDmRecovery(bootstrap.Accounts),
			)
			if err != nil {
				return errors.Wrap(err, "build friend dm initial state")
			}
			configState, checkpointState, err := marshalInitialState(state)
			if err != nil {
				return errors.Wrap(err, "marshal friend dm initial state")
			}

			// Publish it.
			created, err = cli.CreateFriendDMWithState(ctx, targetAccountID, localAccountID, configState, checkpointState)
			return err
		},
	)

	// Reload the Space after another writer's create wins the conflict.
	conflicted := false
	if err != nil {
		var cloudErr *cloudError
		if !errors.As(err, &cloudErr) ||
			cloudErr.StatusCode != http.StatusConflict ||
			clouderror.IsStaleRecoveryEnvelopes(err) {
			return nil, err
		}
		conflicted = true
		created, err = cli.GetFriendDM(ctx, targetAccountID)
		if err != nil {
			return nil, errors.Wrap(err, "reload friend dm after conflict")
		}
	}

	// Require the created Space to be ready for the same account pair.
	if err := validateFriendDmBootstrap(created, localAccountID, targetAccountID, localPeerID); err != nil {
		return nil, err
	}
	if !created.Ready {
		readyErr := "friend dm create did not produce ready state"
		if conflicted {
			readyErr = "friend dm conflict did not produce ready state"
		}
		return nil, errors.New(readyErr)
	}
	return created, nil
}

// validateFriendDmBootstrap checks the authenticated account pair and their peer identities.
func validateFriendDmBootstrap(
	bootstrap *api.GetFriendDmResponse,
	localAccountID string,
	targetAccountID string,
	localPeerID string,
) error {
	// Require a bootstrap response with two distinct accounts.
	if bootstrap == nil {
		return errors.New("friend dm response is missing")
	}
	if localAccountID == "" || targetAccountID == "" || localAccountID == targetAccountID {
		return errors.New("friend dm requires two distinct accounts")
	}
	if len(bootstrap.Accounts) != 2 {
		return errors.New("friend dm response must contain two accounts")
	}

	// Validate each account's sessions and recovery peers for uniqueness.
	accountsByID := make(map[string]*api.FriendDmAccount, len(bootstrap.Accounts))
	peers := friendDmPeers{
		sessions: make(map[string]struct{}),
		recovery: make(map[string]struct{}),
	}
	for _, account := range bootstrap.Accounts {
		if _, ok := accountsByID[account.GetAccountId()]; ok {
			return errors.New("friend dm response contains duplicate account")
		}
		accountsByID[account.GetAccountId()] = account
		if err := peers.addAccount(account); err != nil {
			return err
		}
	}

	// Require both authenticated accounts and the local session in the response.
	localAccount, localOK := accountsByID[localAccountID]
	targetAccount, targetOK := accountsByID[targetAccountID]
	if !localOK || !targetOK || len(accountsByID) != 2 {
		return errors.New("friend dm response does not contain the authenticated pair")
	}
	localPeerFound := false
	for _, sess := range localAccount.Sessions {
		if sess.GetPeerId() == localPeerID {
			localPeerFound = true
			break
		}
	}
	if !localPeerFound {
		return errors.New("friend dm response does not contain the authenticated session")
	}

	// Verify the owner account and canonical shared object ID.
	if bootstrap.OwnerAccountId != localAccountID &&
		bootstrap.OwnerAccountId != targetAccountID {
		return errors.New("friend dm owner is outside account pair")
	}
	expectedID := deriveFriendDmSharedObjectID(localAccount, targetAccount)
	if bootstrap.SharedObjectId != expectedID {
		return errors.Errorf(
			"friend dm response has noncanonical shared object id %q",
			bootstrap.SharedObjectId,
		)
	}
	return nil
}

// friendDmPeers holds the session and recovery peers the accounts of a friend
// DM bootstrap already named, so the second account cannot repeat them.
type friendDmPeers struct {
	// sessions holds each session peer ID an account named.
	sessions map[string]struct{}
	// recovery holds each recovery peer ID an account named.
	recovery map[string]struct{}
}

// addAccount records account's session and recovery peers, refusing a repeated
// peer ID, an unparsable one or an empty list.
func (p friendDmPeers) addAccount(account *api.FriendDmAccount) error {
	// Require each session peer to be listed, unique and well formed.
	if len(account.Sessions) == 0 {
		return errors.Errorf(
			"friend dm account %s has no active sessions",
			account.GetAccountId(),
		)
	}
	for _, sess := range account.Sessions {
		if _, ok := p.sessions[sess.GetPeerId()]; ok {
			return errors.Errorf(
				"friend dm response contains duplicate session peer %s",
				sess.GetPeerId(),
			)
		}
		p.sessions[sess.GetPeerId()] = struct{}{}
		if _, err := peer.ParsePeerID(sess.GetPeerId()); err != nil {
			return errors.Wrapf(err, "parse friend dm peer %s", sess.GetPeerId())
		}
	}

	// Require each recovery peer to be listed, unique and well formed.
	if len(account.RecoveryKeypairs) == 0 {
		return errors.Errorf(
			"friend dm account %s has no recovery keypairs",
			account.GetAccountId(),
		)
	}
	for _, recoveryPeer := range account.RecoveryKeypairs {
		if _, ok := p.recovery[recoveryPeer.GetPeerId()]; ok {
			return errors.Errorf(
				"friend dm response contains duplicate recovery peer %s",
				recoveryPeer.GetPeerId(),
			)
		}
		p.recovery[recoveryPeer.GetPeerId()] = struct{}{}
		if _, err := peer.ParsePeerID(recoveryPeer.GetPeerId()); err != nil {
			return errors.Wrapf(
				err,
				"parse friend dm recovery peer %s",
				recoveryPeer.GetPeerId(),
			)
		}
	}
	return nil
}

// friendDmParticipant describes a session peer to enroll in a friend DM.
type friendDmParticipant struct {
	// peerID is the session identity to enroll.
	peerID string
	// accountID is the account that holds the session.
	accountID string
	// username is the account username recorded on the participant.
	username string
	// role is the participant role required by the account.
	role sobject.SOParticipantRole
}

// friendDmParticipantPlan lists the changes needed to reconcile active friend DM sessions.
type friendDmParticipantPlan struct {
	// removals lists peers whose participant entries are stale.
	removals []string
	// additions lists missing or changed participant entries.
	additions []friendDmParticipant
}

// buildFriendDmParticipantPlan reconciles participant entries against active account sessions.
func buildFriendDmParticipantPlan(
	current []*sobject.SOParticipantConfig,
	accounts []*api.FriendDmAccount,
	localPeerID string,
) (friendDmParticipantPlan, error) {
	// Map each active session peer to its account and each account to its
	// username, rejecting duplicate peers.
	desired := make(map[string]string)
	usernames := make(map[string]string, len(accounts))
	for _, account := range accounts {
		usernames[account.GetAccountId()] = account.GetEntityId()
		for _, sess := range account.Sessions {
			if _, ok := desired[sess.GetPeerId()]; ok {
				return friendDmParticipantPlan{}, errors.Errorf(
					"friend dm peer %s appears more than once",
					sess.GetPeerId(),
				)
			}
			desired[sess.GetPeerId()] = account.GetAccountId()
		}
	}

	// Index current participants and verify the local owner is authoritative.
	currentByPeer := make(map[string]*sobject.SOParticipantConfig, len(current))
	for _, participant := range current {
		currentByPeer[participant.GetPeerId()] = participant
	}
	localAccountID, localPresent := desired[localPeerID]
	if !localPresent {
		return friendDmParticipantPlan{}, errors.New("local owner peer is not an active session")
	}
	if participant := currentByPeer[localPeerID]; participant == nil ||
		participant.GetEntityId() != localAccountID ||
		!sobject.IsOwner(participant.GetRole()) {
		return friendDmParticipantPlan{}, errors.New("local owner participant is not authoritative")
	}

	// Remove current participants that no longer match the desired plan.
	plan := friendDmParticipantPlan{}
	for _, participant := range current {
		accountID, ok := desired[participant.GetPeerId()]
		if participant.GetPeerId() == localPeerID && (!ok || accountID != localAccountID) {
			return friendDmParticipantPlan{}, errors.New("cannot remove local owner participant")
		}
		if ok && accountID == participant.GetEntityId() {
			desiredRole := sobject.SOParticipantRole_SOParticipantRole_WRITER
			if accountID == localAccountID {
				desiredRole = sobject.SOParticipantRole_SOParticipantRole_OWNER
			}
			if participant.GetRole() == desiredRole {
				continue
			}
		}
		plan.removals = append(plan.removals, participant.GetPeerId())
	}

	// Add desired participants missing or changed in the current config.
	for peerID, accountID := range desired {
		role := sobject.SOParticipantRole_SOParticipantRole_WRITER
		if accountID == localAccountID {
			role = sobject.SOParticipantRole_SOParticipantRole_OWNER
		}
		participant := currentByPeer[peerID]
		if participant != nil &&
			participant.GetEntityId() == accountID &&
			participant.GetRole() == role &&
			participant.GetUsername() == usernames[accountID] {
			continue
		}
		plan.additions = append(plan.additions, friendDmParticipant{
			peerID:    peerID,
			accountID: accountID,
			username:  usernames[accountID],
			role:      role,
		})
	}

	// Return the plan with deterministic ordering.
	slices.Sort(plan.removals)
	slices.SortFunc(plan.additions, func(a, b friendDmParticipant) int {
		return strings.Compare(a.peerID, b.peerID)
	})
	return plan, nil
}

// reconcileFriendDmParticipants brings the friend DM's participants to the
// bootstrap's accounts: it removes stale participants in one owner revocation,
// then adds each missing one with its role and account.
func (s *SharedObject) reconcileFriendDmParticipants(
	ctx context.Context,
	accounts []*api.FriendDmAccount,
	localPeerID string,
) error {
	// Read the verified config and build the participant plan.
	state, err := s.host.getHostState(ctx)
	if err != nil {
		return err
	}
	if state.GetConfig().SizeVT() == 0 {
		return errors.New("friend dm config is missing")
	}
	plan, err := buildFriendDmParticipantPlan(
		state.GetConfig().GetParticipants(),
		accounts,
		localPeerID,
	)
	if err != nil {
		return err
	}

	// Parse public keys for the participants being added.
	parsedPubs := make(map[string]crypto.PubKey, len(plan.additions))
	for _, participant := range plan.additions {
		_, targetPub, err := peer.ParsePeerIDWithPubKey(participant.peerID)
		if err != nil {
			return errors.Wrapf(err, "parse friend dm peer %s", participant.peerID)
		}
		parsedPubs[participant.peerID] = targetPub
	}

	// Remove stale participants in one change with an owner revocation.
	if len(plan.removals) != 0 {
		if _, err := s.RemoveParticipantsWithRevocation(
			ctx,
			plan.removals,
			&sobject.SORevocationInfo{
				Reason: sobject.SORevocationReason_SO_REVOCATION_REASON_OWNER_REMOVED,
			},
		); err != nil {
			return errors.Wrapf(err, "remove stale participants %v", plan.removals)
		}
	}

	// Add each planned participant with its role and account.
	for _, participant := range plan.additions {
		if _, _, _, err := s.AddParticipant(
			ctx,
			participant.peerID,
			parsedPubs[participant.peerID],
			participant.role,
			participant.accountID,
			participant.username,
		); err != nil {
			return errors.Wrapf(err, "add friend dm participant %s", participant.peerID)
		}
	}
	return nil
}

// ensureFriendDmChannel creates the direct message channel when the Space
// World lacks it, and waits for the World to project the channel. The
// creating operation is signed as localPeerID.
func ensureFriendDmChannel(
	ctx context.Context,
	b bus.Bus,
	ref *sobject.SharedObjectRef,
	localPeerID peer.ID,
) error {
	// Mount the Space body to read its World.
	mounted, bodyRef, err := space.ExMountSpaceSoBody(ctx, b, ref, false, nil)
	if err != nil {
		return err
	}
	defer bodyRef.Release()

	// Skip creation when the channel exists.
	eng := mounted.GetSharedObjectBody().GetWorldEngine()
	ws := world.NewEngineWorldState(eng, false)
	found, err := ws.HasObject(ctx, FriendDmChannelObjectKey)
	if err != nil {
		return errors.Wrap(err, "check friend dm channel")
	}
	if found {
		return nil
	}

	// Create it. The engine returns once replay places the operation, and
	// replay takes the sender from the verified signer.
	op := &spacewave_chat.CreateChatChannelOp{
		ObjectKey: FriendDmChannelObjectKey,
		Name:      "Direct Messages",
		Timestamp: timestamppb.Now(),
	}
	_, _, createErr := world.NewEngineWorldState(eng, true).ApplyWorldOp(ctx, op, localPeerID)
	if createErr == nil || !errors.Is(createErr, sobject.ErrRejectedOp) {
		return errors.Wrap(createErr, "create friend dm channel")
	}

	// A rejection is fine when another device created the channel first.
	found, err = ws.HasObject(ctx, FriendDmChannelObjectKey)
	if err != nil {
		return errors.Wrap(err, "recheck friend dm channel after rejection")
	}
	if !found {
		return errors.Wrap(createErr, "create friend dm channel")
	}
	return nil
}
