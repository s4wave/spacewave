package resource_session

import (
	"context"
	"time"

	"github.com/pkg/errors"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailbox"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// cloudJoinFastPathTimeout bounds how long a join waits for the owner's device
// to admit it before reporting that the owner has to approve.
const cloudJoinFastPathTimeout = time.Second

// acceptedCloudInviteAccount refreshes discovery after accepting cloud admission.
type acceptedCloudInviteAccount interface {
	// RefreshSharedObjectList reloads the account's currently discoverable shared objects.
	RefreshSharedObjectList(context.Context) error
}

// cloudJoinRequest returns the mailbox request peerID makes with an invite.
func cloudJoinRequest(inviteMsg *sobject.SOInviteMessage, peerID peer.ID) mailbox.Request {
	return mailbox.Request{
		SpaceID:  inviteMsg.GetSharedObjectId(),
		InviteID: inviteMsg.GetInviteId(),
		PeerID:   peerID.String(),
	}
}

// joinCloudSpace asks to join a cloud Space through its mailbox and waits
// briefly for the owner's decision.
func joinCloudSpace(
	ctx context.Context,
	acc *provider_spacewave.ProviderAccount,
	requests *mailbox.Mailbox,
	sessionKey crypto.PrivKey,
	request mailbox.Request,
	req *s4wave_session.JoinSpaceViaInviteRequest,
) (*s4wave_session.JoinSpaceViaInviteResponse, error) {
	// Build the cloud join response and decode any targeted invitation.
	// The cloud proves the account from the session, so it claims none.
	joinResp, err := sobject_invite.BuildJoinResponse(request.InviteID, "", sessionKey)
	if err != nil {
		return nil, errors.Wrap(err, "build cloud join response")
	}
	var targetedEnvelope *api.TargetedInvitationEnvelope
	if data := req.GetTargetedInvitationEnvelope(); len(data) > 0 {
		targetedEnvelope = &api.TargetedInvitationEnvelope{}
		if err := targetedEnvelope.UnmarshalVT(data); err != nil {
			return nil, errors.Wrap(err, "unmarshal targeted invitation envelope")
		}
	}

	// Submit the request, recording it first so a decision that arrives before
	// the reply is not overwritten by an earlier attempt's status.
	cli, err := acc.GetSessionClient()
	if err != nil {
		return nil, err
	}
	requests.SetRequestStatus(request, "pending")
	submitResp, err := cli.SubmitMailboxEntry(ctx, request.SpaceID, &api.SubmitMailboxEntryRequest{
		InviteId:         request.InviteID,
		Token:            req.GetInviteMessage().GetToken(),
		JoinResponse:     joinResp,
		TargetedEnvelope: targetedEnvelope,
	})
	if err != nil {
		return nil, err
	}

	// Wait for the owner's device unless the reply already carries a decision.
	status := submitResp.GetStatus()
	requests.SetRequestStatus(request, status)
	if status != "accepted" {
		waitCtx, waitCancel := context.WithTimeout(ctx, cloudJoinFastPathTimeout)
		defer waitCancel()
		status, err = requests.WaitDecision(waitCtx, request)
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
	}

	// Report the decision, or that the owner has to approve.
	switch status {
	case "accepted":
		return acceptedCloudInviteJoinResponse(ctx, acc, request.SpaceID)
	case "rejected":
		return &s4wave_session.JoinSpaceViaInviteResponse{
			SharedObjectId: request.SpaceID,
			Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_REJECTED,
		}, nil
	default:
		return &s4wave_session.JoinSpaceViaInviteResponse{
			SharedObjectId: request.SpaceID,
			Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_PENDING_OWNER_APPROVAL,
		}, nil
	}
}

// withdrawCloudJoin withdraws a request from a cloud Space's mailbox.
func withdrawCloudJoin(
	ctx context.Context,
	acc *provider_spacewave.ProviderAccount,
	requests *mailbox.Mailbox,
	request mailbox.Request,
) error {
	// Withdraw the request in the cloud.
	cli, err := acc.GetSessionClient()
	if err != nil {
		return err
	}
	if _, err := cli.WithdrawMailboxEntries(ctx, request.SpaceID); err != nil {
		return err
	}

	// End any wait for its decision.
	requests.SetRequestStatus(request, "withdrawn")
	return nil
}

// acceptedCloudInviteJoinResponse refreshes discovery and reports the join.
func acceptedCloudInviteJoinResponse(
	ctx context.Context,
	acc acceptedCloudInviteAccount,
	soID string,
) (*s4wave_session.JoinSpaceViaInviteResponse, error) {
	if err := acc.RefreshSharedObjectList(ctx); err != nil {
		return nil, errors.Wrap(err, "refresh shared object list after accepted invite")
	}
	return &s4wave_session.JoinSpaceViaInviteResponse{
		SharedObjectId: soID,
		Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_ACCEPTED,
	}, nil
}
