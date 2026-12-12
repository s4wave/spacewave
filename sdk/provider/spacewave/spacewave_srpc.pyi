from collections.abc import AsyncIterator
from typing import Protocol

from sdk.provider.spacewave import (
    spacewave_pb2 as _github_com_s4wave_spacewave_sdk_provider_spacewave_spacewave_pb2,
)
from starpc.client import Client
from starpc.server import ServiceRegistry
from starpc.service import ServiceDescriptor

SPACEWAVEPROVIDERRESOURCESERVICE_SERVICE: ServiceDescriptor

class SpacewaveProviderResourceServiceClient:
    def __init__(self, client: Client, service: str | None = None) -> None: ...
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
) -> None: ...
