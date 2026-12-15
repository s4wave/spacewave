// Package s4wave_session is the client contract for a mounted Session: one
// device's signed-in access to one provider account.
//
// SessionResourceService lists the Session's Spaces and SharedObjects, creates,
// renames, leaves and deletes Spaces, mounts a SharedObject as a child resource
// for the s4wave_sobject services, and watches SharedObject health, sync status
// and storage use. It controls the Session's lock (WatchLockState, SetLockMode,
// LockSession, UnlockSession) and runs device pairing (GeneratePairingCode
// through ConfirmPairing, the steps of core/pairing). LocalSessionResourceService
// adds what only a local-provider Session can do, such as managing entity
// keypairs, and SharedObjectSelfEnrollmentResourceService drives a Session's
// enrollment into SharedObjects it was invited to.
package s4wave_session

import (
	"context"

	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	"github.com/s4wave/spacewave/core/pairing"
	session "github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
)

// Session is a session resource that provides access to session functionality.
// The MountSession directive will remain active until this resource is released.
//
// This Go SDK implementation wraps SessionResourceService.
type Session struct {
	// client supplies the borrowed resource connection.
	client resource_client.ReferenceCreator
	// ref retains the mounted Session until Release.
	ref resource_client.ResourceRef
	// service invokes the mounted Session resource.
	service SRPCSessionResourceServiceClient
}

// NewSession creates a new Session resource wrapper.
func NewSession(client resource_client.ReferenceCreator, ref resource_client.ResourceRef) (*Session, error) {
	srpcClient, err := ref.GetClient()
	if err != nil {
		return nil, err
	}
	return &Session{
		client:  client,
		ref:     ref,
		service: NewSRPCSessionResourceServiceClient(srpcClient),
	}, nil
}

// Release releases the resource reference.
func (s *Session) Release() {
	s.ref.Release()
}

// GetSessionInfo returns information about this session.
func (s *Session) GetSessionInfo(ctx context.Context) (*GetSessionInfoResponse, error) {
	return s.service.GetSessionInfo(ctx, &GetSessionInfoRequest{})
}

// CreateSpace creates a new Space as a SharedObject within the Session.
func (s *Session) CreateSpace(ctx context.Context, req *CreateSpaceRequest) (*CreateSpaceResponse, error) {
	return s.service.CreateSpace(ctx, req)
}

// DeleteSpace deletes a space and its associated storage.
func (s *Session) DeleteSpace(ctx context.Context, sharedObjectID string) (*DeleteSpaceResponse, error) {
	return s.service.DeleteSpace(ctx, &DeleteSpaceRequest{SharedObjectId: sharedObjectID})
}

// LeaveSpace relinquishes native participation while retaining existing local
// data.
// When this account hosts the Space and others remain, successorPeerID
// selects the participant promoted to owner. An empty successorPeerID selects
// the default successor.
func (s *Session) LeaveSpace(ctx context.Context, sharedObjectID, successorPeerID string) (*LeaveSpaceResponse, error) {
	return s.service.LeaveSpace(ctx, &LeaveSpaceRequest{
		SharedObjectId:  sharedObjectID,
		SuccessorPeerId: successorPeerID,
	})
}

// ListSpaceParticipants lists the participant peers of the Space with their
// roles.
func (s *Session) ListSpaceParticipants(ctx context.Context, sharedObjectID string) ([]*sobject.SOParticipantConfig, error) {
	resp, err := s.service.ListSpaceParticipants(ctx, &ListSpaceParticipantsRequest{SpaceId: sharedObjectID})
	if err != nil {
		return nil, err
	}
	return resp.GetParticipants(), nil
}

// RemoveSpaceParticipants removes the participant peers from the Space in one
// configuration change.
func (s *Session) RemoveSpaceParticipants(ctx context.Context, sharedObjectID string, peerIDs []string) (*RemoveSpaceParticipantsResponse, error) {
	return s.service.RemoveSpaceParticipants(ctx, &RemoveSpaceParticipantsRequest{
		SpaceId: sharedObjectID,
		PeerIds: peerIDs,
	})
}

// CheckSpaceLegacyGrants reports how the session's grant in each key epoch of
// the Space opens, including whether it opens only through the blake3legacy
// fallback. It changes no key or membership; a Space not yet mounted is
// mounted to read its state.
func (s *Session) CheckSpaceLegacyGrants(ctx context.Context, sharedObjectID string) (*CheckSpaceLegacyGrantsResponse, error) {
	return s.service.CheckSpaceLegacyGrants(ctx, &CheckSpaceLegacyGrantsRequest{SpaceId: sharedObjectID})
}

// RotateSpaceKey issues the next key epoch of a Space the session owns, with a
// current grant for every reader of its unchanged participants.
func (s *Session) RotateSpaceKey(ctx context.Context, sharedObjectID string) (*RotateSpaceKeyResponse, error) {
	return s.service.RotateSpaceKey(ctx, &RotateSpaceKeyRequest{SpaceId: sharedObjectID})
}

// CutSpaceParticipants removes the participant peers from the Space in one
// configuration change, admitting each peer admitThrough lists only through
// the given nonce. With dryRun, CutSpaceParticipants reports the cuts without
// signing the removal.
func (s *Session) CutSpaceParticipants(
	ctx context.Context,
	sharedObjectID string,
	peerIDs []string,
	admitThrough map[string]uint64,
	dryRun bool,
) (*RemoveSpaceParticipantsResponse, error) {
	return s.service.RemoveSpaceParticipants(ctx, &RemoveSpaceParticipantsRequest{
		SpaceId:      sharedObjectID,
		PeerIds:      peerIDs,
		AdmitThrough: admitThrough,
		DryRun:       dryRun,
	})
}

// DeleteAccount deletes the provider account for a session index, removing its
// sessions and deleting the volume backing store.
func (s *Session) DeleteAccount(ctx context.Context, sessionIdx uint32) (*DeleteAccountResponse, error) {
	return s.service.DeleteAccount(ctx, &DeleteAccountRequest{SessionIdx: sessionIdx})
}

// RenameSpace updates a space display name.
func (s *Session) RenameSpace(ctx context.Context, sharedObjectID, displayName string) (*RenameSpaceResponse, error) {
	return s.service.RenameSpace(ctx, &RenameSpaceRequest{
		SharedObjectId: sharedObjectID,
		DisplayName:    displayName,
	})
}

// WatchResourcesList returns a stream of the full spaces list snapshots.
func (s *Session) WatchResourcesList(ctx context.Context) (SRPCSessionResourceService_WatchResourcesListClient, error) {
	return s.service.WatchResourcesList(ctx, &WatchResourcesListRequest{})
}

// WatchSharedObjectHealth returns a stream of SharedObject health by SharedObject ID.
func (s *Session) WatchSharedObjectHealth(ctx context.Context, sharedObjectID string) (SRPCSessionResourceService_WatchSharedObjectHealthClient, error) {
	return s.service.WatchSharedObjectHealth(ctx, &WatchSharedObjectHealthRequest{SharedObjectId: sharedObjectID})
}

// WatchSyncStatus returns a stream of session sync status snapshots.
func (s *Session) WatchSyncStatus(ctx context.Context) (SRPCSessionResourceService_WatchSyncStatusClient, error) {
	return s.service.WatchSyncStatus(ctx, &WatchSyncStatusRequest{})
}

// WatchStorageStats returns a stream of session storage usage snapshots.
func (s *Session) WatchStorageStats(ctx context.Context) (SRPCSessionResourceService_WatchStorageStatsClient, error) {
	return s.service.WatchStorageStats(ctx, &WatchStorageStatsRequest{})
}

// SetAccountPlugin adds a plugin to or removes it from the account plugin
// list, which every Space of the account loads.
func (s *Session) SetAccountPlugin(ctx context.Context, pluginID string, enabled bool) error {
	_, err := s.service.SetAccountPlugin(ctx, &SetAccountPluginRequest{PluginId: pluginID, Enabled: enabled})
	return err
}

// MountSharedObject mounts a shared object within the session by ID.
// Returns the response containing the resource ID and shared object metadata.
func (s *Session) MountSharedObject(ctx context.Context, sharedObjectID string) (*MountSharedObjectResponse, error) {
	response, err := s.service.MountSharedObject(ctx, &MountSharedObjectRequest{SharedObjectId: sharedObjectID})
	if err != nil {
		return nil, err
	}
	if health := response.GetHealth(); health.SizeVT() != 0 {
		return nil, sobject.NewSharedObjectHealthError(health, nil)
	}
	return response, nil
}

// WatchLockState returns a stream of the current lock state and updates on changes.
func (s *Session) WatchLockState(ctx context.Context) (SRPCSessionResourceService_WatchLockStateClient, error) {
	return s.service.WatchLockState(ctx, &WatchLockStateRequest{})
}

// SetLockMode changes the session lock mode.
func (s *Session) SetLockMode(ctx context.Context, mode session.SessionLockMode, pin []byte) error {
	_, err := s.service.SetLockMode(ctx, &SetLockModeRequest{Mode: mode, Pin: pin})
	return err
}

// SetDirectP2PEnabled updates the durable Session-local direct transport policy.
func (s *Session) SetDirectP2PEnabled(ctx context.Context, enabled bool) error {
	_, err := s.service.SetDirectP2PEnabled(ctx, &SetDirectP2PEnabledRequest{Enabled: enabled})
	return err
}

// SetBackgroundPlugin confirms or withdraws running a plugin of a Space in the
// background while this Session runs. A suspended confirmation stays saved
// while the plugin does not run in the background.
func (s *Session) SetBackgroundPlugin(ctx context.Context, spaceID, pluginID string, enabled, suspended bool) error {
	_, err := s.service.SetBackgroundPlugin(ctx, &SetBackgroundPluginRequest{
		SpaceId:   spaceID,
		PluginId:  pluginID,
		Enabled:   enabled,
		Suspended: suspended,
	})
	return err
}

// UnlockSession unlocks a PIN-locked session with the given PIN.
func (s *Session) UnlockSession(ctx context.Context, pin []byte) error {
	_, err := s.service.UnlockSession(ctx, &UnlockSessionRequest{Pin: pin})
	return err
}

// LockSession locks a running session, scrubbing the privkey and requiring PIN re-entry.
func (s *Session) LockSession(ctx context.Context) error {
	_, err := s.service.LockSession(ctx, &LockSessionRequest{})
	return err
}

// GetTransferInventory returns the list of spaces on a session for transfer planning.
func (s *Session) GetTransferInventory(ctx context.Context, sessionIdx uint32) (*GetTransferInventoryResponse, error) {
	return s.service.GetTransferInventory(ctx, &GetTransferInventoryRequest{SessionIndex: sessionIdx})
}

// StartTransfer starts a transfer operation between two sessions.
func (s *Session) StartTransfer(ctx context.Context, req *StartTransferRequest) error {
	_, err := s.service.StartTransfer(ctx, req)
	return err
}

// WatchTransferProgress streams transfer state updates for an active transfer.
func (s *Session) WatchTransferProgress(ctx context.Context) (SRPCSessionResourceService_WatchTransferProgressClient, error) {
	return s.service.WatchTransferProgress(ctx, &WatchTransferProgressRequest{})
}

// CancelTransfer stops an in-progress transfer.
func (s *Session) CancelTransfer(ctx context.Context) error {
	_, err := s.service.CancelTransfer(ctx, &CancelTransferRequest{})
	return err
}

// WatchPairingStatus streams pairing state changes during device linking.
func (s *Session) WatchPairingStatus(ctx context.Context) (SRPCSessionResourceService_WatchPairingStatusClient, error) {
	return s.service.WatchPairingStatus(ctx, &WatchPairingStatusRequest{})
}

// CreateLocalPairingOffer generates a WebRTC SDP offer for no-cloud pairing.
func (s *Session) CreateLocalPairingOffer(ctx context.Context) (*CreateLocalPairingOfferResponse, error) {
	return s.service.CreateLocalPairingOffer(ctx, &CreateLocalPairingOfferRequest{})
}

// AcceptLocalPairingOffer accepts a remote offer and returns an answer.
func (s *Session) AcceptLocalPairingOffer(ctx context.Context, offerPayload string, offerCurrent bool) (*AcceptLocalPairingOfferResponse, error) {
	return s.service.AcceptLocalPairingOffer(ctx, &AcceptLocalPairingOfferRequest{OfferPayload: offerPayload, OfferCurrentAccount: offerCurrent})
}

// AcceptLocalPairingAnswer accepts a remote answer to complete the connection.
func (s *Session) AcceptLocalPairingAnswer(ctx context.Context, answerPayload string) (*AcceptLocalPairingAnswerResponse, error) {
	return s.service.AcceptLocalPairingAnswer(ctx, &AcceptLocalPairingAnswerRequest{AnswerPayload: answerPayload})
}

// StartNearbyPairing starts an explicit user-gated Wi-Fi Aware pairing beacon.
func (s *Session) StartNearbyPairing(ctx context.Context, req *StartNearbyPairingRequest) (*StartNearbyPairingResponse, error) {
	if req == nil {
		req = &StartNearbyPairingRequest{}
	}
	return s.service.StartNearbyPairing(ctx, req)
}

// CancelNearbyPairing stops any active nearby pairing beacon or exchange.
func (s *Session) CancelNearbyPairing(ctx context.Context) error {
	_, err := s.service.CancelNearbyPairing(ctx, &CancelNearbyPairingRequest{})
	return err
}

// CreateSpaceInvite creates an invite for a space shared object.
func (s *Session) CreateSpaceInvite(ctx context.Context, req *CreateSpaceInviteRequest) (*CreateSpaceInviteResponse, error) {
	return s.service.CreateSpaceInvite(ctx, req)
}

// RevokeSpaceInvite revokes an invite on a space shared object.
func (s *Session) RevokeSpaceInvite(ctx context.Context, spaceID string, inviteID string) error {
	_, err := s.service.RevokeSpaceInvite(ctx, &RevokeSpaceInviteRequest{SpaceId: spaceID, InviteId: inviteID})
	return err
}

// JoinSpaceViaInvite joins a space using an out-of-band invite message.
func (s *Session) JoinSpaceViaInvite(ctx context.Context, req *JoinSpaceViaInviteRequest) (*JoinSpaceViaInviteResponse, error) {
	return s.service.JoinSpaceViaInvite(ctx, req)
}

// WithdrawSpaceJoinRequest withdraws this session's pending request to join
// through the invite. Withdrawing a request that no longer waits succeeds.
func (s *Session) WithdrawSpaceJoinRequest(ctx context.Context, inviteMessage *sobject.SOInviteMessage) error {
	_, err := s.service.WithdrawSpaceJoinRequest(ctx, &WithdrawSpaceJoinRequestRequest{InviteMessage: inviteMessage})
	return err
}

// GeneratePairingCode generates a short pairing code for cloud-relay device linking.
func (s *Session) GeneratePairingCode(ctx context.Context) (*GeneratePairingCodeResponse, error) {
	return s.service.GeneratePairingCode(ctx, &GeneratePairingCodeRequest{})
}

// CompletePairing resolves a pairing code from the other device to link.
func (s *Session) CompletePairing(ctx context.Context, code string, offerCurrentAccount bool, label string) (*CompletePairingResponse, error) {
	return s.service.CompletePairing(ctx, &CompletePairingRequest{Code: code, OfferCurrentAccount: offerCurrentAccount, Label: label})
}

// SelectPairingAccount fixes the proposed account relationship before approval.
func (s *Session) SelectPairingAccount(ctx context.Context, outcome pairing.AccountOutcome) error {
	_, err := s.service.SelectPairingAccount(ctx, &SelectPairingAccountRequest{Outcome: outcome})
	return err
}

// GetSASEmoji derives the 6-emoji SAS verification sequence for a remote peer.
func (s *Session) GetSASEmoji(ctx context.Context, remotePeerID string) (*GetSASEmojiResponse, error) {
	return s.service.GetSASEmoji(ctx, &GetSASEmojiRequest{RemotePeerId: remotePeerID})
}

// ConfirmSASMatch sends the user's SAS verification decision to the remote peer.
func (s *Session) ConfirmSASMatch(ctx context.Context, confirmed bool) error {
	_, err := s.service.ConfirmSASMatch(ctx, &ConfirmSASMatchRequest{Confirmed: confirmed})
	return err
}

// ConfirmPairing finalizes a verified pairing and persists the remote peer.
func (s *Session) ConfirmPairing(ctx context.Context, remotePeerID string, displayName string) error {
	_, err := s.ConfirmPairingWithResult(ctx, remotePeerID, displayName)
	return err
}

// ConfirmPairingWithResult finalizes pairing and returns the registered Session.
func (s *Session) ConfirmPairingWithResult(ctx context.Context, remotePeerID, displayName string) (*ConfirmPairingResponse, error) {
	return s.service.ConfirmPairing(ctx, &ConfirmPairingRequest{
		RemotePeerId: remotePeerID,
		DisplayName:  displayName,
	})
}

// AccessSpacewaveService binds the cloud provider's Session service to this
// mounted resource. The service remains valid until the Session is released.
func (s *Session) AccessSpacewaveService() (SRPCSpacewaveSessionResourceServiceClient, error) {
	// Require a live mounted resource before binding the provider service.
	client, err := s.ref.GetClient()
	if err != nil {
		return nil, err
	}
	return NewSRPCSpacewaveSessionResourceServiceClient(client), nil
}

// WatchRecoveryStatus opens the mounted Session's recovery status stream.
func (s *Session) WatchRecoveryStatus(ctx context.Context) (s4wave_status.SRPCSystemStatusService_WatchRecoveryStatusClient, error) {
	// Bind the status service to the retained Session resource.
	client, err := s.ref.GetClient()
	if err != nil {
		return nil, err
	}
	return s4wave_status.NewSRPCSystemStatusServiceClient(client).WatchRecoveryStatus(ctx, &s4wave_status.WatchRecoveryStatusRequest{})
}

// WatchPluginApprovals watches manifest decisions on this Session.
func (s *Session) WatchPluginApprovals(ctx context.Context) (SRPCSessionResourceService_WatchPluginApprovalsClient, error) {
	return s.service.WatchPluginApprovals(ctx, &WatchPluginApprovalsRequest{})
}

// SetPluginApproval records a manifest decision on this Session.
func (s *Session) SetPluginApproval(ctx context.Context, req *SetPluginApprovalRequest) (*SetPluginApprovalResponse, error) {
	return s.service.SetPluginApproval(ctx, req)
}

// SetDisplayName updates the account's friendly display name in AccountSettings.
func (s *Session) SetDisplayName(ctx context.Context, req *SetDisplayNameRequest) (*SetDisplayNameResponse, error) {
	return s.service.SetDisplayName(ctx, req)
}

// WatchDisplayName streams the account's friendly display name from AccountSettings.
func (s *Session) WatchDisplayName(ctx context.Context) (SRPCSessionResourceService_WatchDisplayNameClient, error) {
	return s.service.WatchDisplayName(ctx, &WatchDisplayNameRequest{})
}

// PreviewSpaceLink verifies a signed SpaceLink ticket without consuming its nonce.
func (s *Session) PreviewSpaceLink(
	ctx context.Context,
	req *s4wave_provider_spacewave.PreviewSpaceLinkRequest,
) (*s4wave_provider_spacewave.PreviewSpaceLinkResponse, error) {
	return s.service.PreviewSpaceLink(ctx, req)
}

// ApproveSpaceLink approves a signed SpaceLink Device ticket for a target Space.
func (s *Session) ApproveSpaceLink(
	ctx context.Context,
	req *ApproveSpaceLinkRequest,
) (*ApproveSpaceLinkResponse, error) {
	return s.service.ApproveSpaceLink(ctx, req)
}
