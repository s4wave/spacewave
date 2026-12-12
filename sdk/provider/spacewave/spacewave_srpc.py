from __future__ import annotations

from collections.abc import AsyncIterator
from typing import Protocol

from sdk.provider.spacewave import (
    spacewave_pb2 as _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2,
)
from starpc.call import Call, CallProtocolError
from starpc.client import Client
from starpc.server import ServiceRegistry
from starpc.service import MethodDescriptor, ServiceDescriptor

SPACEWAVEPROVIDERRESOURCESERVICE_SERVICE = ServiceDescriptor(
    "s4wave.provider.spacewave.SpacewaveProviderResourceService",
    (
        MethodDescriptor(
            "GetCloudProviderConfig",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetCloudProviderConfigRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CloudProviderConfig,
            False,
            False,
        ),
        MethodDescriptor(
            "GetLinkedCloudSession",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "GenerateAuthKeypairs",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WrapPemWithPin",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "UnwrapPemWithPin",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "GeneratePasskeyPrfSalt",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "WrapWithPasskeyPrf",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "UnwrapWithPasskeyPrf",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "CreateAccount",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "LoginAccount",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "LoginAccountWithProgress",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountProgress,
            False,
            True,
        ),
        MethodDescriptor(
            "LoginOrCreateAccount",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "LoginWithEntityKey",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ReauthenticateSession",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "MountLinkedDeviceSession",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "StartBrowserHandoff",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SSOCodeExchange",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PrepareBrowserSSO",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSORequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSOResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "SSONonceExchange",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSONonceExchangeRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "StartDesktopSSO",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSORequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSOResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ConfirmDesktopSSO",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSORequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSOResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PasskeyCheckUsername",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PasskeyRegisterChallenge",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PasskeyConfirmSignup",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PasskeyAuthOptions",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "PasskeyAuthVerify",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "StartDesktopPasskey",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "ConfirmDesktopPasskey",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RelayDesktopPasskey",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RequestRecoveryEmail",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RecoverVerify",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyResponse,
            False,
            False,
        ),
        MethodDescriptor(
            "RecoverExecute",
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteRequest,
            _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteResponse,
            False,
            False,
        ),
    ),
)


class SpacewaveProviderResourceServiceClient:
    def __init__(self, client: Client, service: str | None = None) -> None:
        self._client = client
        self._service = (
            service or "s4wave.provider.spacewave.SpacewaveProviderResourceService"
        )

    async def get_cloud_provider_config(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetCloudProviderConfigRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CloudProviderConfig:
        call = await self._client.open_call(
            self._service,
            "GetCloudProviderConfig",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CloudProviderConfig()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def get_linked_cloud_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionResponse:
        call = await self._client.open_call(
            self._service,
            "GetLinkedCloudSession",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def generate_auth_keypairs(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsResponse:
        call = await self._client.open_call(
            self._service,
            "GenerateAuthKeypairs",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def wrap_pem_with_pin(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinResponse:
        call = await self._client.open_call(
            self._service,
            "WrapPemWithPin",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def unwrap_pem_with_pin(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinResponse:
        call = await self._client.open_call(
            self._service,
            "UnwrapPemWithPin",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def generate_passkey_prf_salt(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltResponse:
        call = await self._client.open_call(
            self._service,
            "GeneratePasskeyPrfSalt",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def wrap_with_passkey_prf(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfResponse:
        call = await self._client.open_call(
            self._service,
            "WrapWithPasskeyPrf",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def unwrap_with_passkey_prf(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfResponse:
        call = await self._client.open_call(
            self._service,
            "UnwrapWithPasskeyPrf",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def create_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountResponse:
        call = await self._client.open_call(
            self._service,
            "CreateAccount",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def login_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountResponse:
        call = await self._client.open_call(
            self._service, "LoginAccount", request.SerializeToString(deterministic=True)
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def login_account_with_progress(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountProgress
    ]:
        call = await self._client.open_call(
            self._service,
            "LoginAccountWithProgress",
            request.SerializeToString(deterministic=True),
        )
        try:
            while True:
                data = await call.receive()
                if data is None:
                    return
                response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountProgress()
                response.ParseFromString(data)
                yield response
        finally:
            await call.aclose()

    async def login_or_create_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountResponse:
        call = await self._client.open_call(
            self._service,
            "LoginOrCreateAccount",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def login_with_entity_key(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyResponse:
        call = await self._client.open_call(
            self._service,
            "LoginWithEntityKey",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def reauthenticate_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionResponse:
        call = await self._client.open_call(
            self._service,
            "ReauthenticateSession",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def mount_linked_device_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionResponse:
        call = await self._client.open_call(
            self._service,
            "MountLinkedDeviceSession",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def start_browser_handoff(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffResponse:
        call = await self._client.open_call(
            self._service,
            "StartBrowserHandoff",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def sso_code_exchange(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse:
        call = await self._client.open_call(
            self._service,
            "SSOCodeExchange",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def prepare_browser_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSOResponse:
        call = await self._client.open_call(
            self._service,
            "PrepareBrowserSSO",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSOResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def sso_nonce_exchange(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSONonceExchangeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse:
        call = await self._client.open_call(
            self._service,
            "SSONonceExchange",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def start_desktop_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSOResponse:
        call = await self._client.open_call(
            self._service,
            "StartDesktopSSO",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSOResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def confirm_desktop_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSOResponse:
        call = await self._client.open_call(
            self._service,
            "ConfirmDesktopSSO",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSOResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def passkey_check_username(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameResponse:
        call = await self._client.open_call(
            self._service,
            "PasskeyCheckUsername",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def passkey_register_challenge(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeResponse:
        call = await self._client.open_call(
            self._service,
            "PasskeyRegisterChallenge",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def passkey_confirm_signup(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupResponse:
        call = await self._client.open_call(
            self._service,
            "PasskeyConfirmSignup",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def passkey_auth_options(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsResponse:
        call = await self._client.open_call(
            self._service,
            "PasskeyAuthOptions",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def passkey_auth_verify(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyResponse:
        call = await self._client.open_call(
            self._service,
            "PasskeyAuthVerify",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def start_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyResponse:
        call = await self._client.open_call(
            self._service,
            "StartDesktopPasskey",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def confirm_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyResponse:
        call = await self._client.open_call(
            self._service,
            "ConfirmDesktopPasskey",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def relay_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyResponse:
        call = await self._client.open_call(
            self._service,
            "RelayDesktopPasskey",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def request_recovery_email(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailResponse:
        call = await self._client.open_call(
            self._service,
            "RequestRecoveryEmail",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def recover_verify(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyResponse:
        call = await self._client.open_call(
            self._service,
            "RecoverVerify",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()

    async def recover_execute(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteResponse:
        call = await self._client.open_call(
            self._service,
            "RecoverExecute",
            request.SerializeToString(deterministic=True),
        )
        try:
            data = await call.receive()
            if data is None:
                raise CallProtocolError("missing unary response")
            response = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteResponse()
            response.ParseFromString(data)
            if await call.receive() is not None:
                raise CallProtocolError("extra unary response")
            return response
        finally:
            await call.aclose()


class SpacewaveProviderResourceServiceServer(Protocol):
    async def get_cloud_provider_config(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetCloudProviderConfigRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CloudProviderConfig: ...
    async def get_linked_cloud_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionResponse: ...
    async def generate_auth_keypairs(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsResponse: ...
    async def wrap_pem_with_pin(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinResponse: ...
    async def unwrap_pem_with_pin(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinResponse: ...
    async def generate_passkey_prf_salt(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltResponse: ...
    async def wrap_with_passkey_prf(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfResponse: ...
    async def unwrap_with_passkey_prf(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfResponse: ...
    async def create_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountResponse: ...
    async def login_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountResponse: ...
    def login_account_with_progress(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest,
    ) -> AsyncIterator[
        _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountProgress
    ]: ...
    async def login_or_create_account(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountResponse: ...
    async def login_with_entity_key(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyResponse: ...
    async def reauthenticate_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionResponse: ...
    async def mount_linked_device_session(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionResponse: ...
    async def start_browser_handoff(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffResponse: ...
    async def sso_code_exchange(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse: ...
    async def prepare_browser_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSOResponse: ...
    async def sso_nonce_exchange(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSONonceExchangeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeResponse: ...
    async def start_desktop_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSOResponse: ...
    async def confirm_desktop_sso(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSORequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSOResponse: ...
    async def passkey_check_username(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameResponse: ...
    async def passkey_register_challenge(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeResponse: ...
    async def passkey_confirm_signup(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupResponse: ...
    async def passkey_auth_options(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsResponse: ...
    async def passkey_auth_verify(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyResponse: ...
    async def start_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyResponse: ...
    async def confirm_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyResponse: ...
    async def relay_desktop_passkey(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyResponse: ...
    async def request_recovery_email(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailResponse: ...
    async def recover_verify(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyResponse: ...
    async def recover_execute(
        self,
        request: _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteRequest,
    ) -> _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteResponse: ...


def register_spacewave_provider_resource_service(
    registry: ServiceRegistry,
    implementation: SpacewaveProviderResourceServiceServer,
    service: str = "s4wave.provider.spacewave.SpacewaveProviderResourceService",
) -> None:
    async def get_cloud_provider_config_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetCloudProviderConfigRequest()
        request.ParseFromString(first)
        response = await implementation.get_cloud_provider_config(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "GetCloudProviderConfig", get_cloud_provider_config_handler
    )

    async def get_linked_cloud_session_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GetLinkedCloudSessionRequest()
        request.ParseFromString(first)
        response = await implementation.get_linked_cloud_session(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "GetLinkedCloudSession", get_linked_cloud_session_handler
    )

    async def generate_auth_keypairs_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GenerateAuthKeypairsRequest()
        request.ParseFromString(first)
        response = await implementation.generate_auth_keypairs(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "GenerateAuthKeypairs", generate_auth_keypairs_handler)

    async def wrap_pem_with_pin_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapPemWithPinRequest()
        request.ParseFromString(first)
        response = await implementation.wrap_pem_with_pin(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WrapPemWithPin", wrap_pem_with_pin_handler)

    async def unwrap_pem_with_pin_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapPemWithPinRequest()
        request.ParseFromString(first)
        response = await implementation.unwrap_pem_with_pin(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "UnwrapPemWithPin", unwrap_pem_with_pin_handler)

    async def generate_passkey_prf_salt_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.GeneratePasskeyPrfSaltRequest()
        request.ParseFromString(first)
        response = await implementation.generate_passkey_prf_salt(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "GeneratePasskeyPrfSalt", generate_passkey_prf_salt_handler
    )

    async def wrap_with_passkey_prf_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.WrapWithPasskeyPrfRequest()
        request.ParseFromString(first)
        response = await implementation.wrap_with_passkey_prf(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "WrapWithPasskeyPrf", wrap_with_passkey_prf_handler)

    async def unwrap_with_passkey_prf_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.UnwrapWithPasskeyPrfRequest()
        request.ParseFromString(first)
        response = await implementation.unwrap_with_passkey_prf(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "UnwrapWithPasskeyPrf", unwrap_with_passkey_prf_handler)

    async def create_account_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.CreateAccountRequest()
        request.ParseFromString(first)
        response = await implementation.create_account(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "CreateAccount", create_account_handler)

    async def login_account_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest()
        request.ParseFromString(first)
        response = await implementation.login_account(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "LoginAccount", login_account_handler)

    async def login_account_with_progress_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginAccountRequest()
        request.ParseFromString(first)
        async for response in implementation.login_account_with_progress(request):
            await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "LoginAccountWithProgress", login_account_with_progress_handler
    )

    async def login_or_create_account_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginOrCreateAccountRequest()
        request.ParseFromString(first)
        response = await implementation.login_or_create_account(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "LoginOrCreateAccount", login_or_create_account_handler)

    async def login_with_entity_key_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.LoginWithEntityKeyRequest()
        request.ParseFromString(first)
        response = await implementation.login_with_entity_key(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "LoginWithEntityKey", login_with_entity_key_handler)

    async def reauthenticate_session_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ReauthenticateSessionRequest()
        request.ParseFromString(first)
        response = await implementation.reauthenticate_session(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ReauthenticateSession", reauthenticate_session_handler)

    async def mount_linked_device_session_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.MountLinkedDeviceSessionRequest()
        request.ParseFromString(first)
        response = await implementation.mount_linked_device_session(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "MountLinkedDeviceSession", mount_linked_device_session_handler
    )

    async def start_browser_handoff_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartBrowserHandoffRequest()
        request.ParseFromString(first)
        response = await implementation.start_browser_handoff(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "StartBrowserHandoff", start_browser_handoff_handler)

    async def sso_code_exchange_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSOCodeExchangeRequest()
        request.ParseFromString(first)
        response = await implementation.sso_code_exchange(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SSOCodeExchange", sso_code_exchange_handler)

    async def prepare_browser_sso_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PrepareBrowserSSORequest()
        request.ParseFromString(first)
        response = await implementation.prepare_browser_sso(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PrepareBrowserSSO", prepare_browser_sso_handler)

    async def sso_nonce_exchange_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.SSONonceExchangeRequest()
        request.ParseFromString(first)
        response = await implementation.sso_nonce_exchange(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "SSONonceExchange", sso_nonce_exchange_handler)

    async def start_desktop_sso_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopSSORequest()
        request.ParseFromString(first)
        response = await implementation.start_desktop_sso(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "StartDesktopSSO", start_desktop_sso_handler)

    async def confirm_desktop_sso_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopSSORequest()
        request.ParseFromString(first)
        response = await implementation.confirm_desktop_sso(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ConfirmDesktopSSO", confirm_desktop_sso_handler)

    async def passkey_check_username_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyCheckUsernameRequest()
        request.ParseFromString(first)
        response = await implementation.passkey_check_username(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PasskeyCheckUsername", passkey_check_username_handler)

    async def passkey_register_challenge_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyRegisterChallengeRequest()
        request.ParseFromString(first)
        response = await implementation.passkey_register_challenge(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(
        service, "PasskeyRegisterChallenge", passkey_register_challenge_handler
    )

    async def passkey_confirm_signup_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyConfirmSignupRequest()
        request.ParseFromString(first)
        response = await implementation.passkey_confirm_signup(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PasskeyConfirmSignup", passkey_confirm_signup_handler)

    async def passkey_auth_options_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthOptionsRequest()
        request.ParseFromString(first)
        response = await implementation.passkey_auth_options(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PasskeyAuthOptions", passkey_auth_options_handler)

    async def passkey_auth_verify_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.PasskeyAuthVerifyRequest()
        request.ParseFromString(first)
        response = await implementation.passkey_auth_verify(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "PasskeyAuthVerify", passkey_auth_verify_handler)

    async def start_desktop_passkey_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.StartDesktopPasskeyRequest()
        request.ParseFromString(first)
        response = await implementation.start_desktop_passkey(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "StartDesktopPasskey", start_desktop_passkey_handler)

    async def confirm_desktop_passkey_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.ConfirmDesktopPasskeyRequest()
        request.ParseFromString(first)
        response = await implementation.confirm_desktop_passkey(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "ConfirmDesktopPasskey", confirm_desktop_passkey_handler)

    async def relay_desktop_passkey_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RelayDesktopPasskeyRequest()
        request.ParseFromString(first)
        response = await implementation.relay_desktop_passkey(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RelayDesktopPasskey", relay_desktop_passkey_handler)

    async def request_recovery_email_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RequestRecoveryEmailRequest()
        request.ParseFromString(first)
        response = await implementation.request_recovery_email(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RequestRecoveryEmail", request_recovery_email_handler)

    async def recover_verify_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverVerifyRequest()
        request.ParseFromString(first)
        response = await implementation.recover_verify(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RecoverVerify", recover_verify_handler)

    async def recover_execute_handler(call: Call) -> None:
        first = await call.receive()
        if first is None:
            raise CallProtocolError("missing initial request")
        request = _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2.RecoverExecuteRequest()
        request.ParseFromString(first)
        response = await implementation.recover_execute(request)
        await call.send(response.SerializeToString(deterministic=True))

    registry.register(service, "RecoverExecute", recover_execute_handler)
