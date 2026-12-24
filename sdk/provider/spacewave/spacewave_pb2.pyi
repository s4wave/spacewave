from core.provider import provider_pb2 as _provider_pb2
from core.session import session_pb2 as _session_pb2
from core.sobject import sobject_pb2 as _sobject_pb2
from net.peer import peer_pb2 as _peer_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class LoginAccountPhase(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    LoginAccountPhase_UNKNOWN: _ClassVar[LoginAccountPhase]
    LoginAccountPhase_DERIVING_KEY: _ClassVar[LoginAccountPhase]
    LoginAccountPhase_REGISTERING_SESSION: _ClassVar[LoginAccountPhase]
    LoginAccountPhase_LEGACY_RETRY: _ClassVar[LoginAccountPhase]
    LoginAccountPhase_LOADING_ACCOUNT: _ClassVar[LoginAccountPhase]

class PasskeyPrfWrapAlgorithm(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    PASSKEY_PRF_WRAP_ALGORITHM_UNSPECIFIED: _ClassVar[PasskeyPrfWrapAlgorithm]
    PASSKEY_PRF_WRAP_ALGORITHM_AES_256_GCM_V1: _ClassVar[PasskeyPrfWrapAlgorithm]

class BillingStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    BillingStatus_UNKNOWN: _ClassVar[BillingStatus]
    BillingStatus_NONE: _ClassVar[BillingStatus]
    BillingStatus_ACTIVE: _ClassVar[BillingStatus]
    BillingStatus_PAST_DUE: _ClassVar[BillingStatus]
    BillingStatus_PAST_DUE_READONLY: _ClassVar[BillingStatus]
    BillingStatus_CANCELED: _ClassVar[BillingStatus]
    BillingStatus_DELETED: _ClassVar[BillingStatus]
    BillingStatus_TRIALING: _ClassVar[BillingStatus]
    BillingStatus_LAPSED: _ClassVar[BillingStatus]

class AccountLifecycleState(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    AccountLifecycleState_UNKNOWN: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_ACTIVE: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_ACTIVE_WITH_CANCEL_AT_PERIOD_END: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_CANCELED_GRACE_READONLY: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_PENDING_DELETE_READONLY: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_LAPSED_READONLY: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_DELETED_PENDING_PURGE: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_DELETED: _ClassVar[AccountLifecycleState]
    AccountLifecycleState_DISPUTED_HARD_SUSPEND: _ClassVar[AccountLifecycleState]

class BillingInterval(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    BillingInterval_UNKNOWN: _ClassVar[BillingInterval]
    BillingInterval_MONTH: _ClassVar[BillingInterval]
    BillingInterval_YEAR: _ClassVar[BillingInterval]

class CheckoutStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    CheckoutStatus_UNKNOWN: _ClassVar[CheckoutStatus]
    CheckoutStatus_PENDING: _ClassVar[CheckoutStatus]
    CheckoutStatus_COMPLETED: _ClassVar[CheckoutStatus]
    CheckoutStatus_EXPIRED: _ClassVar[CheckoutStatus]
    CheckoutStatus_CANCELED: _ClassVar[CheckoutStatus]

class SelfEnrollmentGateState(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SELF_ENROLLMENT_GATE_STATE_UNKNOWN: _ClassVar[SelfEnrollmentGateState]
    SELF_ENROLLMENT_GATE_STATE_CHECKING: _ClassVar[SelfEnrollmentGateState]
    SELF_ENROLLMENT_GATE_STATE_AUTO_CONNECTING: _ClassVar[SelfEnrollmentGateState]
    SELF_ENROLLMENT_GATE_STATE_ACTION_REQUIRED: _ClassVar[SelfEnrollmentGateState]
    SELF_ENROLLMENT_GATE_STATE_READY: _ClassVar[SelfEnrollmentGateState]

class TargetedInvitePurpose(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    TARGETED_INVITE_PURPOSE_UNSPECIFIED: _ClassVar[TargetedInvitePurpose]
    TARGETED_INVITE_PURPOSE_SPACE: _ClassVar[TargetedInvitePurpose]
    TARGETED_INVITE_PURPOSE_ORGANIZATION: _ClassVar[TargetedInvitePurpose]

class PublicOriginState(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    PublicOriginState_NONE: _ClassVar[PublicOriginState]
    PublicOriginState_COPYING: _ClassVar[PublicOriginState]
    PublicOriginState_ACTIVE: _ClassVar[PublicOriginState]

class SpaceLinkCompletionMode(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SpaceLinkCompletionMode_UNKNOWN: _ClassVar[SpaceLinkCompletionMode]
    SpaceLinkCompletionMode_BROWSER_CALLBACK: _ClassVar[SpaceLinkCompletionMode]
    SpaceLinkCompletionMode_CLI: _ClassVar[SpaceLinkCompletionMode]

class SpaceLinkCallbackStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SpaceLinkCallbackStatus_UNKNOWN: _ClassVar[SpaceLinkCallbackStatus]
    SpaceLinkCallbackStatus_OK: _ClassVar[SpaceLinkCallbackStatus]
    SpaceLinkCallbackStatus_DENIED: _ClassVar[SpaceLinkCallbackStatus]
    SpaceLinkCallbackStatus_EXPIRED: _ClassVar[SpaceLinkCallbackStatus]
    SpaceLinkCallbackStatus_ERROR: _ClassVar[SpaceLinkCallbackStatus]
LoginAccountPhase_UNKNOWN: LoginAccountPhase
LoginAccountPhase_DERIVING_KEY: LoginAccountPhase
LoginAccountPhase_REGISTERING_SESSION: LoginAccountPhase
LoginAccountPhase_LEGACY_RETRY: LoginAccountPhase
LoginAccountPhase_LOADING_ACCOUNT: LoginAccountPhase
PASSKEY_PRF_WRAP_ALGORITHM_UNSPECIFIED: PasskeyPrfWrapAlgorithm
PASSKEY_PRF_WRAP_ALGORITHM_AES_256_GCM_V1: PasskeyPrfWrapAlgorithm
BillingStatus_UNKNOWN: BillingStatus
BillingStatus_NONE: BillingStatus
BillingStatus_ACTIVE: BillingStatus
BillingStatus_PAST_DUE: BillingStatus
BillingStatus_PAST_DUE_READONLY: BillingStatus
BillingStatus_CANCELED: BillingStatus
BillingStatus_DELETED: BillingStatus
BillingStatus_TRIALING: BillingStatus
BillingStatus_LAPSED: BillingStatus
AccountLifecycleState_UNKNOWN: AccountLifecycleState
AccountLifecycleState_ACTIVE: AccountLifecycleState
AccountLifecycleState_ACTIVE_WITH_CANCEL_AT_PERIOD_END: AccountLifecycleState
AccountLifecycleState_CANCELED_GRACE_READONLY: AccountLifecycleState
AccountLifecycleState_PENDING_DELETE_READONLY: AccountLifecycleState
AccountLifecycleState_LAPSED_READONLY: AccountLifecycleState
AccountLifecycleState_DELETED_PENDING_PURGE: AccountLifecycleState
AccountLifecycleState_DELETED: AccountLifecycleState
AccountLifecycleState_DISPUTED_HARD_SUSPEND: AccountLifecycleState
BillingInterval_UNKNOWN: BillingInterval
BillingInterval_MONTH: BillingInterval
BillingInterval_YEAR: BillingInterval
CheckoutStatus_UNKNOWN: CheckoutStatus
CheckoutStatus_PENDING: CheckoutStatus
CheckoutStatus_COMPLETED: CheckoutStatus
CheckoutStatus_EXPIRED: CheckoutStatus
CheckoutStatus_CANCELED: CheckoutStatus
SELF_ENROLLMENT_GATE_STATE_UNKNOWN: SelfEnrollmentGateState
SELF_ENROLLMENT_GATE_STATE_CHECKING: SelfEnrollmentGateState
SELF_ENROLLMENT_GATE_STATE_AUTO_CONNECTING: SelfEnrollmentGateState
SELF_ENROLLMENT_GATE_STATE_ACTION_REQUIRED: SelfEnrollmentGateState
SELF_ENROLLMENT_GATE_STATE_READY: SelfEnrollmentGateState
TARGETED_INVITE_PURPOSE_UNSPECIFIED: TargetedInvitePurpose
TARGETED_INVITE_PURPOSE_SPACE: TargetedInvitePurpose
TARGETED_INVITE_PURPOSE_ORGANIZATION: TargetedInvitePurpose
PublicOriginState_NONE: PublicOriginState
PublicOriginState_COPYING: PublicOriginState
PublicOriginState_ACTIVE: PublicOriginState
SpaceLinkCompletionMode_UNKNOWN: SpaceLinkCompletionMode
SpaceLinkCompletionMode_BROWSER_CALLBACK: SpaceLinkCompletionMode
SpaceLinkCompletionMode_CLI: SpaceLinkCompletionMode
SpaceLinkCallbackStatus_UNKNOWN: SpaceLinkCallbackStatus
SpaceLinkCallbackStatus_OK: SpaceLinkCallbackStatus
SpaceLinkCallbackStatus_DENIED: SpaceLinkCallbackStatus
SpaceLinkCallbackStatus_EXPIRED: SpaceLinkCallbackStatus
SpaceLinkCallbackStatus_ERROR: SpaceLinkCallbackStatus

class PasswordCredential(_message.Message):
    __slots__ = ("password",)
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    password: str
    def __init__(self, password: _Optional[str] = ...) -> None: ...

class PemCredential(_message.Message):
    __slots__ = ("pem_data",)
    PEM_DATA_FIELD_NUMBER: _ClassVar[int]
    pem_data: bytes
    def __init__(self, pem_data: _Optional[bytes] = ...) -> None: ...

class PasskeyCredential(_message.Message):
    __slots__ = ("attestation_json",)
    ATTESTATION_JSON_FIELD_NUMBER: _ClassVar[int]
    attestation_json: str
    def __init__(self, attestation_json: _Optional[str] = ...) -> None: ...

class CreateAccountRequest(_message.Message):
    __slots__ = ("entity_id", "turnstile_token", "password", "pem", "passkey")
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    TURNSTILE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    PEM_FIELD_NUMBER: _ClassVar[int]
    PASSKEY_FIELD_NUMBER: _ClassVar[int]
    entity_id: str
    turnstile_token: str
    password: PasswordCredential
    pem: PemCredential
    passkey: PasskeyCredential
    def __init__(self, entity_id: _Optional[str] = ..., turnstile_token: _Optional[str] = ..., password: _Optional[_Union[PasswordCredential, _Mapping]] = ..., pem: _Optional[_Union[PemCredential, _Mapping]] = ..., passkey: _Optional[_Union[PasskeyCredential, _Mapping]] = ...) -> None: ...

class CreateAccountResponse(_message.Message):
    __slots__ = ("session_list_entry",)
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ...) -> None: ...

class LoginAccountRequest(_message.Message):
    __slots__ = ("entity_id", "turnstile_token", "password", "pem", "passkey")
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    TURNSTILE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    PEM_FIELD_NUMBER: _ClassVar[int]
    PASSKEY_FIELD_NUMBER: _ClassVar[int]
    entity_id: str
    turnstile_token: str
    password: PasswordCredential
    pem: PemCredential
    passkey: PasskeyCredential
    def __init__(self, entity_id: _Optional[str] = ..., turnstile_token: _Optional[str] = ..., password: _Optional[_Union[PasswordCredential, _Mapping]] = ..., pem: _Optional[_Union[PemCredential, _Mapping]] = ..., passkey: _Optional[_Union[PasskeyCredential, _Mapping]] = ...) -> None: ...

class LoginAccountResponse(_message.Message):
    __slots__ = ("session", "is_new_account", "error_code")
    SESSION_FIELD_NUMBER: _ClassVar[int]
    IS_NEW_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    ERROR_CODE_FIELD_NUMBER: _ClassVar[int]
    session: _session_pb2.SessionListEntry
    is_new_account: bool
    error_code: str
    def __init__(self, session: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ..., is_new_account: _Optional[bool] = ..., error_code: _Optional[str] = ...) -> None: ...

class LoginAccountProgress(_message.Message):
    __slots__ = ("phase", "response")
    PHASE_FIELD_NUMBER: _ClassVar[int]
    RESPONSE_FIELD_NUMBER: _ClassVar[int]
    phase: LoginAccountPhase
    response: LoginAccountResponse
    def __init__(self, phase: _Optional[_Union[LoginAccountPhase, str]] = ..., response: _Optional[_Union[LoginAccountResponse, _Mapping]] = ...) -> None: ...

class LoginOrCreateAccountRequest(_message.Message):
    __slots__ = ("username", "password")
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    username: str
    password: str
    def __init__(self, username: _Optional[str] = ..., password: _Optional[str] = ...) -> None: ...

class LoginOrCreateAccountResponse(_message.Message):
    __slots__ = ("session_list_entry", "is_new_account")
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    IS_NEW_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    is_new_account: bool
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ..., is_new_account: _Optional[bool] = ...) -> None: ...

class LoginWithEntityKeyRequest(_message.Message):
    __slots__ = ("pem_private_key",)
    PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    pem_private_key: bytes
    def __init__(self, pem_private_key: _Optional[bytes] = ...) -> None: ...

class LoginWithEntityKeyResponse(_message.Message):
    __slots__ = ("session_list_entry",)
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ...) -> None: ...

class MountLinkedDeviceSessionRequest(_message.Message):
    __slots__ = ("account_id", "session_id", "label", "session_pem_private_key", "session_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    LABEL_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    session_id: str
    label: str
    session_pem_private_key: bytes
    session_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., session_id: _Optional[str] = ..., label: _Optional[str] = ..., session_pem_private_key: _Optional[bytes] = ..., session_peer_id: _Optional[str] = ...) -> None: ...

class MountLinkedDeviceSessionResponse(_message.Message):
    __slots__ = ("session_list_entry",)
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ...) -> None: ...

class GenerateAuthKeypairsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GeneratedEntityKeypair(_message.Message):
    __slots__ = ("pem_private_key", "peer_id", "custodied_pem_base64")
    PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    CUSTODIED_PEM_BASE64_FIELD_NUMBER: _ClassVar[int]
    pem_private_key: str
    peer_id: str
    custodied_pem_base64: str
    def __init__(self, pem_private_key: _Optional[str] = ..., peer_id: _Optional[str] = ..., custodied_pem_base64: _Optional[str] = ...) -> None: ...

class GeneratedSessionKeypair(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class GenerateAuthKeypairsResponse(_message.Message):
    __slots__ = ("entity", "session")
    ENTITY_FIELD_NUMBER: _ClassVar[int]
    SESSION_FIELD_NUMBER: _ClassVar[int]
    entity: GeneratedEntityKeypair
    session: GeneratedSessionKeypair
    def __init__(self, entity: _Optional[_Union[GeneratedEntityKeypair, _Mapping]] = ..., session: _Optional[_Union[GeneratedSessionKeypair, _Mapping]] = ...) -> None: ...

class WrapPemWithPinRequest(_message.Message):
    __slots__ = ("pem_private_key", "pin")
    PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    PIN_FIELD_NUMBER: _ClassVar[int]
    pem_private_key: str
    pin: str
    def __init__(self, pem_private_key: _Optional[str] = ..., pin: _Optional[str] = ...) -> None: ...

class WrapPemWithPinResponse(_message.Message):
    __slots__ = ("wrapped_pem_base64",)
    WRAPPED_PEM_BASE64_FIELD_NUMBER: _ClassVar[int]
    wrapped_pem_base64: str
    def __init__(self, wrapped_pem_base64: _Optional[str] = ...) -> None: ...

class UnwrapPemWithPinRequest(_message.Message):
    __slots__ = ("wrapped_pem_base64", "pin")
    WRAPPED_PEM_BASE64_FIELD_NUMBER: _ClassVar[int]
    PIN_FIELD_NUMBER: _ClassVar[int]
    wrapped_pem_base64: str
    pin: str
    def __init__(self, wrapped_pem_base64: _Optional[str] = ..., pin: _Optional[str] = ...) -> None: ...

class UnwrapPemWithPinResponse(_message.Message):
    __slots__ = ("pem_private_key",)
    PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    pem_private_key: bytes
    def __init__(self, pem_private_key: _Optional[bytes] = ...) -> None: ...

class GeneratePasskeyPrfSaltRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GeneratePasskeyPrfSaltResponse(_message.Message):
    __slots__ = ("prf_salt",)
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    prf_salt: str
    def __init__(self, prf_salt: _Optional[str] = ...) -> None: ...

class WrapWithPasskeyPrfRequest(_message.Message):
    __slots__ = ("plaintext", "prf_output", "pin_wrapped")
    PLAINTEXT_FIELD_NUMBER: _ClassVar[int]
    PRF_OUTPUT_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    plaintext: bytes
    prf_output: bytes
    pin_wrapped: bool
    def __init__(self, plaintext: _Optional[bytes] = ..., prf_output: _Optional[bytes] = ..., pin_wrapped: _Optional[bool] = ...) -> None: ...

class WrapWithPasskeyPrfResponse(_message.Message):
    __slots__ = ("encrypted_blob_base64", "auth_params_base64")
    ENCRYPTED_BLOB_BASE64_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_BASE64_FIELD_NUMBER: _ClassVar[int]
    encrypted_blob_base64: str
    auth_params_base64: str
    def __init__(self, encrypted_blob_base64: _Optional[str] = ..., auth_params_base64: _Optional[str] = ...) -> None: ...

class UnwrapWithPasskeyPrfRequest(_message.Message):
    __slots__ = ("encrypted_blob_base64", "auth_params_base64", "prf_output")
    ENCRYPTED_BLOB_BASE64_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_BASE64_FIELD_NUMBER: _ClassVar[int]
    PRF_OUTPUT_FIELD_NUMBER: _ClassVar[int]
    encrypted_blob_base64: str
    auth_params_base64: str
    prf_output: bytes
    def __init__(self, encrypted_blob_base64: _Optional[str] = ..., auth_params_base64: _Optional[str] = ..., prf_output: _Optional[bytes] = ...) -> None: ...

class UnwrapWithPasskeyPrfResponse(_message.Message):
    __slots__ = ("plaintext", "pin_wrapped")
    PLAINTEXT_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    plaintext: bytes
    pin_wrapped: bool
    def __init__(self, plaintext: _Optional[bytes] = ..., pin_wrapped: _Optional[bool] = ...) -> None: ...

class PasskeyAuthOptionsRequest(_message.Message):
    __slots__ = ("username",)
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    username: str
    def __init__(self, username: _Optional[str] = ...) -> None: ...

class PasskeyAuthOptionsResponse(_message.Message):
    __slots__ = ("options_json",)
    OPTIONS_JSON_FIELD_NUMBER: _ClassVar[int]
    options_json: str
    def __init__(self, options_json: _Optional[str] = ...) -> None: ...

class PasskeyAuthVerifyRequest(_message.Message):
    __slots__ = ("credential_json",)
    CREDENTIAL_JSON_FIELD_NUMBER: _ClassVar[int]
    credential_json: str
    def __init__(self, credential_json: _Optional[str] = ...) -> None: ...

class PasskeyAuthVerifyResponse(_message.Message):
    __slots__ = ("account_id", "entity_id", "encrypted_blob", "prf_capable", "prf_salt", "auth_params", "pin_wrapped")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    ENCRYPTED_BLOB_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    entity_id: str
    encrypted_blob: str
    prf_capable: bool
    prf_salt: str
    auth_params: str
    pin_wrapped: bool
    def __init__(self, account_id: _Optional[str] = ..., entity_id: _Optional[str] = ..., encrypted_blob: _Optional[str] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., auth_params: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ...) -> None: ...

class PasskeyPrfAuthParams(_message.Message):
    __slots__ = ("algorithm", "nonce", "pin_wrapped")
    ALGORITHM_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    algorithm: PasskeyPrfWrapAlgorithm
    nonce: bytes
    pin_wrapped: bool
    def __init__(self, algorithm: _Optional[_Union[PasskeyPrfWrapAlgorithm, str]] = ..., nonce: _Optional[bytes] = ..., pin_wrapped: _Optional[bool] = ...) -> None: ...

class PasskeyCheckUsernameRequest(_message.Message):
    __slots__ = ("username",)
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    username: str
    def __init__(self, username: _Optional[str] = ...) -> None: ...

class PasskeyCheckUsernameResponse(_message.Message):
    __slots__ = ("ok",)
    OK_FIELD_NUMBER: _ClassVar[int]
    ok: bool
    def __init__(self, ok: _Optional[bool] = ...) -> None: ...

class PasskeyRegisterChallengeRequest(_message.Message):
    __slots__ = ("username",)
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    username: str
    def __init__(self, username: _Optional[str] = ...) -> None: ...

class PasskeyRegisterChallengeResponse(_message.Message):
    __slots__ = ("options_json",)
    OPTIONS_JSON_FIELD_NUMBER: _ClassVar[int]
    options_json: str
    def __init__(self, options_json: _Optional[str] = ...) -> None: ...

class StartDesktopPasskeyRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DesktopPasskeyLinkedResult(_message.Message):
    __slots__ = ("nonce", "encrypted_blob", "prf_capable", "prf_salt", "auth_params", "pin_wrapped", "prf_output")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    ENCRYPTED_BLOB_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    PRF_OUTPUT_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    encrypted_blob: str
    prf_capable: bool
    prf_salt: str
    auth_params: str
    pin_wrapped: bool
    prf_output: str
    def __init__(self, nonce: _Optional[str] = ..., encrypted_blob: _Optional[str] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., auth_params: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ..., prf_output: _Optional[str] = ...) -> None: ...

class DesktopPasskeyNewAccountResult(_message.Message):
    __slots__ = ("nonce", "username", "credential_json", "prf_capable", "prf_salt", "prf_output")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_JSON_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    PRF_OUTPUT_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    username: str
    credential_json: str
    prf_capable: bool
    prf_salt: str
    prf_output: str
    def __init__(self, nonce: _Optional[str] = ..., username: _Optional[str] = ..., credential_json: _Optional[str] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., prf_output: _Optional[str] = ...) -> None: ...

class StartDesktopPasskeyResponse(_message.Message):
    __slots__ = ("linked", "new_account")
    LINKED_FIELD_NUMBER: _ClassVar[int]
    NEW_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    linked: DesktopPasskeyLinkedResult
    new_account: DesktopPasskeyNewAccountResult
    def __init__(self, linked: _Optional[_Union[DesktopPasskeyLinkedResult, _Mapping]] = ..., new_account: _Optional[_Union[DesktopPasskeyNewAccountResult, _Mapping]] = ...) -> None: ...

class ConfirmDesktopPasskeyRequest(_message.Message):
    __slots__ = ("nonce", "username", "credential_json", "wrapped_entity_key", "entity_peer_id", "session_peer_id", "pin_wrapped", "prf_capable", "prf_salt", "auth_params")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_JSON_FIELD_NUMBER: _ClassVar[int]
    WRAPPED_ENTITY_KEY_FIELD_NUMBER: _ClassVar[int]
    ENTITY_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    username: str
    credential_json: str
    wrapped_entity_key: str
    entity_peer_id: str
    session_peer_id: str
    pin_wrapped: bool
    prf_capable: bool
    prf_salt: str
    auth_params: str
    def __init__(self, nonce: _Optional[str] = ..., username: _Optional[str] = ..., credential_json: _Optional[str] = ..., wrapped_entity_key: _Optional[str] = ..., entity_peer_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., auth_params: _Optional[str] = ...) -> None: ...

class ConfirmDesktopPasskeyResponse(_message.Message):
    __slots__ = ("account_id", "session_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    session_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ...) -> None: ...

class PasskeyConfirmSignupRequest(_message.Message):
    __slots__ = ("credential_json", "username", "wrapped_entity_key", "entity_peer_id", "session_peer_id", "pin_wrapped", "prf_capable", "prf_salt", "auth_params")
    CREDENTIAL_JSON_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    WRAPPED_ENTITY_KEY_FIELD_NUMBER: _ClassVar[int]
    ENTITY_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    credential_json: str
    username: str
    wrapped_entity_key: str
    entity_peer_id: str
    session_peer_id: str
    pin_wrapped: bool
    prf_capable: bool
    prf_salt: str
    auth_params: str
    def __init__(self, credential_json: _Optional[str] = ..., username: _Optional[str] = ..., wrapped_entity_key: _Optional[str] = ..., entity_peer_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., auth_params: _Optional[str] = ...) -> None: ...

class PasskeyConfirmSignupResponse(_message.Message):
    __slots__ = ("account_id", "session_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    session_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ...) -> None: ...

class RelayDesktopPasskeyRequest(_message.Message):
    __slots__ = ("nonce", "linked", "new_account")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    LINKED_FIELD_NUMBER: _ClassVar[int]
    NEW_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    linked: DesktopPasskeyLinkedResult
    new_account: DesktopPasskeyNewAccountResult
    def __init__(self, nonce: _Optional[str] = ..., linked: _Optional[_Union[DesktopPasskeyLinkedResult, _Mapping]] = ..., new_account: _Optional[_Union[DesktopPasskeyNewAccountResult, _Mapping]] = ...) -> None: ...

class RelayDesktopPasskeyResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SSOCodeExchangeRequest(_message.Message):
    __slots__ = ("provider", "code", "redirect_uri")
    PROVIDER_FIELD_NUMBER: _ClassVar[int]
    CODE_FIELD_NUMBER: _ClassVar[int]
    REDIRECT_URI_FIELD_NUMBER: _ClassVar[int]
    provider: str
    code: str
    redirect_uri: str
    def __init__(self, provider: _Optional[str] = ..., code: _Optional[str] = ..., redirect_uri: _Optional[str] = ...) -> None: ...

class PrepareBrowserSSORequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class PrepareBrowserSSOResponse(_message.Message):
    __slots__ = ("verifier", "verifier_hash", "device_public_key", "device_private_key")
    VERIFIER_FIELD_NUMBER: _ClassVar[int]
    VERIFIER_HASH_FIELD_NUMBER: _ClassVar[int]
    DEVICE_PUBLIC_KEY_FIELD_NUMBER: _ClassVar[int]
    DEVICE_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    verifier: bytes
    verifier_hash: bytes
    device_public_key: bytes
    device_private_key: bytes
    def __init__(self, verifier: _Optional[bytes] = ..., verifier_hash: _Optional[bytes] = ..., device_public_key: _Optional[bytes] = ..., device_private_key: _Optional[bytes] = ...) -> None: ...

class SSONonceExchangeRequest(_message.Message):
    __slots__ = ("nonce", "verifier", "device_private_key")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    VERIFIER_FIELD_NUMBER: _ClassVar[int]
    DEVICE_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    verifier: bytes
    device_private_key: bytes
    def __init__(self, nonce: _Optional[str] = ..., verifier: _Optional[bytes] = ..., device_private_key: _Optional[bytes] = ...) -> None: ...

class SSOCodeExchangeResponse(_message.Message):
    __slots__ = ("linked", "account_id", "entity_id", "encrypted_blob", "pin_wrapped", "auth_params", "sso_provider", "email", "username")
    LINKED_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    ENCRYPTED_BLOB_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    SSO_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    linked: bool
    account_id: str
    entity_id: str
    encrypted_blob: str
    pin_wrapped: bool
    auth_params: str
    sso_provider: str
    email: str
    username: str
    def __init__(self, linked: _Optional[bool] = ..., account_id: _Optional[str] = ..., entity_id: _Optional[str] = ..., encrypted_blob: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ..., auth_params: _Optional[str] = ..., sso_provider: _Optional[str] = ..., email: _Optional[str] = ..., username: _Optional[str] = ...) -> None: ...

class GetCloudProviderConfigRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class StartBrowserHandoffRequest(_message.Message):
    __slots__ = ("client_type", "username", "auth_intent")
    CLIENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    AUTH_INTENT_FIELD_NUMBER: _ClassVar[int]
    client_type: str
    username: str
    auth_intent: str
    def __init__(self, client_type: _Optional[str] = ..., username: _Optional[str] = ..., auth_intent: _Optional[str] = ...) -> None: ...

class StartBrowserHandoffResponse(_message.Message):
    __slots__ = ("session_list_entry",)
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ...) -> None: ...

class StartDesktopSSORequest(_message.Message):
    __slots__ = ("sso_provider",)
    SSO_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    sso_provider: str
    def __init__(self, sso_provider: _Optional[str] = ...) -> None: ...

class DesktopSSOLinkedResult(_message.Message):
    __slots__ = ("nonce", "account_id", "entity_id", "pem_private_key", "pin_wrapped", "username")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    PEM_PRIVATE_KEY_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    account_id: str
    entity_id: str
    pem_private_key: bytes
    pin_wrapped: bool
    username: str
    def __init__(self, nonce: _Optional[str] = ..., account_id: _Optional[str] = ..., entity_id: _Optional[str] = ..., pem_private_key: _Optional[bytes] = ..., pin_wrapped: _Optional[bool] = ..., username: _Optional[str] = ...) -> None: ...

class DesktopSSONewAccountResult(_message.Message):
    __slots__ = ("nonce", "sso_provider", "email")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    SSO_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    sso_provider: str
    email: str
    def __init__(self, nonce: _Optional[str] = ..., sso_provider: _Optional[str] = ..., email: _Optional[str] = ...) -> None: ...

class StartDesktopSSOResponse(_message.Message):
    __slots__ = ("linked", "new_account")
    LINKED_FIELD_NUMBER: _ClassVar[int]
    NEW_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    linked: DesktopSSOLinkedResult
    new_account: DesktopSSONewAccountResult
    def __init__(self, linked: _Optional[_Union[DesktopSSOLinkedResult, _Mapping]] = ..., new_account: _Optional[_Union[DesktopSSONewAccountResult, _Mapping]] = ...) -> None: ...

class StartDesktopSSOLinkRequest(_message.Message):
    __slots__ = ("sso_provider",)
    SSO_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    sso_provider: str
    def __init__(self, sso_provider: _Optional[str] = ...) -> None: ...

class StartDesktopSSOLinkResponse(_message.Message):
    __slots__ = ("sso_provider", "code")
    SSO_PROVIDER_FIELD_NUMBER: _ClassVar[int]
    CODE_FIELD_NUMBER: _ClassVar[int]
    sso_provider: str
    code: str
    def __init__(self, sso_provider: _Optional[str] = ..., code: _Optional[str] = ...) -> None: ...

class StartDesktopPasskeyReauthRequest(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class StartDesktopPasskeyReauthResponse(_message.Message):
    __slots__ = ("encrypted_blob", "prf_capable", "prf_salt", "auth_params", "pin_wrapped", "prf_output", "open_url")
    ENCRYPTED_BLOB_FIELD_NUMBER: _ClassVar[int]
    PRF_CAPABLE_FIELD_NUMBER: _ClassVar[int]
    PRF_SALT_FIELD_NUMBER: _ClassVar[int]
    AUTH_PARAMS_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    PRF_OUTPUT_FIELD_NUMBER: _ClassVar[int]
    OPEN_URL_FIELD_NUMBER: _ClassVar[int]
    encrypted_blob: str
    prf_capable: bool
    prf_salt: str
    auth_params: str
    pin_wrapped: bool
    prf_output: str
    open_url: str
    def __init__(self, encrypted_blob: _Optional[str] = ..., prf_capable: _Optional[bool] = ..., prf_salt: _Optional[str] = ..., auth_params: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ..., prf_output: _Optional[str] = ..., open_url: _Optional[str] = ...) -> None: ...

class ConfirmDesktopSSORequest(_message.Message):
    __slots__ = ("nonce", "username", "wrapped_entity_key", "entity_peer_id", "session_peer_id", "pin_wrapped")
    NONCE_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    WRAPPED_ENTITY_KEY_FIELD_NUMBER: _ClassVar[int]
    ENTITY_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    PIN_WRAPPED_FIELD_NUMBER: _ClassVar[int]
    nonce: str
    username: str
    wrapped_entity_key: str
    entity_peer_id: str
    session_peer_id: str
    pin_wrapped: bool
    def __init__(self, nonce: _Optional[str] = ..., username: _Optional[str] = ..., wrapped_entity_key: _Optional[str] = ..., entity_peer_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ..., pin_wrapped: _Optional[bool] = ...) -> None: ...

class ConfirmDesktopSSOResponse(_message.Message):
    __slots__ = ("account_id", "session_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    session_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ...) -> None: ...

class CloudProviderConfig(_message.Message):
    __slots__ = ("sso_base_url", "exchange_url", "confirm_url", "turnstile_site_key", "account_base_url", "public_base_url", "google_sso_enabled", "github_sso_enabled")
    SSO_BASE_URL_FIELD_NUMBER: _ClassVar[int]
    EXCHANGE_URL_FIELD_NUMBER: _ClassVar[int]
    CONFIRM_URL_FIELD_NUMBER: _ClassVar[int]
    TURNSTILE_SITE_KEY_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_BASE_URL_FIELD_NUMBER: _ClassVar[int]
    PUBLIC_BASE_URL_FIELD_NUMBER: _ClassVar[int]
    GOOGLE_SSO_ENABLED_FIELD_NUMBER: _ClassVar[int]
    GITHUB_SSO_ENABLED_FIELD_NUMBER: _ClassVar[int]
    sso_base_url: str
    exchange_url: str
    confirm_url: str
    turnstile_site_key: str
    account_base_url: str
    public_base_url: str
    google_sso_enabled: bool
    github_sso_enabled: bool
    def __init__(self, sso_base_url: _Optional[str] = ..., exchange_url: _Optional[str] = ..., confirm_url: _Optional[str] = ..., turnstile_site_key: _Optional[str] = ..., account_base_url: _Optional[str] = ..., public_base_url: _Optional[str] = ..., google_sso_enabled: _Optional[bool] = ..., github_sso_enabled: _Optional[bool] = ...) -> None: ...

class RequestRecoveryEmailRequest(_message.Message):
    __slots__ = ("email", "turnstile_token")
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    TURNSTILE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    email: str
    turnstile_token: str
    def __init__(self, email: _Optional[str] = ..., turnstile_token: _Optional[str] = ...) -> None: ...

class RequestRecoveryEmailResponse(_message.Message):
    __slots__ = ("sent",)
    SENT_FIELD_NUMBER: _ClassVar[int]
    sent: bool
    def __init__(self, sent: _Optional[bool] = ...) -> None: ...

class RecoverVerifyRequest(_message.Message):
    __slots__ = ("token",)
    TOKEN_FIELD_NUMBER: _ClassVar[int]
    token: str
    def __init__(self, token: _Optional[str] = ...) -> None: ...

class RecoverVerifyResponse(_message.Message):
    __slots__ = ("account_id", "entity_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    entity_id: str
    def __init__(self, account_id: _Optional[str] = ..., entity_id: _Optional[str] = ...) -> None: ...

class RecoverExecuteRequest(_message.Message):
    __slots__ = ("token", "username", "new_password", "remove_peer_id", "account_id")
    TOKEN_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    NEW_PASSWORD_FIELD_NUMBER: _ClassVar[int]
    REMOVE_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    token: str
    username: str
    new_password: str
    remove_peer_id: str
    account_id: str
    def __init__(self, token: _Optional[str] = ..., username: _Optional[str] = ..., new_password: _Optional[str] = ..., remove_peer_id: _Optional[str] = ..., account_id: _Optional[str] = ...) -> None: ...

class RecoverExecuteResponse(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class ReauthenticateSessionRequest(_message.Message):
    __slots__ = ("session_index", "password", "pem", "entity_id", "turnstile_token")
    SESSION_INDEX_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    PEM_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    TURNSTILE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    session_index: int
    password: PasswordCredential
    pem: PemCredential
    entity_id: str
    turnstile_token: str
    def __init__(self, session_index: _Optional[int] = ..., password: _Optional[_Union[PasswordCredential, _Mapping]] = ..., pem: _Optional[_Union[PemCredential, _Mapping]] = ..., entity_id: _Optional[str] = ..., turnstile_token: _Optional[str] = ...) -> None: ...

class ReauthenticateSessionResponse(_message.Message):
    __slots__ = ("account_status",)
    ACCOUNT_STATUS_FIELD_NUMBER: _ClassVar[int]
    account_status: _provider_pb2.ProviderAccountStatus
    def __init__(self, account_status: _Optional[_Union[_provider_pb2.ProviderAccountStatus, str]] = ...) -> None: ...

class ResetSessionRequest(_message.Message):
    __slots__ = ("session_idx", "credential")
    SESSION_IDX_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_FIELD_NUMBER: _ClassVar[int]
    session_idx: int
    credential: _session_pb2.EntityCredential
    def __init__(self, session_idx: _Optional[int] = ..., credential: _Optional[_Union[_session_pb2.EntityCredential, _Mapping]] = ...) -> None: ...

class ResetSessionResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CreateLinkedLocalSessionRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CreateLinkedLocalSessionResponse(_message.Message):
    __slots__ = ("session_list_entry",)
    SESSION_LIST_ENTRY_FIELD_NUMBER: _ClassVar[int]
    session_list_entry: _session_pb2.SessionListEntry
    def __init__(self, session_list_entry: _Optional[_Union[_session_pb2.SessionListEntry, _Mapping]] = ...) -> None: ...

class GetLinkedLocalSessionRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetLinkedLocalSessionResponse(_message.Message):
    __slots__ = ("found", "session_index")
    FOUND_FIELD_NUMBER: _ClassVar[int]
    SESSION_INDEX_FIELD_NUMBER: _ClassVar[int]
    found: bool
    session_index: int
    def __init__(self, found: _Optional[bool] = ..., session_index: _Optional[int] = ...) -> None: ...

class GetLinkedCloudSessionRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetLinkedCloudSessionResponse(_message.Message):
    __slots__ = ("found", "session_index", "local_session_empty")
    FOUND_FIELD_NUMBER: _ClassVar[int]
    SESSION_INDEX_FIELD_NUMBER: _ClassVar[int]
    LOCAL_SESSION_EMPTY_FIELD_NUMBER: _ClassVar[int]
    found: bool
    session_index: int
    local_session_empty: bool
    def __init__(self, found: _Optional[bool] = ..., session_index: _Optional[int] = ..., local_session_empty: _Optional[bool] = ...) -> None: ...

class EnrollForHandoffRequest(_message.Message):
    __slots__ = ("device_public_key", "session_nonce", "device_name")
    DEVICE_PUBLIC_KEY_FIELD_NUMBER: _ClassVar[int]
    SESSION_NONCE_FIELD_NUMBER: _ClassVar[int]
    DEVICE_NAME_FIELD_NUMBER: _ClassVar[int]
    device_public_key: bytes
    session_nonce: str
    device_name: str
    def __init__(self, device_public_key: _Optional[bytes] = ..., session_nonce: _Optional[str] = ..., device_name: _Optional[str] = ...) -> None: ...

class EnrollForHandoffResponse(_message.Message):
    __slots__ = ("account_id", "entity_id", "session_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    entity_id: str
    session_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., entity_id: _Optional[str] = ..., session_peer_id: _Optional[str] = ...) -> None: ...

class BillingAccountInfo(_message.Message):
    __slots__ = ("id", "status", "billing_interval", "past_due_since", "cancel_at", "current_period_end", "lifecycle_state", "delete_at", "lifecycle_updated_at", "deleted_at", "display_name")
    ID_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    BILLING_INTERVAL_FIELD_NUMBER: _ClassVar[int]
    PAST_DUE_SINCE_FIELD_NUMBER: _ClassVar[int]
    CANCEL_AT_FIELD_NUMBER: _ClassVar[int]
    CURRENT_PERIOD_END_FIELD_NUMBER: _ClassVar[int]
    LIFECYCLE_STATE_FIELD_NUMBER: _ClassVar[int]
    DELETE_AT_FIELD_NUMBER: _ClassVar[int]
    LIFECYCLE_UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    DELETED_AT_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    id: str
    status: BillingStatus
    billing_interval: BillingInterval
    past_due_since: int
    cancel_at: int
    current_period_end: int
    lifecycle_state: AccountLifecycleState
    delete_at: int
    lifecycle_updated_at: int
    deleted_at: int
    display_name: str
    def __init__(self, id: _Optional[str] = ..., status: _Optional[_Union[BillingStatus, str]] = ..., billing_interval: _Optional[_Union[BillingInterval, str]] = ..., past_due_since: _Optional[int] = ..., cancel_at: _Optional[int] = ..., current_period_end: _Optional[int] = ..., lifecycle_state: _Optional[_Union[AccountLifecycleState, str]] = ..., delete_at: _Optional[int] = ..., lifecycle_updated_at: _Optional[int] = ..., deleted_at: _Optional[int] = ..., display_name: _Optional[str] = ...) -> None: ...

class BillingUsageInfo(_message.Message):
    __slots__ = ("storage_bytes", "storage_baseline_bytes", "write_ops", "read_ops", "usage_metered_through_at", "overage_limit_cents", "accrued_overage_microdollars", "current_period_start", "current_period_end", "offer_version", "monthly_price_cents", "policy_version", "storage_microdollars_per_gib_month")
    STORAGE_BYTES_FIELD_NUMBER: _ClassVar[int]
    STORAGE_BASELINE_BYTES_FIELD_NUMBER: _ClassVar[int]
    WRITE_OPS_FIELD_NUMBER: _ClassVar[int]
    READ_OPS_FIELD_NUMBER: _ClassVar[int]
    USAGE_METERED_THROUGH_AT_FIELD_NUMBER: _ClassVar[int]
    OVERAGE_LIMIT_CENTS_FIELD_NUMBER: _ClassVar[int]
    ACCRUED_OVERAGE_MICRODOLLARS_FIELD_NUMBER: _ClassVar[int]
    CURRENT_PERIOD_START_FIELD_NUMBER: _ClassVar[int]
    CURRENT_PERIOD_END_FIELD_NUMBER: _ClassVar[int]
    OFFER_VERSION_FIELD_NUMBER: _ClassVar[int]
    MONTHLY_PRICE_CENTS_FIELD_NUMBER: _ClassVar[int]
    POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    STORAGE_MICRODOLLARS_PER_GIB_MONTH_FIELD_NUMBER: _ClassVar[int]
    storage_bytes: float
    storage_baseline_bytes: float
    write_ops: int
    read_ops: int
    usage_metered_through_at: int
    overage_limit_cents: int
    accrued_overage_microdollars: int
    current_period_start: int
    current_period_end: int
    offer_version: str
    monthly_price_cents: int
    policy_version: str
    storage_microdollars_per_gib_month: int
    def __init__(self, storage_bytes: _Optional[float] = ..., storage_baseline_bytes: _Optional[float] = ..., write_ops: _Optional[int] = ..., read_ops: _Optional[int] = ..., usage_metered_through_at: _Optional[int] = ..., overage_limit_cents: _Optional[int] = ..., accrued_overage_microdollars: _Optional[int] = ..., current_period_start: _Optional[int] = ..., current_period_end: _Optional[int] = ..., offer_version: _Optional[str] = ..., monthly_price_cents: _Optional[int] = ..., policy_version: _Optional[str] = ..., storage_microdollars_per_gib_month: _Optional[int] = ...) -> None: ...

class BillingConsent(_message.Message):
    __slots__ = ("offer_version", "policy_version", "renewal_accepted", "overage_limit_cents", "overage_accepted")
    OFFER_VERSION_FIELD_NUMBER: _ClassVar[int]
    POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    RENEWAL_ACCEPTED_FIELD_NUMBER: _ClassVar[int]
    OVERAGE_LIMIT_CENTS_FIELD_NUMBER: _ClassVar[int]
    OVERAGE_ACCEPTED_FIELD_NUMBER: _ClassVar[int]
    offer_version: str
    policy_version: str
    renewal_accepted: bool
    overage_limit_cents: int
    overage_accepted: bool
    def __init__(self, offer_version: _Optional[str] = ..., policy_version: _Optional[str] = ..., renewal_accepted: _Optional[bool] = ..., overage_limit_cents: _Optional[int] = ..., overage_accepted: _Optional[bool] = ...) -> None: ...

class CreateCheckoutSessionRequest(_message.Message):
    __slots__ = ("success_url", "cancel_url", "billing_interval", "billing_account_id", "consent")
    SUCCESS_URL_FIELD_NUMBER: _ClassVar[int]
    CANCEL_URL_FIELD_NUMBER: _ClassVar[int]
    BILLING_INTERVAL_FIELD_NUMBER: _ClassVar[int]
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    CONSENT_FIELD_NUMBER: _ClassVar[int]
    success_url: str
    cancel_url: str
    billing_interval: BillingInterval
    billing_account_id: str
    consent: BillingConsent
    def __init__(self, success_url: _Optional[str] = ..., cancel_url: _Optional[str] = ..., billing_interval: _Optional[_Union[BillingInterval, str]] = ..., billing_account_id: _Optional[str] = ..., consent: _Optional[_Union[BillingConsent, _Mapping]] = ...) -> None: ...

class CreateCheckoutSessionResponse(_message.Message):
    __slots__ = ("checkout_url", "ws_ticket", "status")
    CHECKOUT_URL_FIELD_NUMBER: _ClassVar[int]
    WS_TICKET_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    checkout_url: str
    ws_ticket: str
    status: CheckoutStatus
    def __init__(self, checkout_url: _Optional[str] = ..., ws_ticket: _Optional[str] = ..., status: _Optional[_Union[CheckoutStatus, str]] = ...) -> None: ...

class CancelCheckoutSessionRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CancelCheckoutSessionResponse(_message.Message):
    __slots__ = ("status",)
    STATUS_FIELD_NUMBER: _ClassVar[int]
    status: CheckoutStatus
    def __init__(self, status: _Optional[_Union[CheckoutStatus, str]] = ...) -> None: ...

class GetSubscriptionStatusRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetSubscriptionStatusResponse(_message.Message):
    __slots__ = ("subscription_status", "cancel_at")
    SUBSCRIPTION_STATUS_FIELD_NUMBER: _ClassVar[int]
    CANCEL_AT_FIELD_NUMBER: _ClassVar[int]
    subscription_status: BillingStatus
    cancel_at: int
    def __init__(self, subscription_status: _Optional[_Union[BillingStatus, str]] = ..., cancel_at: _Optional[int] = ...) -> None: ...

class WatchSubscriptionStatusRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class WatchSubscriptionStatusResponse(_message.Message):
    __slots__ = ("billing_account",)
    BILLING_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    billing_account: BillingAccountInfo
    def __init__(self, billing_account: _Optional[_Union[BillingAccountInfo, _Mapping]] = ...) -> None: ...

class WatchBillingStateRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class WatchBillingStateResponse(_message.Message):
    __slots__ = ("billing_account", "usage")
    BILLING_ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    USAGE_FIELD_NUMBER: _ClassVar[int]
    billing_account: BillingAccountInfo
    usage: BillingUsageInfo
    def __init__(self, billing_account: _Optional[_Union[BillingAccountInfo, _Mapping]] = ..., usage: _Optional[_Union[BillingUsageInfo, _Mapping]] = ...) -> None: ...

class WatchCheckoutStatusRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class WatchCheckoutStatusResponse(_message.Message):
    __slots__ = ("status",)
    STATUS_FIELD_NUMBER: _ClassVar[int]
    status: CheckoutStatus
    def __init__(self, status: _Optional[_Union[CheckoutStatus, str]] = ...) -> None: ...

class WatchOnboardingStatusRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class WatchOnboardingStatusResponse(_message.Message):
    __slots__ = ("has_subscription", "subscription_status", "has_linked_local", "linked_local_session_index", "linked_local_has_content", "has_linked_cloud", "linked_cloud_session_index", "checkout_in_progress", "cancel_at", "email_verified", "lifecycle_state", "delete_at", "lifecycle_updated_at", "deleted_at", "account_status", "managed_ba_count", "managed_active_ba_count", "managed_no_subscription_ba_count", "billing_summary_loaded", "self_enrollment_gate_state", "session_self_enrollment_generation_key", "session_self_enrollment_count")
    HAS_SUBSCRIPTION_FIELD_NUMBER: _ClassVar[int]
    SUBSCRIPTION_STATUS_FIELD_NUMBER: _ClassVar[int]
    HAS_LINKED_LOCAL_FIELD_NUMBER: _ClassVar[int]
    LINKED_LOCAL_SESSION_INDEX_FIELD_NUMBER: _ClassVar[int]
    LINKED_LOCAL_HAS_CONTENT_FIELD_NUMBER: _ClassVar[int]
    HAS_LINKED_CLOUD_FIELD_NUMBER: _ClassVar[int]
    LINKED_CLOUD_SESSION_INDEX_FIELD_NUMBER: _ClassVar[int]
    CHECKOUT_IN_PROGRESS_FIELD_NUMBER: _ClassVar[int]
    CANCEL_AT_FIELD_NUMBER: _ClassVar[int]
    EMAIL_VERIFIED_FIELD_NUMBER: _ClassVar[int]
    LIFECYCLE_STATE_FIELD_NUMBER: _ClassVar[int]
    DELETE_AT_FIELD_NUMBER: _ClassVar[int]
    LIFECYCLE_UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    DELETED_AT_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_STATUS_FIELD_NUMBER: _ClassVar[int]
    MANAGED_BA_COUNT_FIELD_NUMBER: _ClassVar[int]
    MANAGED_ACTIVE_BA_COUNT_FIELD_NUMBER: _ClassVar[int]
    MANAGED_NO_SUBSCRIPTION_BA_COUNT_FIELD_NUMBER: _ClassVar[int]
    BILLING_SUMMARY_LOADED_FIELD_NUMBER: _ClassVar[int]
    SELF_ENROLLMENT_GATE_STATE_FIELD_NUMBER: _ClassVar[int]
    SESSION_SELF_ENROLLMENT_GENERATION_KEY_FIELD_NUMBER: _ClassVar[int]
    SESSION_SELF_ENROLLMENT_COUNT_FIELD_NUMBER: _ClassVar[int]
    has_subscription: bool
    subscription_status: BillingStatus
    has_linked_local: bool
    linked_local_session_index: int
    linked_local_has_content: bool
    has_linked_cloud: bool
    linked_cloud_session_index: int
    checkout_in_progress: bool
    cancel_at: int
    email_verified: bool
    lifecycle_state: AccountLifecycleState
    delete_at: int
    lifecycle_updated_at: int
    deleted_at: int
    account_status: _provider_pb2.ProviderAccountStatus
    managed_ba_count: int
    managed_active_ba_count: int
    managed_no_subscription_ba_count: int
    billing_summary_loaded: bool
    self_enrollment_gate_state: SelfEnrollmentGateState
    session_self_enrollment_generation_key: str
    session_self_enrollment_count: int
    def __init__(self, has_subscription: _Optional[bool] = ..., subscription_status: _Optional[_Union[BillingStatus, str]] = ..., has_linked_local: _Optional[bool] = ..., linked_local_session_index: _Optional[int] = ..., linked_local_has_content: _Optional[bool] = ..., has_linked_cloud: _Optional[bool] = ..., linked_cloud_session_index: _Optional[int] = ..., checkout_in_progress: _Optional[bool] = ..., cancel_at: _Optional[int] = ..., email_verified: _Optional[bool] = ..., lifecycle_state: _Optional[_Union[AccountLifecycleState, str]] = ..., delete_at: _Optional[int] = ..., lifecycle_updated_at: _Optional[int] = ..., deleted_at: _Optional[int] = ..., account_status: _Optional[_Union[_provider_pb2.ProviderAccountStatus, str]] = ..., managed_ba_count: _Optional[int] = ..., managed_active_ba_count: _Optional[int] = ..., managed_no_subscription_ba_count: _Optional[int] = ..., billing_summary_loaded: _Optional[bool] = ..., self_enrollment_gate_state: _Optional[_Union[SelfEnrollmentGateState, str]] = ..., session_self_enrollment_generation_key: _Optional[str] = ..., session_self_enrollment_count: _Optional[int] = ...) -> None: ...

class UnlinkLocalSessionRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class UnlinkLocalSessionResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class OrganizationInfo(_message.Message):
    __slots__ = ("id", "display_name", "role", "billing_account_id", "space_ids")
    ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    SPACE_IDS_FIELD_NUMBER: _ClassVar[int]
    id: str
    display_name: str
    role: str
    billing_account_id: str
    space_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, id: _Optional[str] = ..., display_name: _Optional[str] = ..., role: _Optional[str] = ..., billing_account_id: _Optional[str] = ..., space_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class WatchOrganizationsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class WatchOrganizationsResponse(_message.Message):
    __slots__ = ("organizations",)
    ORGANIZATIONS_FIELD_NUMBER: _ClassVar[int]
    organizations: _containers.RepeatedCompositeFieldContainer[OrganizationInfo]
    def __init__(self, organizations: _Optional[_Iterable[_Union[OrganizationInfo, _Mapping]]] = ...) -> None: ...

class ListOrganizationsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListOrganizationsResponse(_message.Message):
    __slots__ = ("organizations",)
    ORGANIZATIONS_FIELD_NUMBER: _ClassVar[int]
    organizations: _containers.RepeatedCompositeFieldContainer[OrganizationInfo]
    def __init__(self, organizations: _Optional[_Iterable[_Union[OrganizationInfo, _Mapping]]] = ...) -> None: ...

class GetSpaceMetadataRequest(_message.Message):
    __slots__ = ("shared_object_id",)
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    def __init__(self, shared_object_id: _Optional[str] = ...) -> None: ...

class GetSpaceMetadataResponse(_message.Message):
    __slots__ = ("owner_type", "display_name", "object_type", "owner_id")
    OWNER_TYPE_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    OBJECT_TYPE_FIELD_NUMBER: _ClassVar[int]
    OWNER_ID_FIELD_NUMBER: _ClassVar[int]
    owner_type: str
    display_name: str
    object_type: str
    owner_id: str
    def __init__(self, owner_type: _Optional[str] = ..., display_name: _Optional[str] = ..., object_type: _Optional[str] = ..., owner_id: _Optional[str] = ...) -> None: ...

class CreateOrganizationRequest(_message.Message):
    __slots__ = ("display_name",)
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    display_name: str
    def __init__(self, display_name: _Optional[str] = ...) -> None: ...

class CreateOrganizationResponse(_message.Message):
    __slots__ = ("organization",)
    ORGANIZATION_FIELD_NUMBER: _ClassVar[int]
    organization: OrganizationInfo
    def __init__(self, organization: _Optional[_Union[OrganizationInfo, _Mapping]] = ...) -> None: ...

class OrgInviteInfo(_message.Message):
    __slots__ = ("id", "type", "token", "uses", "max_uses", "expires_at")
    ID_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    TOKEN_FIELD_NUMBER: _ClassVar[int]
    USES_FIELD_NUMBER: _ClassVar[int]
    MAX_USES_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    id: str
    type: str
    token: str
    uses: int
    max_uses: int
    expires_at: int
    def __init__(self, id: _Optional[str] = ..., type: _Optional[str] = ..., token: _Optional[str] = ..., uses: _Optional[int] = ..., max_uses: _Optional[int] = ..., expires_at: _Optional[int] = ...) -> None: ...

class ResolveUsernameRequest(_message.Message):
    __slots__ = ("username", "purpose", "space_id", "org_id")
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    PURPOSE_FIELD_NUMBER: _ClassVar[int]
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    username: str
    purpose: TargetedInvitePurpose
    space_id: str
    org_id: str
    def __init__(self, username: _Optional[str] = ..., purpose: _Optional[_Union[TargetedInvitePurpose, str]] = ..., space_id: _Optional[str] = ..., org_id: _Optional[str] = ...) -> None: ...

class ResolveUsernameResponse(_message.Message):
    __slots__ = ("found", "account_id", "entity_id", "domain_id", "relationship", "can_invite", "entity_uuid", "account_epoch")
    FOUND_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    DOMAIN_ID_FIELD_NUMBER: _ClassVar[int]
    RELATIONSHIP_FIELD_NUMBER: _ClassVar[int]
    CAN_INVITE_FIELD_NUMBER: _ClassVar[int]
    ENTITY_UUID_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_EPOCH_FIELD_NUMBER: _ClassVar[int]
    found: bool
    account_id: str
    entity_id: str
    domain_id: str
    relationship: str
    can_invite: bool
    entity_uuid: str
    account_epoch: int
    def __init__(self, found: _Optional[bool] = ..., account_id: _Optional[str] = ..., entity_id: _Optional[str] = ..., domain_id: _Optional[str] = ..., relationship: _Optional[str] = ..., can_invite: _Optional[bool] = ..., entity_uuid: _Optional[str] = ..., account_epoch: _Optional[int] = ...) -> None: ...

class TargetedInvitationEnvelope(_message.Message):
    __slots__ = ("schema_version", "purpose", "context_id", "actor_account_id", "actor_entity_uuid", "actor_account_epoch", "signer_peer_id", "target_account_id", "target_entity_id", "target_entity_uuid", "target_account_epoch", "role", "expires_at", "nonce", "payload", "signature")
    SCHEMA_VERSION_FIELD_NUMBER: _ClassVar[int]
    PURPOSE_FIELD_NUMBER: _ClassVar[int]
    CONTEXT_ID_FIELD_NUMBER: _ClassVar[int]
    ACTOR_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ACTOR_ENTITY_UUID_FIELD_NUMBER: _ClassVar[int]
    ACTOR_ACCOUNT_EPOCH_FIELD_NUMBER: _ClassVar[int]
    SIGNER_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ENTITY_UUID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ACCOUNT_EPOCH_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    schema_version: int
    purpose: TargetedInvitePurpose
    context_id: str
    actor_account_id: str
    actor_entity_uuid: str
    actor_account_epoch: int
    signer_peer_id: str
    target_account_id: str
    target_entity_id: str
    target_entity_uuid: str
    target_account_epoch: int
    role: str
    expires_at: int
    nonce: bytes
    payload: bytes
    signature: bytes
    def __init__(self, schema_version: _Optional[int] = ..., purpose: _Optional[_Union[TargetedInvitePurpose, str]] = ..., context_id: _Optional[str] = ..., actor_account_id: _Optional[str] = ..., actor_entity_uuid: _Optional[str] = ..., actor_account_epoch: _Optional[int] = ..., signer_peer_id: _Optional[str] = ..., target_account_id: _Optional[str] = ..., target_entity_id: _Optional[str] = ..., target_entity_uuid: _Optional[str] = ..., target_account_epoch: _Optional[int] = ..., role: _Optional[str] = ..., expires_at: _Optional[int] = ..., nonce: _Optional[bytes] = ..., payload: _Optional[bytes] = ..., signature: _Optional[bytes] = ...) -> None: ...

class TargetedInvitationInfo(_message.Message):
    __slots__ = ("id", "actor_account_id", "target_account_id", "target_entity_id", "target_entity_uuid", "target_account_epoch", "purpose", "context_id", "role", "status", "envelope_hash", "envelope", "created_at", "updated_at", "expires_at")
    ID_FIELD_NUMBER: _ClassVar[int]
    ACTOR_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ENTITY_UUID_FIELD_NUMBER: _ClassVar[int]
    TARGET_ACCOUNT_EPOCH_FIELD_NUMBER: _ClassVar[int]
    PURPOSE_FIELD_NUMBER: _ClassVar[int]
    CONTEXT_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_HASH_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    id: str
    actor_account_id: str
    target_account_id: str
    target_entity_id: str
    target_entity_uuid: str
    target_account_epoch: int
    purpose: TargetedInvitePurpose
    context_id: str
    role: str
    status: str
    envelope_hash: str
    envelope: TargetedInvitationEnvelope
    created_at: int
    updated_at: int
    expires_at: int
    def __init__(self, id: _Optional[str] = ..., actor_account_id: _Optional[str] = ..., target_account_id: _Optional[str] = ..., target_entity_id: _Optional[str] = ..., target_entity_uuid: _Optional[str] = ..., target_account_epoch: _Optional[int] = ..., purpose: _Optional[_Union[TargetedInvitePurpose, str]] = ..., context_id: _Optional[str] = ..., role: _Optional[str] = ..., status: _Optional[str] = ..., envelope_hash: _Optional[str] = ..., envelope: _Optional[_Union[TargetedInvitationEnvelope, _Mapping]] = ..., created_at: _Optional[int] = ..., updated_at: _Optional[int] = ..., expires_at: _Optional[int] = ...) -> None: ...

class CreateTargetedInvitationRequest(_message.Message):
    __slots__ = ("target_account_id", "purpose", "space_id", "org_id", "role", "expires_at", "envelope")
    TARGET_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    PURPOSE_FIELD_NUMBER: _ClassVar[int]
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_FIELD_NUMBER: _ClassVar[int]
    target_account_id: str
    purpose: TargetedInvitePurpose
    space_id: str
    org_id: str
    role: str
    expires_at: int
    envelope: TargetedInvitationEnvelope
    def __init__(self, target_account_id: _Optional[str] = ..., purpose: _Optional[_Union[TargetedInvitePurpose, str]] = ..., space_id: _Optional[str] = ..., org_id: _Optional[str] = ..., role: _Optional[str] = ..., expires_at: _Optional[int] = ..., envelope: _Optional[_Union[TargetedInvitationEnvelope, _Mapping]] = ...) -> None: ...

class CreateTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class CreateSpaceTargetedInvitationByUsernameRequest(_message.Message):
    __slots__ = ("username", "space_id", "role", "expires_at")
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    username: str
    space_id: str
    role: str
    expires_at: int
    def __init__(self, username: _Optional[str] = ..., space_id: _Optional[str] = ..., role: _Optional[str] = ..., expires_at: _Optional[int] = ...) -> None: ...

class CreateSpaceTargetedInvitationByUsernameResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class AcceptSpaceTargetedInvitationRequest(_message.Message):
    __slots__ = ("id",)
    ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    def __init__(self, id: _Optional[str] = ...) -> None: ...

class AcceptSpaceTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation", "shared_object_id", "join_result")
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    JOIN_RESULT_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    shared_object_id: str
    join_result: str
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ..., shared_object_id: _Optional[str] = ..., join_result: _Optional[str] = ...) -> None: ...

class CreateOrganizationTargetedInvitationByUsernameRequest(_message.Message):
    __slots__ = ("username", "org_id", "role", "expires_at")
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    username: str
    org_id: str
    role: str
    expires_at: int
    def __init__(self, username: _Optional[str] = ..., org_id: _Optional[str] = ..., role: _Optional[str] = ..., expires_at: _Optional[int] = ...) -> None: ...

class CreateOrganizationTargetedInvitationByUsernameResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class AcceptOrganizationTargetedInvitationRequest(_message.Message):
    __slots__ = ("id",)
    ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    def __init__(self, id: _Optional[str] = ...) -> None: ...

class AcceptOrganizationTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation", "organization")
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    ORGANIZATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    organization: OrganizationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ..., organization: _Optional[_Union[OrganizationInfo, _Mapping]] = ...) -> None: ...

class ListTargetedInvitationsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListTargetedInvitationsResponse(_message.Message):
    __slots__ = ("invitations",)
    INVITATIONS_FIELD_NUMBER: _ClassVar[int]
    invitations: _containers.RepeatedCompositeFieldContainer[TargetedInvitationInfo]
    def __init__(self, invitations: _Optional[_Iterable[_Union[TargetedInvitationInfo, _Mapping]]] = ...) -> None: ...

class GetTargetedInvitationRequest(_message.Message):
    __slots__ = ("id",)
    ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    def __init__(self, id: _Optional[str] = ...) -> None: ...

class GetTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class RevokeTargetedInvitationRequest(_message.Message):
    __slots__ = ("id",)
    ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    def __init__(self, id: _Optional[str] = ...) -> None: ...

class RevokeTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class ProcessTargetedInvitationRequest(_message.Message):
    __slots__ = ("id", "action")
    ID_FIELD_NUMBER: _ClassVar[int]
    ACTION_FIELD_NUMBER: _ClassVar[int]
    id: str
    action: str
    def __init__(self, id: _Optional[str] = ..., action: _Optional[str] = ...) -> None: ...

class ProcessTargetedInvitationResponse(_message.Message):
    __slots__ = ("invitation",)
    INVITATION_FIELD_NUMBER: _ClassVar[int]
    invitation: TargetedInvitationInfo
    def __init__(self, invitation: _Optional[_Union[TargetedInvitationInfo, _Mapping]] = ...) -> None: ...

class CreateOrgInviteRequest(_message.Message):
    __slots__ = ("org_id", "type", "max_uses", "expires_at", "email")
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    MAX_USES_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    type: str
    max_uses: int
    expires_at: int
    email: str
    def __init__(self, org_id: _Optional[str] = ..., type: _Optional[str] = ..., max_uses: _Optional[int] = ..., expires_at: _Optional[int] = ..., email: _Optional[str] = ...) -> None: ...

class CreateOrgInviteResponse(_message.Message):
    __slots__ = ("invite",)
    INVITE_FIELD_NUMBER: _ClassVar[int]
    invite: OrgInviteInfo
    def __init__(self, invite: _Optional[_Union[OrgInviteInfo, _Mapping]] = ...) -> None: ...

class JoinOrganizationRequest(_message.Message):
    __slots__ = ("token",)
    TOKEN_FIELD_NUMBER: _ClassVar[int]
    token: str
    def __init__(self, token: _Optional[str] = ...) -> None: ...

class JoinOrganizationResponse(_message.Message):
    __slots__ = ("organization",)
    ORGANIZATION_FIELD_NUMBER: _ClassVar[int]
    organization: OrganizationInfo
    def __init__(self, organization: _Optional[_Union[OrganizationInfo, _Mapping]] = ...) -> None: ...

class UpdateOrganizationRequest(_message.Message):
    __slots__ = ("org_id", "display_name")
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    display_name: str
    def __init__(self, org_id: _Optional[str] = ..., display_name: _Optional[str] = ...) -> None: ...

class UpdateOrganizationResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DeleteOrganizationRequest(_message.Message):
    __slots__ = ("org_id",)
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    def __init__(self, org_id: _Optional[str] = ...) -> None: ...

class DeleteOrganizationResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetOrganizationRequest(_message.Message):
    __slots__ = ("org_id",)
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    def __init__(self, org_id: _Optional[str] = ...) -> None: ...

class WatchOrganizationStateRequest(_message.Message):
    __slots__ = ("org_id",)
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    def __init__(self, org_id: _Optional[str] = ...) -> None: ...

class OrgMemberInfo(_message.Message):
    __slots__ = ("id", "subject_id", "role_id", "created_at", "entity_id")
    ID_FIELD_NUMBER: _ClassVar[int]
    SUBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_ID_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    subject_id: str
    role_id: str
    created_at: int
    entity_id: str
    def __init__(self, id: _Optional[str] = ..., subject_id: _Optional[str] = ..., role_id: _Optional[str] = ..., created_at: _Optional[int] = ..., entity_id: _Optional[str] = ...) -> None: ...

class OrgSpaceInfo(_message.Message):
    __slots__ = ("id", "display_name", "object_type")
    ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    OBJECT_TYPE_FIELD_NUMBER: _ClassVar[int]
    id: str
    display_name: str
    object_type: str
    def __init__(self, id: _Optional[str] = ..., display_name: _Optional[str] = ..., object_type: _Optional[str] = ...) -> None: ...

class SharedObjectMutationPermission(_message.Message):
    __slots__ = ("can_repair", "can_reinitialize", "disabled_reason")
    CAN_REPAIR_FIELD_NUMBER: _ClassVar[int]
    CAN_REINITIALIZE_FIELD_NUMBER: _ClassVar[int]
    DISABLED_REASON_FIELD_NUMBER: _ClassVar[int]
    can_repair: bool
    can_reinitialize: bool
    disabled_reason: str
    def __init__(self, can_repair: _Optional[bool] = ..., can_reinitialize: _Optional[bool] = ..., disabled_reason: _Optional[str] = ...) -> None: ...

class OrganizationRootStateInfo(_message.Message):
    __slots__ = ("shared_object_id", "health", "mutation_permission")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    HEALTH_FIELD_NUMBER: _ClassVar[int]
    MUTATION_PERMISSION_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    health: _sobject_pb2.SharedObjectHealth
    mutation_permission: SharedObjectMutationPermission
    def __init__(self, shared_object_id: _Optional[str] = ..., health: _Optional[_Union[_sobject_pb2.SharedObjectHealth, _Mapping]] = ..., mutation_permission: _Optional[_Union[SharedObjectMutationPermission, _Mapping]] = ...) -> None: ...

class GetOrganizationResponse(_message.Message):
    __slots__ = ("organization", "members", "spaces", "root_state")
    ORGANIZATION_FIELD_NUMBER: _ClassVar[int]
    MEMBERS_FIELD_NUMBER: _ClassVar[int]
    SPACES_FIELD_NUMBER: _ClassVar[int]
    ROOT_STATE_FIELD_NUMBER: _ClassVar[int]
    organization: OrganizationInfo
    members: _containers.RepeatedCompositeFieldContainer[OrgMemberInfo]
    spaces: _containers.RepeatedCompositeFieldContainer[OrgSpaceInfo]
    root_state: OrganizationRootStateInfo
    def __init__(self, organization: _Optional[_Union[OrganizationInfo, _Mapping]] = ..., members: _Optional[_Iterable[_Union[OrgMemberInfo, _Mapping]]] = ..., spaces: _Optional[_Iterable[_Union[OrgSpaceInfo, _Mapping]]] = ..., root_state: _Optional[_Union[OrganizationRootStateInfo, _Mapping]] = ...) -> None: ...

class WatchOrganizationStateResponse(_message.Message):
    __slots__ = ("organization", "members", "spaces", "invites", "root_state")
    ORGANIZATION_FIELD_NUMBER: _ClassVar[int]
    MEMBERS_FIELD_NUMBER: _ClassVar[int]
    SPACES_FIELD_NUMBER: _ClassVar[int]
    INVITES_FIELD_NUMBER: _ClassVar[int]
    ROOT_STATE_FIELD_NUMBER: _ClassVar[int]
    organization: OrganizationInfo
    members: _containers.RepeatedCompositeFieldContainer[OrgMemberInfo]
    spaces: _containers.RepeatedCompositeFieldContainer[OrgSpaceInfo]
    invites: _containers.RepeatedCompositeFieldContainer[OrgInviteInfo]
    root_state: OrganizationRootStateInfo
    def __init__(self, organization: _Optional[_Union[OrganizationInfo, _Mapping]] = ..., members: _Optional[_Iterable[_Union[OrgMemberInfo, _Mapping]]] = ..., spaces: _Optional[_Iterable[_Union[OrgSpaceInfo, _Mapping]]] = ..., invites: _Optional[_Iterable[_Union[OrgInviteInfo, _Mapping]]] = ..., root_state: _Optional[_Union[OrganizationRootStateInfo, _Mapping]] = ...) -> None: ...

class RepairSharedObjectRequest(_message.Message):
    __slots__ = ("shared_object_id",)
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    def __init__(self, shared_object_id: _Optional[str] = ...) -> None: ...

class RepairSharedObjectResponse(_message.Message):
    __slots__ = ("credential_required",)
    CREDENTIAL_REQUIRED_FIELD_NUMBER: _ClassVar[int]
    credential_required: bool
    def __init__(self, credential_required: _Optional[bool] = ...) -> None: ...

class RetrySharedObjectConfigChangeRequest(_message.Message):
    __slots__ = ("shared_object_id",)
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    def __init__(self, shared_object_id: _Optional[str] = ...) -> None: ...

class RetrySharedObjectConfigChangeResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class PublicOriginLink(_message.Message):
    __slots__ = ("endpoint", "region", "bucket", "access_key_id", "secret_access_key", "public_base_url")
    ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    REGION_FIELD_NUMBER: _ClassVar[int]
    BUCKET_FIELD_NUMBER: _ClassVar[int]
    ACCESS_KEY_ID_FIELD_NUMBER: _ClassVar[int]
    SECRET_ACCESS_KEY_FIELD_NUMBER: _ClassVar[int]
    PUBLIC_BASE_URL_FIELD_NUMBER: _ClassVar[int]
    endpoint: str
    region: str
    bucket: str
    access_key_id: str
    secret_access_key: str
    public_base_url: str
    def __init__(self, endpoint: _Optional[str] = ..., region: _Optional[str] = ..., bucket: _Optional[str] = ..., access_key_id: _Optional[str] = ..., secret_access_key: _Optional[str] = ..., public_base_url: _Optional[str] = ...) -> None: ...

class PublicOriginStatus(_message.Message):
    __slots__ = ("state", "endpoint", "bucket", "public_base_url", "packs_copied", "packs_total", "hosted_copies", "copy_error")
    STATE_FIELD_NUMBER: _ClassVar[int]
    ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    BUCKET_FIELD_NUMBER: _ClassVar[int]
    PUBLIC_BASE_URL_FIELD_NUMBER: _ClassVar[int]
    PACKS_COPIED_FIELD_NUMBER: _ClassVar[int]
    PACKS_TOTAL_FIELD_NUMBER: _ClassVar[int]
    HOSTED_COPIES_FIELD_NUMBER: _ClassVar[int]
    COPY_ERROR_FIELD_NUMBER: _ClassVar[int]
    state: PublicOriginState
    endpoint: str
    bucket: str
    public_base_url: str
    packs_copied: int
    packs_total: int
    hosted_copies: bool
    copy_error: str
    def __init__(self, state: _Optional[_Union[PublicOriginState, str]] = ..., endpoint: _Optional[str] = ..., bucket: _Optional[str] = ..., public_base_url: _Optional[str] = ..., packs_copied: _Optional[int] = ..., packs_total: _Optional[int] = ..., hosted_copies: _Optional[bool] = ..., copy_error: _Optional[str] = ...) -> None: ...

class SetSpacePublicReadRequest(_message.Message):
    __slots__ = ("space_id",)
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    def __init__(self, space_id: _Optional[str] = ...) -> None: ...

class SetSpacePublicReadResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ReinitializeSharedObjectRequest(_message.Message):
    __slots__ = ("shared_object_id",)
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    def __init__(self, shared_object_id: _Optional[str] = ...) -> None: ...

class ReinitializeSharedObjectResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListOrgInvitesRequest(_message.Message):
    __slots__ = ("org_id",)
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    def __init__(self, org_id: _Optional[str] = ...) -> None: ...

class ListOrgInvitesResponse(_message.Message):
    __slots__ = ("invites",)
    INVITES_FIELD_NUMBER: _ClassVar[int]
    invites: _containers.RepeatedCompositeFieldContainer[OrgInviteInfo]
    def __init__(self, invites: _Optional[_Iterable[_Union[OrgInviteInfo, _Mapping]]] = ...) -> None: ...

class RevokeOrgInviteRequest(_message.Message):
    __slots__ = ("org_id", "invite_id")
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    invite_id: str
    def __init__(self, org_id: _Optional[str] = ..., invite_id: _Optional[str] = ...) -> None: ...

class RevokeOrgInviteResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class LeaveOrganizationRequest(_message.Message):
    __slots__ = ("org_id",)
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    def __init__(self, org_id: _Optional[str] = ...) -> None: ...

class LeaveOrganizationResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class RemoveOrgMemberRequest(_message.Message):
    __slots__ = ("org_id", "member_id")
    ORG_ID_FIELD_NUMBER: _ClassVar[int]
    MEMBER_ID_FIELD_NUMBER: _ClassVar[int]
    org_id: str
    member_id: str
    def __init__(self, org_id: _Optional[str] = ..., member_id: _Optional[str] = ...) -> None: ...

class RemoveOrgMemberResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class TransferResourceRequest(_message.Message):
    __slots__ = ("resource_id", "new_owner_type", "new_owner_id")
    RESOURCE_ID_FIELD_NUMBER: _ClassVar[int]
    NEW_OWNER_TYPE_FIELD_NUMBER: _ClassVar[int]
    NEW_OWNER_ID_FIELD_NUMBER: _ClassVar[int]
    resource_id: str
    new_owner_type: str
    new_owner_id: str
    def __init__(self, resource_id: _Optional[str] = ..., new_owner_type: _Optional[str] = ..., new_owner_id: _Optional[str] = ...) -> None: ...

class TransferResourceResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class AssignBillingAccountRequest(_message.Message):
    __slots__ = ("billing_account_id", "target_owner_type", "target_owner_id")
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_OWNER_TYPE_FIELD_NUMBER: _ClassVar[int]
    TARGET_OWNER_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    target_owner_type: str
    target_owner_id: str
    def __init__(self, billing_account_id: _Optional[str] = ..., target_owner_type: _Optional[str] = ..., target_owner_id: _Optional[str] = ...) -> None: ...

class AssignBillingAccountResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DetachBillingAccountRequest(_message.Message):
    __slots__ = ("target_owner_type", "target_owner_id")
    TARGET_OWNER_TYPE_FIELD_NUMBER: _ClassVar[int]
    TARGET_OWNER_ID_FIELD_NUMBER: _ClassVar[int]
    target_owner_type: str
    target_owner_id: str
    def __init__(self, target_owner_type: _Optional[str] = ..., target_owner_id: _Optional[str] = ...) -> None: ...

class DetachBillingAccountResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ManagedBillingAccount(_message.Message):
    __slots__ = ("id", "stripe_customer_id", "subscription_status", "lifecycle_state", "created_at", "updated_at", "assignees", "display_name")
    ID_FIELD_NUMBER: _ClassVar[int]
    STRIPE_CUSTOMER_ID_FIELD_NUMBER: _ClassVar[int]
    SUBSCRIPTION_STATUS_FIELD_NUMBER: _ClassVar[int]
    LIFECYCLE_STATE_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    ASSIGNEES_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    id: str
    stripe_customer_id: str
    subscription_status: BillingStatus
    lifecycle_state: AccountLifecycleState
    created_at: int
    updated_at: int
    assignees: _containers.RepeatedCompositeFieldContainer[PrincipalAssignment]
    display_name: str
    def __init__(self, id: _Optional[str] = ..., stripe_customer_id: _Optional[str] = ..., subscription_status: _Optional[_Union[BillingStatus, str]] = ..., lifecycle_state: _Optional[_Union[AccountLifecycleState, str]] = ..., created_at: _Optional[int] = ..., updated_at: _Optional[int] = ..., assignees: _Optional[_Iterable[_Union[PrincipalAssignment, _Mapping]]] = ..., display_name: _Optional[str] = ...) -> None: ...

class PrincipalAssignment(_message.Message):
    __slots__ = ("owner_type", "owner_id", "display_name")
    OWNER_TYPE_FIELD_NUMBER: _ClassVar[int]
    OWNER_ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    owner_type: str
    owner_id: str
    display_name: str
    def __init__(self, owner_type: _Optional[str] = ..., owner_id: _Optional[str] = ..., display_name: _Optional[str] = ...) -> None: ...

class CreateBillingAccountRequest(_message.Message):
    __slots__ = ("display_name",)
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    display_name: str
    def __init__(self, display_name: _Optional[str] = ...) -> None: ...

class RenameBillingAccountRequest(_message.Message):
    __slots__ = ("billing_account_id", "display_name")
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    display_name: str
    def __init__(self, billing_account_id: _Optional[str] = ..., display_name: _Optional[str] = ...) -> None: ...

class RenameBillingAccountResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class DeleteBillingAccountRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class DeleteBillingAccountResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CreateBillingAccountResponse(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class RedeemInviteRequest(_message.Message):
    __slots__ = ("code",)
    CODE_FIELD_NUMBER: _ClassVar[int]
    code: str
    def __init__(self, code: _Optional[str] = ...) -> None: ...

class RedeemInviteResponse(_message.Message):
    __slots__ = ("roles", "sponsored")
    ROLES_FIELD_NUMBER: _ClassVar[int]
    SPONSORED_FIELD_NUMBER: _ClassVar[int]
    roles: _containers.RepeatedScalarFieldContainer[str]
    sponsored: bool
    def __init__(self, roles: _Optional[_Iterable[str]] = ..., sponsored: _Optional[bool] = ...) -> None: ...

class ListManagedBillingAccountsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListManagedBillingAccountsResponse(_message.Message):
    __slots__ = ("accounts",)
    ACCOUNTS_FIELD_NUMBER: _ClassVar[int]
    accounts: _containers.RepeatedCompositeFieldContainer[ManagedBillingAccount]
    def __init__(self, accounts: _Optional[_Iterable[_Union[ManagedBillingAccount, _Mapping]]] = ...) -> None: ...

class GetBillingAccountRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class GetBillingAccountResponse(_message.Message):
    __slots__ = ("account",)
    ACCOUNT_FIELD_NUMBER: _ClassVar[int]
    account: BillingAccountInfo
    def __init__(self, account: _Optional[_Union[BillingAccountInfo, _Mapping]] = ...) -> None: ...

class GetBillingUsageRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class GetBillingUsageResponse(_message.Message):
    __slots__ = ("usage",)
    USAGE_FIELD_NUMBER: _ClassVar[int]
    usage: BillingUsageInfo
    def __init__(self, usage: _Optional[_Union[BillingUsageInfo, _Mapping]] = ...) -> None: ...

class RefreshBillingStateRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class RefreshBillingStateResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CancelSubscriptionRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class CancelSubscriptionResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ReactivateSubscriptionRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class ReactivateSubscriptionResponse(_message.Message):
    __slots__ = ("needs_checkout",)
    NEEDS_CHECKOUT_FIELD_NUMBER: _ClassVar[int]
    needs_checkout: bool
    def __init__(self, needs_checkout: _Optional[bool] = ...) -> None: ...

class SetBillingSpendingLimitRequest(_message.Message):
    __slots__ = ("billing_account_id", "consent")
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    CONSENT_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    consent: BillingConsent
    def __init__(self, billing_account_id: _Optional[str] = ..., consent: _Optional[_Union[BillingConsent, _Mapping]] = ...) -> None: ...

class SetBillingSpendingLimitResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class CreateBillingPortalRequest(_message.Message):
    __slots__ = ("billing_account_id",)
    BILLING_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    billing_account_id: str
    def __init__(self, billing_account_id: _Optional[str] = ...) -> None: ...

class CreateBillingPortalResponse(_message.Message):
    __slots__ = ("url",)
    URL_FIELD_NUMBER: _ClassVar[int]
    url: str
    def __init__(self, url: _Optional[str] = ...) -> None: ...

class RequestDeleteNowEmailRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class RequestDeleteNowEmailResponse(_message.Message):
    __slots__ = ("sent", "retry_after", "email")
    SENT_FIELD_NUMBER: _ClassVar[int]
    RETRY_AFTER_FIELD_NUMBER: _ClassVar[int]
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    sent: bool
    retry_after: int
    email: str
    def __init__(self, sent: _Optional[bool] = ..., retry_after: _Optional[int] = ..., email: _Optional[str] = ...) -> None: ...

class ConfirmDeleteNowCodeRequest(_message.Message):
    __slots__ = ("code",)
    CODE_FIELD_NUMBER: _ClassVar[int]
    code: str
    def __init__(self, code: _Optional[str] = ...) -> None: ...

class ConfirmDeleteNowCodeResponse(_message.Message):
    __slots__ = ("delete_at", "invoice_total", "invoice_amount_due", "invoice_currency", "invoice_status", "charge_attempted", "refund_amount", "refund_currency")
    DELETE_AT_FIELD_NUMBER: _ClassVar[int]
    INVOICE_TOTAL_FIELD_NUMBER: _ClassVar[int]
    INVOICE_AMOUNT_DUE_FIELD_NUMBER: _ClassVar[int]
    INVOICE_CURRENCY_FIELD_NUMBER: _ClassVar[int]
    INVOICE_STATUS_FIELD_NUMBER: _ClassVar[int]
    CHARGE_ATTEMPTED_FIELD_NUMBER: _ClassVar[int]
    REFUND_AMOUNT_FIELD_NUMBER: _ClassVar[int]
    REFUND_CURRENCY_FIELD_NUMBER: _ClassVar[int]
    delete_at: int
    invoice_total: int
    invoice_amount_due: int
    invoice_currency: str
    invoice_status: str
    charge_attempted: bool
    refund_amount: int
    refund_currency: str
    def __init__(self, delete_at: _Optional[int] = ..., invoice_total: _Optional[int] = ..., invoice_amount_due: _Optional[int] = ..., invoice_currency: _Optional[str] = ..., invoice_status: _Optional[str] = ..., charge_attempted: _Optional[bool] = ..., refund_amount: _Optional[int] = ..., refund_currency: _Optional[str] = ...) -> None: ...

class UndoDeleteNowRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class UndoDeleteNowResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class EmailInfo(_message.Message):
    __slots__ = ("email", "verified", "source", "primary")
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    VERIFIED_FIELD_NUMBER: _ClassVar[int]
    SOURCE_FIELD_NUMBER: _ClassVar[int]
    PRIMARY_FIELD_NUMBER: _ClassVar[int]
    email: str
    verified: bool
    source: str
    primary: bool
    def __init__(self, email: _Optional[str] = ..., verified: _Optional[bool] = ..., source: _Optional[str] = ..., primary: _Optional[bool] = ...) -> None: ...

class ListEmailsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListEmailsResponse(_message.Message):
    __slots__ = ("emails",)
    EMAILS_FIELD_NUMBER: _ClassVar[int]
    emails: _containers.RepeatedCompositeFieldContainer[EmailInfo]
    def __init__(self, emails: _Optional[_Iterable[_Union[EmailInfo, _Mapping]]] = ...) -> None: ...

class WatchEmailsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class WatchEmailsResponse(_message.Message):
    __slots__ = ("emails",)
    EMAILS_FIELD_NUMBER: _ClassVar[int]
    emails: _containers.RepeatedCompositeFieldContainer[EmailInfo]
    def __init__(self, emails: _Optional[_Iterable[_Union[EmailInfo, _Mapping]]] = ...) -> None: ...

class SendVerificationEmailRequest(_message.Message):
    __slots__ = ("email",)
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    email: str
    def __init__(self, email: _Optional[str] = ...) -> None: ...

class SendVerificationEmailResponse(_message.Message):
    __slots__ = ("sent", "retry_after")
    SENT_FIELD_NUMBER: _ClassVar[int]
    RETRY_AFTER_FIELD_NUMBER: _ClassVar[int]
    sent: bool
    retry_after: int
    def __init__(self, sent: _Optional[bool] = ..., retry_after: _Optional[int] = ...) -> None: ...

class VerifyEmailCodeRequest(_message.Message):
    __slots__ = ("email", "code")
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    CODE_FIELD_NUMBER: _ClassVar[int]
    email: str
    code: str
    def __init__(self, email: _Optional[str] = ..., code: _Optional[str] = ...) -> None: ...

class VerifyEmailCodeResponse(_message.Message):
    __slots__ = ("verified",)
    VERIFIED_FIELD_NUMBER: _ClassVar[int]
    verified: bool
    def __init__(self, verified: _Optional[bool] = ...) -> None: ...

class AddEmailRequest(_message.Message):
    __slots__ = ("email",)
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    email: str
    def __init__(self, email: _Optional[str] = ...) -> None: ...

class AddEmailResponse(_message.Message):
    __slots__ = ("sent", "retry_after")
    SENT_FIELD_NUMBER: _ClassVar[int]
    RETRY_AFTER_FIELD_NUMBER: _ClassVar[int]
    sent: bool
    retry_after: int
    def __init__(self, sent: _Optional[bool] = ..., retry_after: _Optional[int] = ...) -> None: ...

class RemoveEmailRequest(_message.Message):
    __slots__ = ("email",)
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    email: str
    def __init__(self, email: _Optional[str] = ...) -> None: ...

class RemoveEmailResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SetPrimaryEmailRequest(_message.Message):
    __slots__ = ("email",)
    EMAIL_FIELD_NUMBER: _ClassVar[int]
    email: str
    def __init__(self, email: _Optional[str] = ...) -> None: ...

class SetPrimaryEmailResponse(_message.Message):
    __slots__ = ("primary",)
    PRIMARY_FIELD_NUMBER: _ClassVar[int]
    primary: str
    def __init__(self, primary: _Optional[str] = ...) -> None: ...

class EnrollSpaceMemberRequest(_message.Message):
    __slots__ = ("space_id", "account_id", "role")
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    account_id: str
    role: _sobject_pb2.SOParticipantRole
    def __init__(self, space_id: _Optional[str] = ..., account_id: _Optional[str] = ..., role: _Optional[_Union[_sobject_pb2.SOParticipantRole, str]] = ...) -> None: ...

class EnrollSpaceMemberResult(_message.Message):
    __slots__ = ("peer_id", "outcome", "participant_role", "error")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    PARTICIPANT_ROLE_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    outcome: _sobject_pb2.SOParticipantAddOutcome
    participant_role: _sobject_pb2.SOParticipantRole
    error: str
    def __init__(self, peer_id: _Optional[str] = ..., outcome: _Optional[_Union[_sobject_pb2.SOParticipantAddOutcome, str]] = ..., participant_role: _Optional[_Union[_sobject_pb2.SOParticipantRole, str]] = ..., error: _Optional[str] = ...) -> None: ...

class EnrollSpaceMemberResponse(_message.Message):
    __slots__ = ("results",)
    RESULTS_FIELD_NUMBER: _ClassVar[int]
    results: _containers.RepeatedCompositeFieldContainer[EnrollSpaceMemberResult]
    def __init__(self, results: _Optional[_Iterable[_Union[EnrollSpaceMemberResult, _Mapping]]] = ...) -> None: ...

class RemoveSpaceMemberRequest(_message.Message):
    __slots__ = ("space_id", "account_id")
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    account_id: str
    def __init__(self, space_id: _Optional[str] = ..., account_id: _Optional[str] = ...) -> None: ...

class RemoveSpaceMemberResult(_message.Message):
    __slots__ = ("peer_id", "removed", "not_participant", "error")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    REMOVED_FIELD_NUMBER: _ClassVar[int]
    NOT_PARTICIPANT_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    removed: bool
    not_participant: bool
    error: str
    def __init__(self, peer_id: _Optional[str] = ..., removed: _Optional[bool] = ..., not_participant: _Optional[bool] = ..., error: _Optional[str] = ...) -> None: ...

class RemoveSpaceMemberResponse(_message.Message):
    __slots__ = ("results", "awaiting_group")
    RESULTS_FIELD_NUMBER: _ClassVar[int]
    AWAITING_GROUP_FIELD_NUMBER: _ClassVar[int]
    results: _containers.RepeatedCompositeFieldContainer[RemoveSpaceMemberResult]
    awaiting_group: bool
    def __init__(self, results: _Optional[_Iterable[_Union[RemoveSpaceMemberResult, _Mapping]]] = ..., awaiting_group: _Optional[bool] = ...) -> None: ...

class LookupInviteCodeRequest(_message.Message):
    __slots__ = ("code",)
    CODE_FIELD_NUMBER: _ClassVar[int]
    code: str
    def __init__(self, code: _Optional[str] = ...) -> None: ...

class LookupInviteCodeResponse(_message.Message):
    __slots__ = ("invite_id", "invite_message")
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    INVITE_MESSAGE_FIELD_NUMBER: _ClassVar[int]
    invite_id: str
    invite_message: _sobject_pb2.SOInviteMessage
    def __init__(self, invite_id: _Optional[str] = ..., invite_message: _Optional[_Union[_sobject_pb2.SOInviteMessage, _Mapping]] = ...) -> None: ...

class GetMailboxEntriesRequest(_message.Message):
    __slots__ = ("space_id",)
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    def __init__(self, space_id: _Optional[str] = ...) -> None: ...

class GetMailboxEntriesResponse(_message.Message):
    __slots__ = ("entries",)
    ENTRIES_FIELD_NUMBER: _ClassVar[int]
    entries: _containers.RepeatedCompositeFieldContainer[MailboxEntryInfo]
    def __init__(self, entries: _Optional[_Iterable[_Union[MailboxEntryInfo, _Mapping]]] = ...) -> None: ...

class MailboxEntryInfo(_message.Message):
    __slots__ = ("id", "invite_id", "peer_id", "status", "created_at", "account_id", "entity_id")
    ID_FIELD_NUMBER: _ClassVar[int]
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    id: int
    invite_id: str
    peer_id: str
    status: str
    created_at: int
    account_id: str
    entity_id: str
    def __init__(self, id: _Optional[int] = ..., invite_id: _Optional[str] = ..., peer_id: _Optional[str] = ..., status: _Optional[str] = ..., created_at: _Optional[int] = ..., account_id: _Optional[str] = ..., entity_id: _Optional[str] = ...) -> None: ...

class ProcessMailboxEntryRequest(_message.Message):
    __slots__ = ("space_id", "entry_id", "accept")
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    ENTRY_ID_FIELD_NUMBER: _ClassVar[int]
    ACCEPT_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    entry_id: int
    accept: bool
    def __init__(self, space_id: _Optional[str] = ..., entry_id: _Optional[int] = ..., accept: _Optional[bool] = ...) -> None: ...

class ProcessMailboxEntryResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SpaceLinkAuthRequest(_message.Message):
    __slots__ = ("version", "session_type", "agent_peer_id", "label", "callback_url", "requested_role", "nonce", "expires_at", "target_hint", "completion_mode")
    VERSION_FIELD_NUMBER: _ClassVar[int]
    SESSION_TYPE_FIELD_NUMBER: _ClassVar[int]
    AGENT_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    LABEL_FIELD_NUMBER: _ClassVar[int]
    CALLBACK_URL_FIELD_NUMBER: _ClassVar[int]
    REQUESTED_ROLE_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    TARGET_HINT_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_MODE_FIELD_NUMBER: _ClassVar[int]
    version: int
    session_type: _session_pb2.SessionType
    agent_peer_id: bytes
    label: str
    callback_url: str
    requested_role: _sobject_pb2.SOParticipantRole
    nonce: bytes
    expires_at: int
    target_hint: bytes
    completion_mode: SpaceLinkCompletionMode
    def __init__(self, version: _Optional[int] = ..., session_type: _Optional[_Union[_session_pb2.SessionType, str]] = ..., agent_peer_id: _Optional[bytes] = ..., label: _Optional[str] = ..., callback_url: _Optional[str] = ..., requested_role: _Optional[_Union[_sobject_pb2.SOParticipantRole, str]] = ..., nonce: _Optional[bytes] = ..., expires_at: _Optional[int] = ..., target_hint: _Optional[bytes] = ..., completion_mode: _Optional[_Union[SpaceLinkCompletionMode, str]] = ...) -> None: ...

class SpaceLinkAuthTicket(_message.Message):
    __slots__ = ("payload", "agent_signature", "agent_key_bundle")
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    AGENT_SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    AGENT_KEY_BUNDLE_FIELD_NUMBER: _ClassVar[int]
    payload: bytes
    agent_signature: bytes
    agent_key_bundle: _peer_pb2.PeerKeyBundle
    def __init__(self, payload: _Optional[bytes] = ..., agent_signature: _Optional[bytes] = ..., agent_key_bundle: _Optional[_Union[_peer_pb2.PeerKeyBundle, _Mapping]] = ...) -> None: ...

class PreviewSpaceLinkRequest(_message.Message):
    __slots__ = ("ticket",)
    TICKET_FIELD_NUMBER: _ClassVar[int]
    ticket: bytes
    def __init__(self, ticket: _Optional[bytes] = ...) -> None: ...

class PreviewSpaceLinkResponse(_message.Message):
    __slots__ = ("label", "session_type", "agent_peer_id", "requested_role", "target_hint", "nonce", "expires_at", "callback_url", "completion_mode")
    LABEL_FIELD_NUMBER: _ClassVar[int]
    SESSION_TYPE_FIELD_NUMBER: _ClassVar[int]
    AGENT_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    REQUESTED_ROLE_FIELD_NUMBER: _ClassVar[int]
    TARGET_HINT_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    CALLBACK_URL_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_MODE_FIELD_NUMBER: _ClassVar[int]
    label: str
    session_type: _session_pb2.SessionType
    agent_peer_id: bytes
    requested_role: _sobject_pb2.SOParticipantRole
    target_hint: bytes
    nonce: bytes
    expires_at: int
    callback_url: str
    completion_mode: SpaceLinkCompletionMode
    def __init__(self, label: _Optional[str] = ..., session_type: _Optional[_Union[_session_pb2.SessionType, str]] = ..., agent_peer_id: _Optional[bytes] = ..., requested_role: _Optional[_Union[_sobject_pb2.SOParticipantRole, str]] = ..., target_hint: _Optional[bytes] = ..., nonce: _Optional[bytes] = ..., expires_at: _Optional[int] = ..., callback_url: _Optional[str] = ..., completion_mode: _Optional[_Union[SpaceLinkCompletionMode, str]] = ...) -> None: ...

class ApproveSpaceLinkRequest(_message.Message):
    __slots__ = ("ticket", "resource_id")
    TICKET_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_ID_FIELD_NUMBER: _ClassVar[int]
    ticket: bytes
    resource_id: bytes
    def __init__(self, ticket: _Optional[bytes] = ..., resource_id: _Optional[bytes] = ...) -> None: ...

class ApproveSpaceLinkResponse(_message.Message):
    __slots__ = ("account_id", "resource_id", "session_peer_id", "nonce", "callback_url", "completion_mode", "completion", "device_object_key")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    CALLBACK_URL_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_MODE_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_FIELD_NUMBER: _ClassVar[int]
    DEVICE_OBJECT_KEY_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    resource_id: bytes
    session_peer_id: bytes
    nonce: bytes
    callback_url: str
    completion_mode: SpaceLinkCompletionMode
    completion: SpaceLinkCallback
    device_object_key: str
    def __init__(self, account_id: _Optional[str] = ..., resource_id: _Optional[bytes] = ..., session_peer_id: _Optional[bytes] = ..., nonce: _Optional[bytes] = ..., callback_url: _Optional[str] = ..., completion_mode: _Optional[_Union[SpaceLinkCompletionMode, str]] = ..., completion: _Optional[_Union[SpaceLinkCallback, _Mapping]] = ..., device_object_key: _Optional[str] = ...) -> None: ...

class SpaceLinkCallback(_message.Message):
    __slots__ = ("status", "nonce", "account_id", "resource_id", "session_peer_id", "error_message")
    STATUS_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_ID_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    ERROR_MESSAGE_FIELD_NUMBER: _ClassVar[int]
    status: SpaceLinkCallbackStatus
    nonce: bytes
    account_id: str
    resource_id: bytes
    session_peer_id: bytes
    error_message: str
    def __init__(self, status: _Optional[_Union[SpaceLinkCallbackStatus, str]] = ..., nonce: _Optional[bytes] = ..., account_id: _Optional[str] = ..., resource_id: _Optional[bytes] = ..., session_peer_id: _Optional[bytes] = ..., error_message: _Optional[str] = ...) -> None: ...
