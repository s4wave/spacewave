package provider_spacewave

import (
	"bytes"
	"context"
	"crypto/sha256"
	"slices"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailbox"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// mailboxAccount is what deciding mailboxes needs of the account.
type mailboxAccount interface {
	sobject.SharedObjectProvider
	// GetProviderID returns the ID of the account's provider.
	GetProviderID() string
	// GetAccountID returns the account's ID.
	GetAccountID() string
	// GetSessionClient returns the client that signs for the account.
	GetSessionClient() (*SessionClient, error)
	// EnsureSharedObjectListLoaded waits until the object list is loaded.
	EnsureSharedObjectListLoaded(ctx context.Context) error
	// canMutateCloudObjects reports whether the account may change cloud
	// objects.
	canMutateCloudObjects() bool
}

// mailboxSpace is what admitting a redeemer needs of the Space.
type mailboxSpace interface {
	sobject.InviteHost
	// AddParticipantWithBundle adds a participant and returns its grant, or nil
	// when it already held the role.
	AddParticipantWithBundle(
		ctx context.Context,
		peerID string,
		pub crypto.PubKey,
		bundle *peer.PeerKeyBundle,
		role sobject.SOParticipantRole,
		entityID, username string,
	) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error)
}

// mailboxOwner decides the mailboxes of the Spaces its account owns.
type mailboxOwner struct {
	// a is the account.
	a mailboxAccount
}

// CanDecide reports whether the account may change cloud objects.
func (o mailboxOwner) CanDecide() bool {
	return o.a.canMutateCloudObjects()
}

// FetchPending reads the pending entries of a Space's mailbox, or none when the
// cloud refuses the account that mailbox.
func (o mailboxOwner) FetchPending(ctx context.Context, soID string) ([]*api.MailboxEntry, error) {
	// Resolve the client to sign with.
	cli, err := o.a.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Read the mailbox.
	resp, err := cli.GetMailboxEntries(ctx, soID)
	if err != nil && !isMailboxAccessDeniedCloudError(err) {
		return nil, err
	}
	return resp.GetEntries(), nil
}

// Settle records the decision of an entry in the cloud.
func (o mailboxOwner) Settle(ctx context.Context, soID string, entryID int64, accept bool) error {
	cli, err := o.a.GetSessionClient()
	if err != nil {
		return err
	}
	_, err = cli.ProcessMailboxEntry(ctx, soID, &api.ProcessMailboxEntryRequest{Id: entryID, Accept: accept})
	return err
}

// Admit adds the redeemer of a valid entry to the Space.
func (o mailboxOwner) Admit(ctx context.Context, soID string, entry *api.MailboxEntry, conditional bool) (bool, error) {
	// Mount the shared object for accepted-entry validation.
	mounted, rel, err := o.mountSpace(ctx, soID)
	if err != nil {
		return false, err
	}
	defer rel()

	// Resolve the owner account for targeted invitations.
	ownerAccountID := ""
	if entry.GetTargetedEnvelope().SizeVT() != 0 {
		// Ask the cloud, which knows the account the session belongs to.
		cli, err := o.a.GetSessionClient()
		if err != nil {
			return false, err
		}
		account, err := cli.GetAccountInfo(ctx)
		if err != nil {
			return false, errors.Wrap(err, "get owner account info")
		}
		ownerAccountID = account.GetAccountId()
	}

	// Validate the invitation and responder proof.
	redemption, err := validateMailboxEntryForAccept(ctx, mounted.GetSOHost(), soID, entry, ownerAccountID)
	if err != nil {
		return false, err
	}
	invite, responderPeerID := redemption.invite, redemption.peerID

	// Admit, queue or refuse the redeemer under the invite's conditions.
	if conditional && !redemption.enrolled {
		held, err := o.heldSpaceConfigs(ctx, invite)
		if err != nil {
			return false, err
		}
		switch sobject.RedeemInvite(invite, responderPeerID.String(), held) {
		case sobject.InviteRedemptionRefuse:
			return false, &mailbox.InvalidEntryError{Err: errors.New("invite does not admit this peer")}
		case sobject.InviteRedemptionQueue:
			return false, nil
		}
	}

	// Add the responder participant. A new grant consumes an invite use.
	grant, _, _, err := mounted.AddParticipantWithBundle(
		ctx,
		responderPeerID.String(),
		redemption.pubKey,
		redemption.bundle,
		invite.GetRole(),
		entry.GetAccountId(),
		entry.GetEntityId(),
	)
	if err != nil {
		return false, err
	}
	if grant != nil {
		if err := mounted.IncrementInviteUses(ctx, mounted.GetPrivKey(), invite.GetInviteId()); err != nil {
			return false, errors.Wrap(err, "increment invite uses")
		}
	}
	return true, nil
}

// heldSpaceConfigs reads this account's configuration of each Space a
// participant_of invite lists, skipping Spaces the account does not list.
func (o mailboxOwner) heldSpaceConfigs(ctx context.Context, invite *sobject.SOInvite) (map[string]*sobject.SharedObjectConfig, error) {
	// Without named Spaces there is nothing to read.
	ids := invite.GetParticipantOf().GetSharedObjectIds()
	if len(ids) == 0 {
		return nil, nil
	}

	// Load the account's list.
	if err := o.a.EnsureSharedObjectListLoaded(ctx); err != nil {
		return nil, err
	}
	list, rel, err := o.a.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Read each named Space it holds from the account's own copy.
	named := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		named[id] = struct{}{}
	}
	held := make(map[string]*sobject.SharedObjectConfig, len(ids))
	for _, listed := range list.GetValue().GetSharedObjects() {
		id := listed.GetRef().GetProviderResourceRef().GetId()
		if _, ok := named[id]; !ok {
			continue
		}
		config, err := o.readSpaceConfig(ctx, id)
		if err != nil {
			return nil, errors.Wrapf(err, "read held space %s", id)
		}
		held[id] = config
	}
	return held, nil
}

// readSpaceConfig reads the current configuration of a Space this account holds.
func (o mailboxOwner) readSpaceConfig(ctx context.Context, soID string) (*sobject.SharedObjectConfig, error) {
	// Mount the Space.
	mounted, rel, err := o.mountSpace(ctx, soID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Read its current configuration from the host state.
	state, err := mounted.GetSOHost().GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	return state.GetConfig(), nil
}

// mountSpace mounts a Space of the account.
func (o mailboxOwner) mountSpace(ctx context.Context, soID string) (mailboxSpace, func(), error) {
	// Mount the shared object.
	ref := sobject.NewSharedObjectRef(o.a.GetProviderID(), o.a.GetAccountID(), soID, SobjectBlockStoreID(soID))
	so, rel, err := o.a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "mount shared object")
	}

	// Require one that can admit participants.
	mounted, ok := so.(mailboxSpace)
	if !ok {
		rel()
		return nil, nil, errors.New("unexpected shared object type")
	}
	return mounted, rel, nil
}

// mailboxRedemption is a mailbox entry that validated against the Space.
type mailboxRedemption struct {
	// invite is the invite the entry redeems.
	invite *sobject.SOInvite
	// peerID is the responder's peer ID.
	peerID peer.ID
	// pubKey is the responder's public key.
	pubKey crypto.PubKey
	// bundle is the responder's verified PQ PeerKeyBundle, or nil for legacy peers.
	bundle *peer.PeerKeyBundle
	// enrolled is set when the responder already holds the invite's role, so
	// the invite's own checks and conditions do not apply.
	enrolled bool
}

// validateMailboxEntryForAccept checks a mailbox entry against the Space state
// host holds and returns the redemption it describes. An entry that can never
// be accepted returns an mailbox.InvalidEntryError.
func validateMailboxEntryForAccept(
	ctx context.Context,
	host *sobject.SOHost,
	soID string,
	entry *api.MailboxEntry,
	ownerAccountID string,
) (*mailboxRedemption, error) {
	// Check the entry against its signed join response.
	if entry == nil {
		return nil, errors.New("mailbox entry is required")
	}
	if entry.GetAccountId() == "" {
		return nil, &mailbox.InvalidEntryError{Err: errors.New("mailbox entry account_id is required")}
	}
	joinResp := entry.GetJoinResponse()
	responderPeerID, responderPub, err := sobject_invite.ValidateJoinResponse(joinResp)
	if err != nil {
		return nil, &mailbox.InvalidEntryError{Err: err}
	}
	if responderPeerID.String() != entry.GetPeerId() {
		return nil, &mailbox.InvalidEntryError{Err: errors.New("mailbox entry peer_id does not match join response")}
	}
	if joinResp.GetInviteId() != entry.GetInviteId() {
		return nil, &mailbox.InvalidEntryError{Err: errors.New("mailbox entry invite_id does not match join response")}
	}

	// Find the redeemed invite in the current state.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get current shared object state")
	}
	invite := sobject.FindInvite(state, entry.GetInviteId())
	if invite == nil {
		return nil, &mailbox.InvalidEntryError{Err: errors.New("invite not found")}
	}

	// A responder the Space already enrolled at the invite's role is accepted
	// however the invite changed since, because the repeat changes nothing.
	var responderBundle *peer.PeerKeyBundle
	if b := joinResp.GetSignature().GetKeyBundle(); b.SizeVT() != 0 {
		responderBundle = b.CloneVT()
	}
	redemption := &mailboxRedemption{invite: invite, peerID: responderPeerID, pubKey: responderPub, bundle: responderBundle}
	if sobject.InviteEnrolled(state.GetConfig(), invite, responderPeerID.String()) {
		redemption.enrolled = true
		return redemption, nil
	}

	// Check that the invite still admits this responder.
	if err := sobject.ValidateInviteRedeemable(invite, responderPeerID.String()); err != nil {
		return nil, &mailbox.InvalidEntryError{Err: err}
	}
	if err := validateTargetedMailboxProof(entry, invite, state, soID, ownerAccountID); err != nil {
		return nil, &mailbox.InvalidEntryError{Err: err}
	}
	return redemption, nil
}

// validateTargetedMailboxProof checks the owner-signed envelope that proves an
// account-targeted invitation was issued to the entry's account.
func validateTargetedMailboxProof(
	entry *api.MailboxEntry,
	invite *sobject.SOInvite,
	state *sobject.SOState,
	soID string,
	ownerAccountID string,
) error {
	// An untargeted invite needs no envelope.
	envelope := entry.GetTargetedEnvelope()
	if envelope == nil {
		if invite.GetTargetAccountId() != "" {
			return errors.New("targeted invitation proof is required")
		}
		return nil
	}
	if ownerAccountID == "" {
		return errors.New("owner account id is required for targeted mailbox proof")
	}

	// Check the envelope's signature, scope and expiry.
	if err := VerifyTargetedInvitationEnvelope(envelope); err != nil {
		return err
	}
	if envelope.GetSchemaVersion() != 1 {
		return errors.New("unsupported targeted invitation envelope version")
	}
	if envelope.GetPurpose() != api.TargetedInvitePurpose_TARGETED_INVITE_PURPOSE_SPACE {
		return errors.New("targeted invitation purpose is not space")
	}
	if envelope.GetExpiresAt() > 0 && envelope.GetExpiresAt() <= time.Now().UnixMilli() {
		return errors.New("targeted invitation is expired")
	}

	// Check that a current owner addressed this Space to the entry's account.
	if envelope.GetActorAccountId() != ownerAccountID {
		return errors.New("targeted invitation actor is not the owner account")
	}
	if envelope.GetContextId() == "" || envelope.GetContextId() != soID {
		return errors.New("targeted invitation context mismatch")
	}
	if envelope.GetTargetAccountId() != entry.GetAccountId() {
		return errors.New("targeted invitation target account mismatch")
	}
	if invite.GetTargetAccountId() != "" &&
		envelope.GetTargetAccountId() != invite.GetTargetAccountId() {
		return errors.New("targeted invitation invite account mismatch")
	}
	if !isCurrentTargetedInviteSigner(state.GetConfig(), envelope.GetSignerPeerId()) {
		return errors.New("targeted invitation signer is not a current owner")
	}

	// Check that the payload is the redeemed invite, signed by the envelope signer.
	inviteMsg := &sobject.SOInviteMessage{}
	if err := inviteMsg.UnmarshalVT(envelope.GetPayload()); err != nil {
		return errors.Wrap(err, "unmarshal targeted space invite payload")
	}
	if inviteMsg.GetInviteId() != entry.GetInviteId() || inviteMsg.GetInviteId() != invite.GetInviteId() {
		return errors.New("targeted invitation payload invite mismatch")
	}
	if inviteMsg.GetSharedObjectId() != envelope.GetContextId() {
		return errors.New("targeted invitation payload context mismatch")
	}
	if inviteMsg.GetOwnerPeerId() != envelope.GetSignerPeerId() {
		return errors.New("targeted invitation payload signer mismatch")
	}
	if inviteMsg.GetRole() != invite.GetRole() {
		return errors.New("targeted invitation payload role mismatch")
	}
	tokenHash := sha256.Sum256(inviteMsg.GetToken())
	if !bytes.Equal(tokenHash[:], invite.GetTokenHash()) {
		return errors.New("targeted invitation payload token mismatch")
	}

	// Check the envelope's role against the invite.
	role, err := targetedMailboxEnvelopeRole(envelope.GetRole())
	if err != nil {
		return err
	}
	if role != invite.GetRole() {
		return errors.New("targeted invitation role mismatch")
	}

	return validateTargetedMailboxInviteMessageSignature(inviteMsg)
}

// targetedMailboxEnvelopeRole maps an envelope role name to a participant role.
func targetedMailboxEnvelopeRole(role string) (sobject.SOParticipantRole, error) {
	switch role {
	case "", "reader":
		return sobject.SOParticipantRole_SOParticipantRole_READER, nil
	case "writer":
		return sobject.SOParticipantRole_SOParticipantRole_WRITER, nil
	default:
		return sobject.SOParticipantRole_SOParticipantRole_UNKNOWN, errors.New("unsupported targeted invitation role")
	}
}

// isCurrentTargetedInviteSigner reports whether peerID is a current owner.
func isCurrentTargetedInviteSigner(cfg *sobject.SharedObjectConfig, peerID string) bool {
	return slices.ContainsFunc(cfg.GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
		return p.GetPeerId() == peerID && sobject.IsOwner(p.GetRole())
	})
}

// validateTargetedMailboxInviteMessageSignature verifies the invite message's
// signature by the owner peer the message references.
func validateTargetedMailboxInviteMessageSignature(inviteMsg *sobject.SOInviteMessage) error {
	// Read the signature and the signer's public key.
	if inviteMsg == nil {
		return errors.New("targeted invitation payload is required")
	}
	sig := inviteMsg.GetSignature()
	if sig == nil {
		return errors.New("targeted invitation payload signature is required")
	}
	ownerPeerID, err := peer.IDB58Decode(inviteMsg.GetOwnerPeerId())
	if err != nil {
		return errors.Wrap(err, "parse targeted invitation owner peer ID")
	}
	ownerPub, err := peer.ResolveSignatureSignerKey(sig, ownerPeerID, nil)
	if err != nil {
		return errors.Wrap(err, "resolve targeted invitation owner public key")
	}

	// Verify the signature over the unsigned message.
	body := inviteMsg.CloneVT()
	body.Signature = nil
	data, err := body.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal targeted invitation payload")
	}
	valid, err := sig.VerifyWithPublic("sobject invite", ownerPub, data)
	if err != nil {
		return errors.Wrap(err, "verify targeted invitation payload signature")
	}
	if !valid {
		return errors.New("targeted invitation payload signature is invalid")
	}

	return nil
}

// isMailboxAccessDeniedCloudError reports whether the cloud refused the caller
// owner-side mailbox access for its lifecycle or role.
func isMailboxAccessDeniedCloudError(err error) bool {
	// Only a refusal carries one of the codes.
	var ce *cloudError
	if !errors.As(err, &ce) || ce.StatusCode != 403 {
		return false
	}
	switch ce.Code {
	case "account_read_only", "insufficient_role", "rbac_denied", "subscription_required":
		return true
	default:
		return false
	}
}

// _ is a type assertion
var _ mailbox.Owner = mailboxOwner{}
