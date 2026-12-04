from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class KeyType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    RSA: _ClassVar[KeyType]
    Ed25519: _ClassVar[KeyType]
    MLDSA65: _ClassVar[KeyType]

class KemType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    KemType_UNKNOWN: _ClassVar[KemType]
    KemType_X25519: _ClassVar[KemType]
    KemType_XWing: _ClassVar[KemType]
RSA: KeyType
Ed25519: KeyType
MLDSA65: KeyType
KemType_UNKNOWN: KemType
KemType_X25519: KemType
KemType_XWing: KemType

class PrivateKey(_message.Message):
    __slots__ = ("key_type", "data")
    KEY_TYPE_FIELD_NUMBER: _ClassVar[int]
    DATA_FIELD_NUMBER: _ClassVar[int]
    key_type: KeyType
    data: bytes
    def __init__(self, key_type: _Optional[_Union[KeyType, str]] = ..., data: _Optional[bytes] = ...) -> None: ...

class PublicKey(_message.Message):
    __slots__ = ("key_type", "data")
    KEY_TYPE_FIELD_NUMBER: _ClassVar[int]
    DATA_FIELD_NUMBER: _ClassVar[int]
    key_type: KeyType
    data: bytes
    def __init__(self, key_type: _Optional[_Union[KeyType, str]] = ..., data: _Optional[bytes] = ...) -> None: ...

class EncapsulationKey(_message.Message):
    __slots__ = ("kem_type", "data")
    KEM_TYPE_FIELD_NUMBER: _ClassVar[int]
    DATA_FIELD_NUMBER: _ClassVar[int]
    kem_type: KemType
    data: bytes
    def __init__(self, kem_type: _Optional[_Union[KemType, str]] = ..., data: _Optional[bytes] = ...) -> None: ...

class DecapsulationKey(_message.Message):
    __slots__ = ("kem_type", "data")
    KEM_TYPE_FIELD_NUMBER: _ClassVar[int]
    DATA_FIELD_NUMBER: _ClassVar[int]
    kem_type: KemType
    data: bytes
    def __init__(self, kem_type: _Optional[_Union[KemType, str]] = ..., data: _Optional[bytes] = ...) -> None: ...
