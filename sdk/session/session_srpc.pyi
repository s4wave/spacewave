from collections.abc import AsyncIterator
from typing import Protocol

from core.account.settings import (
    settings_pb2 as _github_com_s4wave_spacewave_core_account_settings_settings_pb2,
)
from sdk.provider.spacewave import (
    spacewave_pb2 as _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2,
)
from sdk.session import (
    session_pb2 as _github_com_s4wave_spacewave_sdk_session_session_pb2,
)
from starpc.client import Client
from starpc.server import ServiceRegistry
from starpc.service import ServiceDescriptor

SESSIONRESOURCESERVICE_SERVICE: ServiceDescriptor

class SessionResourceServiceClient:
    def __init__(self, client: Client, service: str | None = None) -> None: ...
    async def get_session_info(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoResponse
    ): ...
    def watch_resources_list(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListResponse
    ]: ...
    async def create_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceResponse: ...
    async def mount_shared_object(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectResponse
    ): ...
    def watch_shared_object_health(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthResponse
    ]: ...
    def watch_sync_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusResponse
    ]: ...
    def watch_storage_stats(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsResponse
    ]: ...
    async def delete_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceResponse: ...
    async def leave_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceResponse: ...
    async def rename_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceResponse: ...
    def watch_lock_state(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateResponse
    ]: ...
    async def set_lock_mode(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeResponse: ...
    async def set_direct_p2_p_enabled(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledResponse
    ): ...
    async def set_background_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginResponse
    ): ...
    async def unlock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionResponse: ...
    async def lock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionResponse: ...
    async def generate_pairing_code(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeResponse
    ): ...
    async def complete_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingResponse
    ): ...
    async def select_pairing_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountResponse: ...
    async def get_sas_emoji(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiResponse: ...
    async def confirm_sas_match(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchResponse
    ): ...
    async def confirm_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingResponse
    ): ...
    async def delete_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountResponse: ...
    async def access_state_atom(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomResponse: ...
    async def access_peer_transport(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportResponse
    ): ...
    def watch_state_atoms(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsResponse
    ]: ...
    async def get_transfer_inventory(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryResponse: ...
    async def start_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferResponse: ...
    def watch_transfer_progress(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressResponse
    ]: ...
    async def cancel_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferResponse
    ): ...
    async def get_transfer_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusResponse
    ): ...
    def watch_pairing_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusResponse
    ]: ...
    async def create_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteResponse
    ): ...
    async def list_space_invites(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesResponse
    ): ...
    async def list_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsResponse: ...
    async def remove_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsResponse: ...
    async def check_space_legacy_grants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsResponse: ...
    async def rotate_space_key(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyResponse
    ): ...
    async def revoke_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteResponse
    ): ...
    async def resolve_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestResponse: ...
    async def withdraw_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestResponse: ...
    async def join_space_via_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteResponse
    ): ...
    async def create_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferResponse: ...
    async def accept_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferResponse: ...
    async def accept_local_pairing_answer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerResponse: ...
    async def ensure_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceResponse: ...
    def watch_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceResponse
    ]: ...
    async def set_account_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginResponse
    ): ...
    async def set_plugin_approval(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalResponse
    ): ...
    def watch_plugin_approvals(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsResponse
    ]: ...
    def watch_storage_backends(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsResponse
    ]: ...
    async def check_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendResponse
    ): ...
    async def add_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendResponse
    ): ...
    async def remove_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendResponse: ...
    async def set_default_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendResponse: ...
    async def set_storage_backend_pricing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingResponse: ...
    async def set_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupResponse
    ): ...
    def run_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RunSpaceBackupRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupState
    ]: ...
    def watch_space_backups(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceBackupsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupList
    ]: ...
    async def set_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesResponse
    ): ...
    def watch_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesResponse
    ]: ...
    def watch_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageResponse
    ]: ...
    def move_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageResponse
    ]: ...
    async def set_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameResponse
    ): ...
    def watch_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameResponse
    ]: ...
    async def preview_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkResponse: ...
    async def approve_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkResponse
    ): ...
    async def retire_device(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceResponse: ...
    async def start_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingResponse
    ): ...
    async def cancel_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingResponse
    ): ...

class SessionResourceServiceServer(Protocol):
    async def get_session_info(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoResponse
    ): ...
    def watch_resources_list(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListResponse
    ]: ...
    async def create_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceResponse: ...
    async def mount_shared_object(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectResponse
    ): ...
    def watch_shared_object_health(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthResponse
    ]: ...
    def watch_sync_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusResponse
    ]: ...
    def watch_storage_stats(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsResponse
    ]: ...
    async def delete_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceResponse: ...
    async def leave_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceResponse: ...
    async def rename_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceResponse: ...
    def watch_lock_state(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateResponse
    ]: ...
    async def set_lock_mode(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeResponse: ...
    async def set_direct_p2_p_enabled(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledResponse
    ): ...
    async def set_background_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginResponse
    ): ...
    async def unlock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionResponse: ...
    async def lock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionResponse: ...
    async def generate_pairing_code(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeResponse
    ): ...
    async def complete_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingResponse
    ): ...
    async def select_pairing_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountResponse: ...
    async def get_sas_emoji(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiResponse: ...
    async def confirm_sas_match(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchResponse
    ): ...
    async def confirm_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingResponse
    ): ...
    async def delete_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountResponse: ...
    async def access_state_atom(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomResponse: ...
    async def access_peer_transport(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportResponse
    ): ...
    def watch_state_atoms(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsResponse
    ]: ...
    async def get_transfer_inventory(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryResponse: ...
    async def start_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferResponse: ...
    def watch_transfer_progress(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressResponse
    ]: ...
    async def cancel_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferResponse
    ): ...
    async def get_transfer_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusResponse
    ): ...
    def watch_pairing_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusResponse
    ]: ...
    async def create_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteResponse
    ): ...
    async def list_space_invites(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesResponse
    ): ...
    async def list_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsResponse: ...
    async def remove_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsResponse: ...
    async def check_space_legacy_grants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsResponse: ...
    async def rotate_space_key(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyResponse
    ): ...
    async def revoke_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteResponse
    ): ...
    async def resolve_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestResponse: ...
    async def withdraw_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestResponse: ...
    async def join_space_via_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteResponse
    ): ...
    async def create_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferResponse: ...
    async def accept_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferResponse: ...
    async def accept_local_pairing_answer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerResponse: ...
    async def ensure_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceResponse: ...
    def watch_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceResponse
    ]: ...
    async def set_account_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginResponse
    ): ...
    async def set_plugin_approval(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalResponse
    ): ...
    def watch_plugin_approvals(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsResponse
    ]: ...
    def watch_storage_backends(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsResponse
    ]: ...
    async def check_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendResponse
    ): ...
    async def add_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendResponse
    ): ...
    async def remove_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendResponse: ...
    async def set_default_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendResponse: ...
    async def set_storage_backend_pricing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingResponse: ...
    async def set_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupResponse
    ): ...
    def run_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RunSpaceBackupRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupState
    ]: ...
    def watch_space_backups(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceBackupsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupList
    ]: ...
    async def set_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesResponse
    ): ...
    def watch_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesResponse
    ]: ...
    def watch_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageResponse
    ]: ...
    def move_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageResponse
    ]: ...
    async def set_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameResponse
    ): ...
    def watch_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameResponse
    ]: ...
    async def preview_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkResponse: ...
    async def approve_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkResponse
    ): ...
    async def retire_device(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceResponse: ...
    async def start_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingResponse
    ): ...
    async def cancel_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingResponse
    ): ...

def register_session_resource_service(
    registry: ServiceRegistry,
    implementation: SessionResourceServiceServer,
    service: str = "s4wave.session.SessionResourceService",
) -> None: ...
