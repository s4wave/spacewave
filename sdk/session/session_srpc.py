from __future__ import annotations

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
from starpc.call import Call, CallProtocolError
from starpc.client import Client
from starpc.server import ServiceRegistry
from starpc.service import MethodDescriptor, ServiceDescriptor

SESSIONRESOURCESERVICE_SERVICE = ServiceDescriptor(
    "s4wave.session.SessionResourceService",
    (
        MethodDescriptor(
            "GetSessionInfo",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchResourcesList",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "CreateSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "MountSharedObject",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchSharedObjectHealth",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "WatchSyncStatus",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "WatchStorageStats",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "DeleteSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "LeaveSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RenameSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchLockState",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "SetLockMode",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetDirectP2PEnabled",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetBackgroundPlugin",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "UnlockSession",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "LockSession",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "GeneratePairingCode",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "CompletePairing",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SelectPairingAccount",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "GetSASEmoji",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ConfirmSASMatch",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ConfirmPairing",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "DeleteAccount",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "AccessStateAtom",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "AccessPeerTransport",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchStateAtoms",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "GetTransferInventory",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "StartTransfer",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchTransferProgress",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "CancelTransfer",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "GetTransferStatus",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchPairingStatus",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "CreateSpaceInvite",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ListSpaceInvites",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ListSpaceParticipants",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RemoveSpaceParticipants",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "CheckSpaceLegacyGrants",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RotateSpaceKey",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RevokeSpaceInvite",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ResolveSpaceJoinRequest",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WithdrawSpaceJoinRequest",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "JoinSpaceViaInvite",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "CreateLocalPairingOffer",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "AcceptLocalPairingOffer",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "AcceptLocalPairingAnswer",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "EnsureDeveloperSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchDeveloperSpace",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "SetAccountPlugin",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetPluginApproval",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchPluginApprovals",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "WatchStorageBackends",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "CheckStorageBackend",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "AddStorageBackend",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RemoveStorageBackend",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetDefaultStorageBackend",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetStorageBackendPricing",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SetSpaceBackup",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RunSpaceBackup",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RunSpaceBackupRequest,
            _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupState,
            False,
            True,
        ),
        MethodDescriptor(
            "WatchSpaceBackups",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceBackupsRequest,
            _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupList,
            False,
            True,
        ),
        MethodDescriptor(
            "SetKeepLinkedCopies",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchKeepLinkedCopies",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "WatchSpaceStorage",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "MoveSpaceStorage",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "SetDisplayName",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WatchDisplayName",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameResponse,
            False,
            True,
        ),
        MethodDescriptor(
            "PreviewSpaceLink",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ApproveSpaceLink",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RetireDevice",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "StartNearbyPairing",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "CancelNearbyPairing",
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingRequest,
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingResponse,
            False,
            False,
        ),
    ),
)


class SessionResourceServiceClient:
    def __init__(self, client: Client, service: str | None = None) -> None:
        self._client = client
        self._service = service or "s4wave.session.SessionResourceService"

    async def get_session_info(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoResponse:
        call = await self._client.open_call(
            self._service,
            "GetSessionInfo",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_resources_list(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchResourcesList",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def create_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceResponse:
        call = await self._client.open_call(
            self._service, "CreateSpace", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def mount_shared_object(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectResponse:
        call = await self._client.open_call(
            self._service,
            "MountSharedObject",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_shared_object_health(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchSharedObjectHealth",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def watch_sync_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchSyncStatus",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def watch_storage_stats(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchStorageStats",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def delete_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceResponse:
        call = await self._client.open_call(
            self._service, "DeleteSpace", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def leave_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceResponse:
        call = await self._client.open_call(
            self._service, "LeaveSpace", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def rename_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceResponse:
        call = await self._client.open_call(
            self._service, "RenameSpace", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_lock_state(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchLockState",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def set_lock_mode(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeResponse:
        call = await self._client.open_call(
            self._service, "SetLockMode", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_direct_p2_p_enabled(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledResponse
    ):
        call = await self._client.open_call(
            self._service,
            "SetDirectP2PEnabled",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_background_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginResponse
    ):
        call = await self._client.open_call(
            self._service,
            "SetBackgroundPlugin",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def unlock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionResponse:
        call = await self._client.open_call(
            self._service,
            "UnlockSession",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def lock_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionResponse:
        call = await self._client.open_call(
            self._service, "LockSession", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def generate_pairing_code(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeResponse
    ):
        call = await self._client.open_call(
            self._service,
            "GeneratePairingCode",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def complete_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingResponse:
        call = await self._client.open_call(
            self._service,
            "CompletePairing",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def select_pairing_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountResponse:
        call = await self._client.open_call(
            self._service,
            "SelectPairingAccount",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def get_sas_emoji(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiResponse:
        call = await self._client.open_call(
            self._service, "GetSASEmoji", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def confirm_sas_match(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchResponse:
        call = await self._client.open_call(
            self._service,
            "ConfirmSASMatch",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def confirm_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingResponse:
        call = await self._client.open_call(
            self._service,
            "ConfirmPairing",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def delete_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountResponse:
        call = await self._client.open_call(
            self._service,
            "DeleteAccount",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def access_state_atom(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomResponse:
        call = await self._client.open_call(
            self._service,
            "AccessStateAtom",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def access_peer_transport(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportResponse
    ):
        call = await self._client.open_call(
            self._service,
            "AccessPeerTransport",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_state_atoms(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchStateAtoms",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def get_transfer_inventory(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryResponse:
        call = await self._client.open_call(
            self._service,
            "GetTransferInventory",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def start_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferResponse:
        call = await self._client.open_call(
            self._service,
            "StartTransfer",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_transfer_progress(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchTransferProgress",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def cancel_transfer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferResponse:
        call = await self._client.open_call(
            self._service,
            "CancelTransfer",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def get_transfer_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusResponse:
        call = await self._client.open_call(
            self._service,
            "GetTransferStatus",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_pairing_status(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchPairingStatus",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def create_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteResponse:
        call = await self._client.open_call(
            self._service,
            "CreateSpaceInvite",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def list_space_invites(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesResponse:
        call = await self._client.open_call(
            self._service,
            "ListSpaceInvites",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def list_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsResponse:
        call = await self._client.open_call(
            self._service,
            "ListSpaceParticipants",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def remove_space_participants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsResponse:
        call = await self._client.open_call(
            self._service,
            "RemoveSpaceParticipants",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def check_space_legacy_grants(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsResponse:
        call = await self._client.open_call(
            self._service,
            "CheckSpaceLegacyGrants",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def rotate_space_key(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyResponse:
        call = await self._client.open_call(
            self._service,
            "RotateSpaceKey",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def revoke_space_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteResponse:
        call = await self._client.open_call(
            self._service,
            "RevokeSpaceInvite",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def resolve_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestResponse:
        call = await self._client.open_call(
            self._service,
            "ResolveSpaceJoinRequest",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def withdraw_space_join_request(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestResponse:
        call = await self._client.open_call(
            self._service,
            "WithdrawSpaceJoinRequest",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def join_space_via_invite(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteResponse
    ):
        call = await self._client.open_call(
            self._service,
            "JoinSpaceViaInvite",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def create_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferResponse:
        call = await self._client.open_call(
            self._service,
            "CreateLocalPairingOffer",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def accept_local_pairing_offer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferResponse:
        call = await self._client.open_call(
            self._service,
            "AcceptLocalPairingOffer",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def accept_local_pairing_answer(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerResponse:
        call = await self._client.open_call(
            self._service,
            "AcceptLocalPairingAnswer",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def ensure_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceResponse:
        call = await self._client.open_call(
            self._service,
            "EnsureDeveloperSpace",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_developer_space(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchDeveloperSpace",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def set_account_plugin(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginResponse:
        call = await self._client.open_call(
            self._service,
            "SetAccountPlugin",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_plugin_approval(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalResponse:
        call = await self._client.open_call(
            self._service,
            "SetPluginApproval",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_plugin_approvals(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchPluginApprovals",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def watch_storage_backends(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchStorageBackends",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def check_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendResponse
    ):
        call = await self._client.open_call(
            self._service,
            "CheckStorageBackend",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def add_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendResponse:
        call = await self._client.open_call(
            self._service,
            "AddStorageBackend",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def remove_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendResponse:
        call = await self._client.open_call(
            self._service,
            "RemoveStorageBackend",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_default_storage_backend(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendResponse:
        call = await self._client.open_call(
            self._service,
            "SetDefaultStorageBackend",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_storage_backend_pricing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingResponse:
        call = await self._client.open_call(
            self._service,
            "SetStorageBackendPricing",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def set_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupResponse:
        call = await self._client.open_call(
            self._service,
            "SetSpaceBackup",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def run_space_backup(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RunSpaceBackupRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupState
    ]:
        call = await self._client.open_call(
            self._service,
            "RunSpaceBackup",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupState()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def watch_space_backups(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceBackupsRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupList
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchSpaceBackups",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_core_account_settings_settings_pb2.SpaceBackupList()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def set_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesResponse
    ):
        call = await self._client.open_call(
            self._service,
            "SetKeepLinkedCopies",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_keep_linked_copies(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchKeepLinkedCopies",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def watch_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchSpaceStorage",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def move_space_storage(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "MoveSpaceStorage",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def set_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameResponse:
        call = await self._client.open_call(
            self._service,
            "SetDisplayName",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def watch_display_name(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameResponse
    ]:
        call = await self._client.open_call(
            self._service,
            "WatchDisplayName",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameResponse()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def preview_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkResponse:
        call = await self._client.open_call(
            self._service,
            "PreviewSpaceLink",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def approve_space_link(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkResponse:
        call = await self._client.open_call(
            self._service,
            "ApproveSpaceLink",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def retire_device(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceRequest,
    ) -> _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceResponse:
        call = await self._client.open_call(
            self._service, "RetireDevice", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def start_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingResponse
    ):
        call = await self._client.open_call(
            self._service,
            "StartNearbyPairing",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def cancel_nearby_pairing(
        self,
        request: _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingRequest,
    ) -> (
        _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingResponse
    ):
        call = await self._client.open_call(
            self._service,
            "CancelNearbyPairing",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()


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
) -> None:
    async def get_session_info_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSessionInfoRequest()
        )
        request.ParseFromString(first)
        response = await implementation.get_session_info(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GetSessionInfo", get_session_info_handler)

    async def watch_resources_list_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchResourcesListRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_resources_list(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchResourcesList", watch_resources_list_handler)

    async def create_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceRequest()
        )
        request.ParseFromString(first)
        response = await implementation.create_space(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CreateSpace", create_space_handler)

    async def mount_shared_object_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.MountSharedObjectRequest()
        request.ParseFromString(first)
        response = await implementation.mount_shared_object(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "MountSharedObject", mount_shared_object_handler)

    async def watch_shared_object_health_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSharedObjectHealthRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_shared_object_health(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "WatchSharedObjectHealth", watch_shared_object_health_handler
    )

    async def watch_sync_status_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSyncStatusRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_sync_status(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchSyncStatus", watch_sync_status_handler)

    async def watch_storage_stats_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageStatsRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_storage_stats(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchStorageStats", watch_storage_stats_handler)

    async def delete_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteSpaceRequest()
        )
        request.ParseFromString(first)
        response = await implementation.delete_space(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "DeleteSpace", delete_space_handler)

    async def leave_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LeaveSpaceRequest()
        )
        request.ParseFromString(first)
        response = await implementation.leave_space(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "LeaveSpace", leave_space_handler)

    async def rename_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RenameSpaceRequest()
        )
        request.ParseFromString(first)
        response = await implementation.rename_space(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RenameSpace", rename_space_handler)

    async def watch_lock_state_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchLockStateRequest()
        )
        request.ParseFromString(first)
        async for response in implementation.watch_lock_state(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchLockState", watch_lock_state_handler)

    async def set_lock_mode_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetLockModeRequest()
        )
        request.ParseFromString(first)
        response = await implementation.set_lock_mode(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetLockMode", set_lock_mode_handler)

    async def set_direct_p2_p_enabled_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDirectP2PEnabledRequest()
        request.ParseFromString(first)
        response = await implementation.set_direct_p2_p_enabled(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetDirectP2PEnabled", set_direct_p2_p_enabled_handler)

    async def set_background_plugin_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetBackgroundPluginRequest()
        request.ParseFromString(first)
        response = await implementation.set_background_plugin(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetBackgroundPlugin", set_background_plugin_handler)

    async def unlock_session_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.UnlockSessionRequest()
        )
        request.ParseFromString(first)
        response = await implementation.unlock_session(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "UnlockSession", unlock_session_handler)

    async def lock_session_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.LockSessionRequest()
        )
        request.ParseFromString(first)
        response = await implementation.lock_session(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "LockSession", lock_session_handler)

    async def generate_pairing_code_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.GeneratePairingCodeRequest()
        request.ParseFromString(first)
        response = await implementation.generate_pairing_code(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GeneratePairingCode", generate_pairing_code_handler)

    async def complete_pairing_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CompletePairingRequest()
        request.ParseFromString(first)
        response = await implementation.complete_pairing(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CompletePairing", complete_pairing_handler)

    async def select_pairing_account_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SelectPairingAccountRequest()
        request.ParseFromString(first)
        response = await implementation.select_pairing_account(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SelectPairingAccount", select_pairing_account_handler)

    async def get_sas_emoji_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.GetSASEmojiRequest()
        )
        request.ParseFromString(first)
        response = await implementation.get_sas_emoji(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GetSASEmoji", get_sas_emoji_handler)

    async def confirm_sas_match_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmSASMatchRequest()
        request.ParseFromString(first)
        response = await implementation.confirm_sas_match(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ConfirmSASMatch", confirm_sas_match_handler)

    async def confirm_pairing_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.ConfirmPairingRequest()
        )
        request.ParseFromString(first)
        response = await implementation.confirm_pairing(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ConfirmPairing", confirm_pairing_handler)

    async def delete_account_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.DeleteAccountRequest()
        )
        request.ParseFromString(first)
        response = await implementation.delete_account(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "DeleteAccount", delete_account_handler)

    async def access_state_atom_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessSessionStateAtomRequest()
        request.ParseFromString(first)
        response = await implementation.access_state_atom(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "AccessStateAtom", access_state_atom_handler)

    async def access_peer_transport_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.AccessPeerTransportRequest()
        request.ParseFromString(first)
        response = await implementation.access_peer_transport(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "AccessPeerTransport", access_peer_transport_handler)

    async def watch_state_atoms_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSessionStateAtomsRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_state_atoms(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchStateAtoms", watch_state_atoms_handler)

    async def get_transfer_inventory_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferInventoryRequest()
        request.ParseFromString(first)
        response = await implementation.get_transfer_inventory(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GetTransferInventory", get_transfer_inventory_handler)

    async def start_transfer_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.StartTransferRequest()
        )
        request.ParseFromString(first)
        response = await implementation.start_transfer(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "StartTransfer", start_transfer_handler)

    async def watch_transfer_progress_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchTransferProgressRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_transfer_progress(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchTransferProgress", watch_transfer_progress_handler)

    async def cancel_transfer_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelTransferRequest()
        )
        request.ParseFromString(first)
        response = await implementation.cancel_transfer(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CancelTransfer", cancel_transfer_handler)

    async def get_transfer_status_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.GetTransferStatusRequest()
        request.ParseFromString(first)
        response = await implementation.get_transfer_status(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GetTransferStatus", get_transfer_status_handler)

    async def watch_pairing_status_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPairingStatusRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_pairing_status(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchPairingStatus", watch_pairing_status_handler)

    async def create_space_invite_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateSpaceInviteRequest()
        request.ParseFromString(first)
        response = await implementation.create_space_invite(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CreateSpaceInvite", create_space_invite_handler)

    async def list_space_invites_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceInvitesRequest()
        request.ParseFromString(first)
        response = await implementation.list_space_invites(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ListSpaceInvites", list_space_invites_handler)

    async def list_space_participants_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.ListSpaceParticipantsRequest()
        request.ParseFromString(first)
        response = await implementation.list_space_participants(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ListSpaceParticipants", list_space_participants_handler)

    async def remove_space_participants_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveSpaceParticipantsRequest()
        request.ParseFromString(first)
        response = await implementation.remove_space_participants(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "RemoveSpaceParticipants", remove_space_participants_handler
    )

    async def check_space_legacy_grants_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckSpaceLegacyGrantsRequest()
        request.ParseFromString(first)
        response = await implementation.check_space_legacy_grants(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "CheckSpaceLegacyGrants", check_space_legacy_grants_handler
    )

    async def rotate_space_key_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RotateSpaceKeyRequest()
        )
        request.ParseFromString(first)
        response = await implementation.rotate_space_key(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RotateSpaceKey", rotate_space_key_handler)

    async def revoke_space_invite_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.RevokeSpaceInviteRequest()
        request.ParseFromString(first)
        response = await implementation.revoke_space_invite(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RevokeSpaceInvite", revoke_space_invite_handler)

    async def resolve_space_join_request_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.ResolveSpaceJoinRequestRequest()
        request.ParseFromString(first)
        response = await implementation.resolve_space_join_request(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "ResolveSpaceJoinRequest", resolve_space_join_request_handler
    )

    async def withdraw_space_join_request_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WithdrawSpaceJoinRequestRequest()
        request.ParseFromString(first)
        response = await implementation.withdraw_space_join_request(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "WithdrawSpaceJoinRequest", withdraw_space_join_request_handler
    )

    async def join_space_via_invite_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.JoinSpaceViaInviteRequest()
        request.ParseFromString(first)
        response = await implementation.join_space_via_invite(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "JoinSpaceViaInvite", join_space_via_invite_handler)

    async def create_local_pairing_offer_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CreateLocalPairingOfferRequest()
        request.ParseFromString(first)
        response = await implementation.create_local_pairing_offer(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "CreateLocalPairingOffer", create_local_pairing_offer_handler
    )

    async def accept_local_pairing_offer_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingOfferRequest()
        request.ParseFromString(first)
        response = await implementation.accept_local_pairing_offer(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "AcceptLocalPairingOffer", accept_local_pairing_offer_handler
    )

    async def accept_local_pairing_answer_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.AcceptLocalPairingAnswerRequest()
        request.ParseFromString(first)
        response = await implementation.accept_local_pairing_answer(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "AcceptLocalPairingAnswer", accept_local_pairing_answer_handler
    )

    async def ensure_developer_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.EnsureDeveloperSpaceRequest()
        request.ParseFromString(first)
        response = await implementation.ensure_developer_space(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "EnsureDeveloperSpace", ensure_developer_space_handler)

    async def watch_developer_space_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDeveloperSpaceRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_developer_space(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchDeveloperSpace", watch_developer_space_handler)

    async def set_account_plugin_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetAccountPluginRequest()
        request.ParseFromString(first)
        response = await implementation.set_account_plugin(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetAccountPlugin", set_account_plugin_handler)

    async def set_plugin_approval_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetPluginApprovalRequest()
        request.ParseFromString(first)
        response = await implementation.set_plugin_approval(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetPluginApproval", set_plugin_approval_handler)

    async def watch_plugin_approvals_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchPluginApprovalsRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_plugin_approvals(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchPluginApprovals", watch_plugin_approvals_handler)

    async def watch_storage_backends_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchStorageBackendsRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_storage_backends(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchStorageBackends", watch_storage_backends_handler)

    async def check_storage_backend_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CheckStorageBackendRequest()
        request.ParseFromString(first)
        response = await implementation.check_storage_backend(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CheckStorageBackend", check_storage_backend_handler)

    async def add_storage_backend_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.AddStorageBackendRequest()
        request.ParseFromString(first)
        response = await implementation.add_storage_backend(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "AddStorageBackend", add_storage_backend_handler)

    async def remove_storage_backend_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.RemoveStorageBackendRequest()
        request.ParseFromString(first)
        response = await implementation.remove_storage_backend(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RemoveStorageBackend", remove_storage_backend_handler)

    async def set_default_storage_backend_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDefaultStorageBackendRequest()
        request.ParseFromString(first)
        response = await implementation.set_default_storage_backend(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "SetDefaultStorageBackend", set_default_storage_backend_handler
    )

    async def set_storage_backend_pricing_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetStorageBackendPricingRequest()
        request.ParseFromString(first)
        response = await implementation.set_storage_backend_pricing(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "SetStorageBackendPricing", set_storage_backend_pricing_handler
    )

    async def set_space_backup_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetSpaceBackupRequest()
        )
        request.ParseFromString(first)
        response = await implementation.set_space_backup(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetSpaceBackup", set_space_backup_handler)

    async def run_space_backup_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RunSpaceBackupRequest()
        )
        request.ParseFromString(first)
        async for response in implementation.run_space_backup(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RunSpaceBackup", run_space_backup_handler)

    async def watch_space_backups_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceBackupsRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_space_backups(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchSpaceBackups", watch_space_backups_handler)

    async def set_keep_linked_copies_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.SetKeepLinkedCopiesRequest()
        request.ParseFromString(first)
        response = await implementation.set_keep_linked_copies(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetKeepLinkedCopies", set_keep_linked_copies_handler)

    async def watch_keep_linked_copies_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchKeepLinkedCopiesRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_keep_linked_copies(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "WatchKeepLinkedCopies", watch_keep_linked_copies_handler
    )

    async def watch_space_storage_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchSpaceStorageRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_space_storage(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchSpaceStorage", watch_space_storage_handler)

    async def move_space_storage_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.MoveSpaceStorageRequest()
        request.ParseFromString(first)
        async for response in implementation.move_space_storage(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "MoveSpaceStorage", move_space_storage_handler)

    async def set_display_name_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.SetDisplayNameRequest()
        )
        request.ParseFromString(first)
        response = await implementation.set_display_name(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SetDisplayName", set_display_name_handler)

    async def watch_display_name_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.WatchDisplayNameRequest()
        request.ParseFromString(first)
        async for response in implementation.watch_display_name(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WatchDisplayName", watch_display_name_handler)

    async def preview_space_link_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PreviewSpaceLinkRequest()
        request.ParseFromString(first)
        response = await implementation.preview_space_link(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PreviewSpaceLink", preview_space_link_handler)

    async def approve_space_link_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.ApproveSpaceLinkRequest()
        request.ParseFromString(first)
        response = await implementation.approve_space_link(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ApproveSpaceLink", approve_space_link_handler)

    async def retire_device_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = (
            _github_com_s4wave_spacewave_sdk_session_session_pb2.RetireDeviceRequest()
        )
        request.ParseFromString(first)
        response = await implementation.retire_device(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RetireDevice", retire_device_handler)

    async def start_nearby_pairing_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.StartNearbyPairingRequest()
        request.ParseFromString(first)
        response = await implementation.start_nearby_pairing(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "StartNearbyPairing", start_nearby_pairing_handler)

    async def cancel_nearby_pairing_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_session_session_pb2.CancelNearbyPairingRequest()
        request.ParseFromString(first)
        response = await implementation.cancel_nearby_pairing(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CancelNearbyPairing", cancel_nearby_pairing_handler)
