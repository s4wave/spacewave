package provider_local

import (
	"context"
	"os"
	"slices"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// readJoinRequests loads the pending join requests of a shared object.
func readJoinRequests(ctx context.Context, objStore object.ObjectStore, sharedObjectID string) (*sobject.SOJoinRequestList, error) {
	key := SobjectObjectStoreJoinRequestsKey(sharedObjectID)
	list := &sobject.SOJoinRequestList{}
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, false)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			data, found, err := tx.Get(ctx, key)
			if err != nil || !found {
				return err
			}
			return list.UnmarshalVT(data)
		},
	)
	return list, err
}

// MaxJoinRequests bounds the join requests that wait for approval on one
// SharedObject. Anyone with an invite token can mint new peer keys, so a cap
// prevents unbounded growth of the persisted pending queue.
const MaxJoinRequests = 256

// ErrTooManyJoinRequests is returned when a new peer tries to queue a join
// request while MaxJoinRequests other peers are already waiting for approval.
var ErrTooManyJoinRequests = errors.New("too many join requests wait for approval")

// GetJoinRequestsCtr returns the pending join requests, at most one per peer.
func (s *SharedObject) GetJoinRequestsCtr() ccontainer.Watchable[*sobject.SOJoinRequestList] {
	return s.joinRequests
}

// QueueJoinRequest holds a redemption, signed by the requester and its storage
// peer, as a pending join request. A later request by the same peer replaces
// the earlier one. A repeat of the held request, as a pending Device sends
// while it waits, keeps the held request and its age without a write. At most
// MaxJoinRequests distinct peers may wait at once.
func (s *SharedObject) QueueJoinRequest(ctx context.Context, joinResp, storageJoinResp *sobject.SOJoinResponse) error {
	// Require a non-empty requester peer ID.
	peerID := joinResp.GetResponderPeerId()
	if peerID == "" {
		return errors.New("join request responder peer id is required")
	}

	// Skip the write when the peer repeats the request already held.
	for _, req := range s.joinRequests.GetValue().GetRequests() {
		if req.GetJoinResponse().GetResponderPeerId() != peerID {
			continue
		}
		if req.GetJoinResponse().EqualVT(joinResp) && req.GetStorageJoinResponse().EqualVT(storageJoinResp) {
			return nil
		}
		break
	}

	// Replace any earlier request by the peer, enforcing MaxJoinRequests for new peers.
	return s.updateJoinRequests(ctx, func(requests []*sobject.SOJoinRequest) ([]*sobject.SOJoinRequest, error) {
		requests = slices.DeleteFunc(requests, func(req *sobject.SOJoinRequest) bool {
			return req.GetJoinResponse().GetResponderPeerId() == peerID
		})
		if len(requests) >= MaxJoinRequests {
			return nil, ErrTooManyJoinRequests
		}
		return append(requests, &sobject.SOJoinRequest{
			JoinResponse:        joinResp.CloneVT(),
			CreatedAt:           timestamppb.Now(),
			StorageJoinResponse: storageJoinResp.CloneVT(),
		}), nil
	})
}

// removeJoinRequest removes the pending request of peerID.
func (s *SharedObject) removeJoinRequest(ctx context.Context, peerID string) error {
	return s.updateJoinRequests(ctx, func(requests []*sobject.SOJoinRequest) ([]*sobject.SOJoinRequest, error) {
		next := slices.DeleteFunc(requests, func(req *sobject.SOJoinRequest) bool {
			return req.GetJoinResponse().GetResponderPeerId() == peerID
		})
		if len(next) == len(requests) {
			return nil, errors.New("no pending join request from peer")
		}
		return next, nil
	})
}

// WithdrawJoinRequest removes the pending request of peerID, if any.
func (s *SharedObject) WithdrawJoinRequest(ctx context.Context, peerID string) error {
	// Skip the write when peerID has no pending request.
	matchesPeer := func(req *sobject.SOJoinRequest) bool {
		return req.GetJoinResponse().GetResponderPeerId() == peerID
	}
	if !slices.ContainsFunc(s.joinRequests.GetValue().GetRequests(), matchesPeer) {
		return nil
	}
	return s.updateJoinRequests(ctx, func(requests []*sobject.SOJoinRequest) ([]*sobject.SOJoinRequest, error) {
		return slices.DeleteFunc(requests, matchesPeer), nil
	})
}

// dropInviteJoinRequests removes the pending requests that redeemed inviteID.
func (s *SharedObject) dropInviteJoinRequests(ctx context.Context, inviteID string) error {
	// Skip the write when no request references the invite.
	redeemed := func(req *sobject.SOJoinRequest) bool {
		return req.GetJoinResponse().GetInviteId() == inviteID
	}
	if !slices.ContainsFunc(s.joinRequests.GetValue().GetRequests(), redeemed) {
		return nil
	}
	return s.updateJoinRequests(ctx, func(requests []*sobject.SOJoinRequest) ([]*sobject.SOJoinRequest, error) {
		return slices.DeleteFunc(requests, redeemed), nil
	})
}

// updateJoinRequests persists an edit of the pending requests, then publishes it.
func (s *SharedObject) updateJoinRequests(
	ctx context.Context,
	edit func([]*sobject.SOJoinRequest) ([]*sobject.SOJoinRequest, error),
) error {
	// Serialize edits so each starts from the last published list.
	rel, err := s.joinRequestsMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer rel()

	// Apply the edit to a copy of the current list.
	requests, err := edit(s.joinRequests.GetValue().CloneVT().GetRequests())
	if err != nil {
		return err
	}
	next := &sobject.SOJoinRequestList{Requests: requests}

	// Write the list to the object store before publishing it.
	data, err := next.MarshalVT()
	if err != nil {
		return err
	}
	key := SobjectObjectStoreJoinRequestsKey(s.GetSharedObjectID())
	err = kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return s.objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, key, data)
		},
	)
	if err != nil {
		return err
	}
	s.joinRequests.SetValue(next)
	return nil
}

// ResolveJoinRequest grants or refuses the pending join request of peerID to
// the Space sharedObjectID, then removes the request. A grant admits the
// requester and its storage peer at the role of the invite it redeemed.
//
// A grant is the owner's decision under a usable invite. An invite revoked or
// used up since the request causes the request to be refused. The admitted
// requester redeems the invite again to receive its grant.
func (a *ProviderAccount) ResolveJoinRequest(ctx context.Context, sharedObjectID, peerID string, grant bool) error {
	// Mount the Space and find the peer's request.
	so, relSO, err := a.mountListedSharedObject(ctx, sharedObjectID)
	if err != nil {
		return err
	}
	if so == nil {
		return errors.New("shared object is not held")
	}
	defer relSO()
	idx := slices.IndexFunc(so.joinRequests.GetValue().GetRequests(), func(req *sobject.SOJoinRequest) bool {
		return req.GetJoinResponse().GetResponderPeerId() == peerID
	})
	if idx < 0 {
		return errors.New("no pending join request from peer")
	}
	request := so.joinRequests.GetValue().GetRequests()[idx]
	if !grant {
		return so.removeJoinRequest(ctx, peerID)
	}

	// Verify the queued redemption and the invite the redemption
	// references.
	redeemer, err := sobject_invite.ValidateRedeemer(request.GetJoinResponse(), request.GetStorageJoinResponse())
	if err != nil {
		return errors.Wrap(err, "validate join request")
	}
	state, err := so.soHost.GetHostState(ctx)
	if err != nil {
		return err
	}
	invite := sobject.FindInvite(state, request.GetJoinResponse().GetInviteId())
	if invite == nil {
		return errors.New("redeemed invite no longer exists")
	}
	if err := sobject.ValidateInviteRedeemable(invite, peerID); err != nil {
		return errors.Wrap(err, "invite not usable")
	}

	// Admit the requester and its storage peer, then drop the request.
	result, err := a.inviteLookupResult(ctx, so, invite)
	if err != nil {
		return err
	}
	if _, _, _, err := sobject_invite.Admit(ctx, a.enrollInvitee, result, redeemer); err != nil {
		return err
	}
	return so.removeJoinRequest(ctx, peerID)
}

// inviteLookupResult returns the owner authority over invite on so: the
// Space's host and the volume key that signs its config changes.
func (a *ProviderAccount) inviteLookupResult(ctx context.Context, so *SharedObject, invite *sobject.SOInvite) (*sobject_invite.InviteLookupResult, error) {
	// The volume key owns every Space the account hosts.
	volPeer, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return nil, err
	}
	volPriv, err := volPeer.GetPrivKey(ctx)
	if err != nil {
		return nil, err
	}
	return &sobject_invite.InviteLookupResult{
		Host:           so.soHost,
		InviteMutator:  so,
		Invite:         invite,
		SharedObjectID: so.GetSharedObjectID(),
		OwnerPrivKey:   volPriv,
		Meta:           a.listedSharedObjectEntry(so.GetSharedObjectID()).GetMeta().CloneVT(),
	}, nil
}

// AccountClaimsEnv names the switch that turns off recording the account an
// invitee claims. Set to "off", an owner admits invitees with no claim, as
// before claims were recorded: their rows show no account, and the account
// form of a successor resolves nothing for them. Claims already recorded
// stay.
const AccountClaimsEnv = "SPACEWAVE_MEMBER_ACCOUNT_CLAIMS"

// accountClaimsOff selects AccountClaimsEnv's old behavior. It is read once,
// here, at startup.
var accountClaimsOff = os.Getenv(AccountClaimsEnv) == "off"

// enrollInvitee adds an invitee to the Space of result at the invite's role
// under the owner key, and keeps the invitee connected. Local participants
// have no entity, since no key backs a local account ID. The invitee's claim
// to one is recorded as the member's account instead, unless the owner's own
// account or another storage peer already holds it.
//
// Invariant: a claim names a member and grants nothing. It never sets
// entity_id, which self-enrollment and group votes trust.
func (a *ProviderAccount) enrollInvitee(
	ctx context.Context,
	result *sobject_invite.InviteLookupResult,
	inviteePeerID peer.ID,
	inviteePubKey crypto.PubKey,
	inviteeBundle *peer.PeerKeyBundle,
	claim *sobject.SOAccountClaim,
) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
	// Drop the claim when the switch is off. Refuse a claim to the owner's own
	// account, which the owner's rows do not record.
	if accountClaimsOff {
		claim = nil
	}
	if claim != nil && claim.GetAccountId() == a.GetAccountID() {
		return nil, 0, 0, errors.Wrap(sobject.ErrAccountClaimed, "invitee claims the owner's account")
	}

	// Add the invitee under the owner key.
	grant, outcome, held, err := a.addInvitee(ctx, result, inviteePeerID, inviteePubKey, inviteeBundle, claim)
	if err != nil {
		return nil, 0, 0, err
	}

	// Keep the invitee connected once enrolled, whether or not the invite
	// targeted it: the invitee's own dial does not hold the link open. The
	// storage peer enrolls here too and waits in signaling until it dials.
	a.peerSync.EndEnrolling(inviteePeerID)
	if err := a.RetainP2PPeer(ctx, inviteePeerID); err != nil {
		return nil, 0, 0, errors.Wrap(err, "retain enrolled peer")
	}
	return grant, outcome, held, nil
}

// addInvitee adds an invitee to the Space of result under the owner key. A
// targeted invite may enroll an approved Device, whose storage peer it records
// in the account settings before the peer gains access.
//
// Invariant: revoking a Device revokes its invites first and holds replicaAuth
// throughout, so a redemption in flight is either complete when the revoke
// reads the participants, or refused here. DeviceRetirement.tla checks this.
func (a *ProviderAccount) addInvitee(
	ctx context.Context,
	result *sobject_invite.InviteLookupResult,
	inviteePeerID peer.ID,
	inviteePubKey crypto.PubKey,
	inviteeBundle *peer.PeerKeyBundle,
	claim *sobject.SOAccountClaim,
) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
	// Order a targeted redemption with the revoke of its Device.
	if target := result.Invite.GetTargetPeerId(); target != "" {
		// Refuse an invite revoked since the caller validated it.
		release, err := a.replicaAuth.Lock(ctx)
		if err != nil {
			return nil, 0, 0, err
		}
		defer release()
		state, err := result.Host.GetHostState(ctx)
		if err != nil {
			return nil, 0, 0, err
		}
		if sobject.FindInvite(state, result.Invite.GetInviteId()).GetRevoked() {
			return nil, 0, 0, errors.New("invite was revoked")
		}

		// Record the peer that joins for the target.
		if inviteePeerID.String() != target {
			if err := a.recordDeviceStoragePeer(ctx, target, inviteePeerID.String()); err != nil {
				return nil, 0, 0, errors.Wrap(err, "record Device storage peer")
			}
		}
	}

	// Add the invitee.
	ownerPeerID, err := peer.IDFromPrivateKey(result.OwnerPrivKey)
	if err != nil {
		return nil, 0, 0, err
	}
	return sobject.AddSOParticipantWithBundle(
		ctx,
		result.Host,
		result.SharedObjectID,
		result.OwnerPrivKey,
		ownerPeerID.String(),
		inviteePeerID.String(),
		inviteePubKey,
		inviteeBundle,
		result.Invite.GetRole(),
		"",
		"",
		claim,
	)
}

// _ is a type assertion.
var _ sobject.JoinRequestHost = (*SharedObject)(nil)
