from net.peer import peer_pb2 as _peer_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ProviderFeature(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    ProviderFeature_NONE: _ClassVar[ProviderFeature]
    ProviderFeature_SESSION: _ClassVar[ProviderFeature]
    ProviderFeature_SHARED_OBJECT: _ClassVar[ProviderFeature]
    ProviderFeature_BLOCK_STORE: _ClassVar[ProviderFeature]
    ProviderFeature_SHARED_OBJECT_RECOVERY: _ClassVar[ProviderFeature]

class ProviderAccountStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    ProviderAccountStatus_NONE: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_PENDING: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_READY: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_DELETED: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_FAILED: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_UNAUTHENTICATED: _ClassVar[ProviderAccountStatus]
    ProviderAccountStatus_DORMANT: _ClassVar[ProviderAccountStatus]
ProviderFeature_NONE: ProviderFeature
ProviderFeature_SESSION: ProviderFeature
ProviderFeature_SHARED_OBJECT: ProviderFeature
ProviderFeature_BLOCK_STORE: ProviderFeature
ProviderFeature_SHARED_OBJECT_RECOVERY: ProviderFeature
ProviderAccountStatus_NONE: ProviderAccountStatus
ProviderAccountStatus_PENDING: ProviderAccountStatus
ProviderAccountStatus_READY: ProviderAccountStatus
ProviderAccountStatus_DELETED: ProviderAccountStatus
ProviderAccountStatus_FAILED: ProviderAccountStatus
ProviderAccountStatus_UNAUTHENTICATED: ProviderAccountStatus
ProviderAccountStatus_DORMANT: ProviderAccountStatus

class ProviderInfo(_message.Message):
    __slots__ = ("provider_id", "provider_features")
    PROVIDER_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_FEATURES_FIELD_NUMBER: _ClassVar[int]
    provider_id: str
    provider_features: _containers.RepeatedScalarFieldContainer[ProviderFeature]
    def __init__(self, provider_id: _Optional[str] = ..., provider_features: _Optional[_Iterable[_Union[ProviderFeature, str]]] = ...) -> None: ...

class ProviderCapabilities(_message.Message):
    __slots__ = ("has_hosted_billing", "has_organizations", "has_email_auth", "has_hosted_relay", "has_public_read_hosting")
    HAS_HOSTED_BILLING_FIELD_NUMBER: _ClassVar[int]
    HAS_ORGANIZATIONS_FIELD_NUMBER: _ClassVar[int]
    HAS_EMAIL_AUTH_FIELD_NUMBER: _ClassVar[int]
    HAS_HOSTED_RELAY_FIELD_NUMBER: _ClassVar[int]
    HAS_PUBLIC_READ_HOSTING_FIELD_NUMBER: _ClassVar[int]
    has_hosted_billing: bool
    has_organizations: bool
    has_email_auth: bool
    has_hosted_relay: bool
    has_public_read_hosting: bool
    def __init__(self, has_hosted_billing: _Optional[bool] = ..., has_organizations: _Optional[bool] = ..., has_email_auth: _Optional[bool] = ..., has_hosted_relay: _Optional[bool] = ..., has_public_read_hosting: _Optional[bool] = ...) -> None: ...

class ProviderFeatureMap(_message.Message):
    __slots__ = ("map_items",)
    MAP_ITEMS_FIELD_NUMBER: _ClassVar[int]
    map_items: _containers.RepeatedCompositeFieldContainer[ProviderFeatureMapItem]
    def __init__(self, map_items: _Optional[_Iterable[_Union[ProviderFeatureMapItem, _Mapping]]] = ...) -> None: ...

class ProviderFeatureMapItem(_message.Message):
    __slots__ = ("provider_features", "provider_id", "provider_account_id")
    PROVIDER_FEATURES_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    provider_features: _containers.RepeatedScalarFieldContainer[ProviderFeature]
    provider_id: str
    provider_account_id: str
    def __init__(self, provider_features: _Optional[_Iterable[_Union[ProviderFeature, str]]] = ..., provider_id: _Optional[str] = ..., provider_account_id: _Optional[str] = ...) -> None: ...

class ProviderAccountInfo(_message.Message):
    __slots__ = ("provider_id", "provider_account_id", "provider_features", "provider_account_status", "provider_account_state")
    PROVIDER_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_FEATURES_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ACCOUNT_STATUS_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ACCOUNT_STATE_FIELD_NUMBER: _ClassVar[int]
    provider_id: str
    provider_account_id: str
    provider_features: _containers.RepeatedScalarFieldContainer[ProviderFeature]
    provider_account_status: ProviderAccountStatus
    provider_account_state: bytes
    def __init__(self, provider_id: _Optional[str] = ..., provider_account_id: _Optional[str] = ..., provider_features: _Optional[_Iterable[_Union[ProviderFeature, str]]] = ..., provider_account_status: _Optional[_Union[ProviderAccountStatus, str]] = ..., provider_account_state: _Optional[bytes] = ...) -> None: ...

class ProviderResourceRef(_message.Message):
    __slots__ = ("id", "provider_id", "provider_account_id")
    ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    id: str
    provider_id: str
    provider_account_id: str
    def __init__(self, id: _Optional[str] = ..., provider_id: _Optional[str] = ..., provider_account_id: _Optional[str] = ...) -> None: ...

class ProviderFeatureResourceRef(_message.Message):
    __slots__ = ("provider_resource_ref", "provider_feature", "provider_feature_meta")
    PROVIDER_RESOURCE_REF_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_FEATURE_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_FEATURE_META_FIELD_NUMBER: _ClassVar[int]
    provider_resource_ref: ProviderResourceRef
    provider_feature: ProviderFeature
    provider_feature_meta: bytes
    def __init__(self, provider_resource_ref: _Optional[_Union[ProviderResourceRef, _Mapping]] = ..., provider_feature: _Optional[_Union[ProviderFeature, str]] = ..., provider_feature_meta: _Optional[bytes] = ...) -> None: ...

class AccountTransition(_message.Message):
    __slots__ = ("operation_id", "source", "destination", "destination_endpoint", "destination_peer_ids", "session_peer_ids", "source_endpoint", "session_key_bundles")
    OPERATION_ID_FIELD_NUMBER: _ClassVar[int]
    SOURCE_FIELD_NUMBER: _ClassVar[int]
    DESTINATION_FIELD_NUMBER: _ClassVar[int]
    DESTINATION_ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    DESTINATION_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    SESSION_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    SOURCE_ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    SESSION_KEY_BUNDLES_FIELD_NUMBER: _ClassVar[int]
    operation_id: str
    source: ProviderResourceRef
    destination: ProviderResourceRef
    destination_endpoint: str
    destination_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    session_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    source_endpoint: str
    session_key_bundles: _containers.RepeatedCompositeFieldContainer[_peer_pb2.PeerKeyBundle]
    def __init__(self, operation_id: _Optional[str] = ..., source: _Optional[_Union[ProviderResourceRef, _Mapping]] = ..., destination: _Optional[_Union[ProviderResourceRef, _Mapping]] = ..., destination_endpoint: _Optional[str] = ..., destination_peer_ids: _Optional[_Iterable[str]] = ..., session_peer_ids: _Optional[_Iterable[str]] = ..., source_endpoint: _Optional[str] = ..., session_key_bundles: _Optional[_Iterable[_Union[_peer_pb2.PeerKeyBundle, _Mapping]]] = ...) -> None: ...
