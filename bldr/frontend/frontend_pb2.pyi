from bldr.web.fetch import fetch_pb2 as _fetch_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ReloadRung(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    RELOAD_RUNG_UNKNOWN: _ClassVar[ReloadRung]
    RELOAD_RUNG_F0: _ClassVar[ReloadRung]
    RELOAD_RUNG_F1: _ClassVar[ReloadRung]
    RELOAD_RUNG_F2: _ClassVar[ReloadRung]
    RELOAD_RUNG_F3: _ClassVar[ReloadRung]
    RELOAD_RUNG_F4: _ClassVar[ReloadRung]
    RELOAD_RUNG_B1: _ClassVar[ReloadRung]
    RELOAD_RUNG_B2: _ClassVar[ReloadRung]
    RELOAD_RUNG_P1: _ClassVar[ReloadRung]
    RELOAD_RUNG_P2: _ClassVar[ReloadRung]
    RELOAD_RUNG_ERROR: _ClassVar[ReloadRung]
    RELOAD_RUNG_ENTRYPOINT_UPDATE: _ClassVar[ReloadRung]
RELOAD_RUNG_UNKNOWN: ReloadRung
RELOAD_RUNG_F0: ReloadRung
RELOAD_RUNG_F1: ReloadRung
RELOAD_RUNG_F2: ReloadRung
RELOAD_RUNG_F3: ReloadRung
RELOAD_RUNG_F4: ReloadRung
RELOAD_RUNG_B1: ReloadRung
RELOAD_RUNG_B2: ReloadRung
RELOAD_RUNG_P1: ReloadRung
RELOAD_RUNG_P2: ReloadRung
RELOAD_RUNG_ERROR: ReloadRung
RELOAD_RUNG_ENTRYPOINT_UPDATE: ReloadRung

class Binding(_message.Message):
    __slots__ = ("entrypoint",)
    ENTRYPOINT_FIELD_NUMBER: _ClassVar[int]
    entrypoint: str
    def __init__(self, entrypoint: _Optional[str] = ...) -> None: ...

class Session(_message.Message):
    __slots__ = ("id", "route_prefix", "entrypoints", "vite_version")
    ID_FIELD_NUMBER: _ClassVar[int]
    ROUTE_PREFIX_FIELD_NUMBER: _ClassVar[int]
    ENTRYPOINTS_FIELD_NUMBER: _ClassVar[int]
    VITE_VERSION_FIELD_NUMBER: _ClassVar[int]
    id: str
    route_prefix: str
    entrypoints: _containers.RepeatedScalarFieldContainer[str]
    vite_version: str
    def __init__(self, id: _Optional[str] = ..., route_prefix: _Optional[str] = ..., entrypoints: _Optional[_Iterable[str]] = ..., vite_version: _Optional[str] = ...) -> None: ...

class WatchRequest(_message.Message):
    __slots__ = ("environment",)
    ENVIRONMENT_FIELD_NUMBER: _ClassVar[int]
    environment: str
    def __init__(self, environment: _Optional[str] = ...) -> None: ...

class Event(_message.Message):
    __slots__ = ("session", "sequence", "payload", "entrypoints")
    SESSION_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    ENTRYPOINTS_FIELD_NUMBER: _ClassVar[int]
    session: Session
    sequence: int
    payload: str
    entrypoints: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, session: _Optional[_Union[Session, _Mapping]] = ..., sequence: _Optional[int] = ..., payload: _Optional[str] = ..., entrypoints: _Optional[_Iterable[str]] = ...) -> None: ...

class SendRequest(_message.Message):
    __slots__ = ("session_id", "payload", "reload_event", "environment")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    RELOAD_EVENT_FIELD_NUMBER: _ClassVar[int]
    ENVIRONMENT_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    payload: str
    reload_event: ReloadEvent
    environment: str
    def __init__(self, session_id: _Optional[str] = ..., payload: _Optional[str] = ..., reload_event: _Optional[_Union[ReloadEvent, _Mapping]] = ..., environment: _Optional[str] = ...) -> None: ...

class SendResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class InvokeRequest(_message.Message):
    __slots__ = ("session_id", "environment", "payload")
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    ENVIRONMENT_FIELD_NUMBER: _ClassVar[int]
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    environment: str
    payload: str
    def __init__(self, session_id: _Optional[str] = ..., environment: _Optional[str] = ..., payload: _Optional[str] = ...) -> None: ...

class InvokeResponse(_message.Message):
    __slots__ = ("payload",)
    PAYLOAD_FIELD_NUMBER: _ClassVar[int]
    payload: str
    def __init__(self, payload: _Optional[str] = ...) -> None: ...

class ReloadEvent(_message.Message):
    __slots__ = ("rung", "cause", "saved_file", "replaced", "duration_ms", "sequence", "session_id")
    RUNG_FIELD_NUMBER: _ClassVar[int]
    CAUSE_FIELD_NUMBER: _ClassVar[int]
    SAVED_FILE_FIELD_NUMBER: _ClassVar[int]
    REPLACED_FIELD_NUMBER: _ClassVar[int]
    DURATION_MS_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    rung: ReloadRung
    cause: str
    saved_file: str
    replaced: _containers.RepeatedScalarFieldContainer[str]
    duration_ms: int
    sequence: int
    session_id: str
    def __init__(self, rung: _Optional[_Union[ReloadRung, str]] = ..., cause: _Optional[str] = ..., saved_file: _Optional[str] = ..., replaced: _Optional[_Iterable[str]] = ..., duration_ms: _Optional[int] = ..., sequence: _Optional[int] = ..., session_id: _Optional[str] = ...) -> None: ...
