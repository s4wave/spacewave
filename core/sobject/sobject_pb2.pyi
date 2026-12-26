import datetime

from net.peer import peer_pb2 as _peer_pb2
from core.provider import provider_pb2 as _provider_pb2
from db.block.transform import transform_pb2 as _transform_pb2
from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class SharedObjectListState(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SharedObjectListState_UNKNOWN: _ClassVar[SharedObjectListState]
    SharedObjectListState_CONFIRMED: _ClassVar[SharedObjectListState]
    SharedObjectListState_CACHED: _ClassVar[SharedObjectListState]

class SharedObjectHealthStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SHARED_OBJECT_HEALTH_STATUS_UNKNOWN: _ClassVar[SharedObjectHealthStatus]
    SHARED_OBJECT_HEALTH_STATUS_LOADING: _ClassVar[SharedObjectHealthStatus]
    SHARED_OBJECT_HEALTH_STATUS_READY: _ClassVar[SharedObjectHealthStatus]
    SHARED_OBJECT_HEALTH_STATUS_DEGRADED: _ClassVar[SharedObjectHealthStatus]
    SHARED_OBJECT_HEALTH_STATUS_CLOSED: _ClassVar[SharedObjectHealthStatus]

class SharedObjectHealthLayer(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SHARED_OBJECT_HEALTH_LAYER_UNKNOWN: _ClassVar[SharedObjectHealthLayer]
    SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT: _ClassVar[SharedObjectHealthLayer]
    SHARED_OBJECT_HEALTH_LAYER_BODY: _ClassVar[SharedObjectHealthLayer]

class SharedObjectHealthCommonReason(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SHARED_OBJECT_HEALTH_COMMON_REASON_UNKNOWN: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_NOT_FOUND: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_ACCESS_REVOKED: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_INITIAL_STATE_REJECTED: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_BLOCK_NOT_FOUND: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_TRANSFORM_CONFIG_DECODE_FAILED: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_BODY_CONFIG_DECODE_FAILED: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_RESOURCE_BLOCKED: _ClassVar[SharedObjectHealthCommonReason]
    SHARED_OBJECT_HEALTH_COMMON_REASON_TRANSFORM_UNSUPPORTED: _ClassVar[SharedObjectHealthCommonReason]

class SharedObjectHealthRemediationHint(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_UNKNOWN: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_NONE: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_RETRY: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_REQUEST_ACCESS: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_CONTACT_OWNER: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_REPAIR_SOURCE_DATA: _ClassVar[SharedObjectHealthRemediationHint]
    SHARED_OBJECT_HEALTH_REMEDIATION_HINT_UPDATE_APP: _ClassVar[SharedObjectHealthRemediationHint]

class SOParticipantRole(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SOParticipantRole_UNKNOWN: _ClassVar[SOParticipantRole]
    SOParticipantRole_READER: _ClassVar[SOParticipantRole]
    SOParticipantRole_WRITER: _ClassVar[SOParticipantRole]
    SOParticipantRole_OWNER: _ClassVar[SOParticipantRole]

class SOParticipantAddOutcome(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SOParticipantAddOutcome_UNKNOWN: _ClassVar[SOParticipantAddOutcome]
    SOParticipantAddOutcome_ADDED: _ClassVar[SOParticipantAddOutcome]
    SOParticipantAddOutcome_RAISED: _ClassVar[SOParticipantAddOutcome]
    SOParticipantAddOutcome_UNCHANGED: _ClassVar[SOParticipantAddOutcome]

class SOControl(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SO_CONTROL_OWNER: _ClassVar[SOControl]
    SO_CONTROL_GROUP: _ClassVar[SOControl]

class SOConfigChangeType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SO_CONFIG_CHANGE_TYPE_UNKNOWN: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_GENESIS: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_ADD_INVITE: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_TRANSFER_OWNERSHIP: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_SET_ROSTER: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_SET_CONTROL: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_MERGE: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_SKIP_OPERATION: _ClassVar[SOConfigChangeType]
    SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM: _ClassVar[SOConfigChangeType]

class SORevocationReason(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SO_REVOCATION_REASON_UNKNOWN: _ClassVar[SORevocationReason]
    SO_REVOCATION_REASON_SESSION_REVOKED: _ClassVar[SORevocationReason]
    SO_REVOCATION_REASON_ORG_REMOVED: _ClassVar[SORevocationReason]
    SO_REVOCATION_REASON_OWNER_REMOVED: _ClassVar[SORevocationReason]
    SO_REVOCATION_REASON_INVITE_REVOKED: _ClassVar[SORevocationReason]

class SODecisionKind(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SO_DECISION_KIND_UNKNOWN: _ClassVar[SODecisionKind]
    SO_DECISION_KIND_CONFIG: _ClassVar[SODecisionKind]
    SO_DECISION_KIND_CHECKPOINT: _ClassVar[SODecisionKind]

class SOControlMessageType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SO_CONTROL_MESSAGE_TYPE_UNKNOWN: _ClassVar[SOControlMessageType]
    SO_CONTROL_MESSAGE_TYPE_AGREE: _ClassVar[SOControlMessageType]
    SO_CONTROL_MESSAGE_TYPE_PROPOSAL: _ClassVar[SOControlMessageType]
    SO_CONTROL_MESSAGE_TYPE_PREVOTE: _ClassVar[SOControlMessageType]
    SO_CONTROL_MESSAGE_TYPE_PRECOMMIT: _ClassVar[SOControlMessageType]
SharedObjectListState_UNKNOWN: SharedObjectListState
SharedObjectListState_CONFIRMED: SharedObjectListState
SharedObjectListState_CACHED: SharedObjectListState
SHARED_OBJECT_HEALTH_STATUS_UNKNOWN: SharedObjectHealthStatus
SHARED_OBJECT_HEALTH_STATUS_LOADING: SharedObjectHealthStatus
SHARED_OBJECT_HEALTH_STATUS_READY: SharedObjectHealthStatus
SHARED_OBJECT_HEALTH_STATUS_DEGRADED: SharedObjectHealthStatus
SHARED_OBJECT_HEALTH_STATUS_CLOSED: SharedObjectHealthStatus
SHARED_OBJECT_HEALTH_LAYER_UNKNOWN: SharedObjectHealthLayer
SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT: SharedObjectHealthLayer
SHARED_OBJECT_HEALTH_LAYER_BODY: SharedObjectHealthLayer
SHARED_OBJECT_HEALTH_COMMON_REASON_UNKNOWN: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_NOT_FOUND: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_ACCESS_REVOKED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_INITIAL_STATE_REJECTED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_BLOCK_NOT_FOUND: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_TRANSFORM_CONFIG_DECODE_FAILED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_BODY_CONFIG_DECODE_FAILED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_RESOURCE_BLOCKED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_COMMON_REASON_TRANSFORM_UNSUPPORTED: SharedObjectHealthCommonReason
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_UNKNOWN: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_NONE: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_RETRY: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_REQUEST_ACCESS: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_CONTACT_OWNER: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_REPAIR_SOURCE_DATA: SharedObjectHealthRemediationHint
SHARED_OBJECT_HEALTH_REMEDIATION_HINT_UPDATE_APP: SharedObjectHealthRemediationHint
SOParticipantRole_UNKNOWN: SOParticipantRole
SOParticipantRole_READER: SOParticipantRole
SOParticipantRole_WRITER: SOParticipantRole
SOParticipantRole_OWNER: SOParticipantRole
SOParticipantAddOutcome_UNKNOWN: SOParticipantAddOutcome
SOParticipantAddOutcome_ADDED: SOParticipantAddOutcome
SOParticipantAddOutcome_RAISED: SOParticipantAddOutcome
SOParticipantAddOutcome_UNCHANGED: SOParticipantAddOutcome
SO_CONTROL_OWNER: SOControl
SO_CONTROL_GROUP: SOControl
SO_CONFIG_CHANGE_TYPE_UNKNOWN: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_GENESIS: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_ADD_INVITE: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_TRANSFER_OWNERSHIP: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_SET_ROSTER: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_SET_CONTROL: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_MERGE: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_SKIP_OPERATION: SOConfigChangeType
SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM: SOConfigChangeType
SO_REVOCATION_REASON_UNKNOWN: SORevocationReason
SO_REVOCATION_REASON_SESSION_REVOKED: SORevocationReason
SO_REVOCATION_REASON_ORG_REMOVED: SORevocationReason
SO_REVOCATION_REASON_OWNER_REMOVED: SORevocationReason
SO_REVOCATION_REASON_INVITE_REVOKED: SORevocationReason
SO_DECISION_KIND_UNKNOWN: SODecisionKind
SO_DECISION_KIND_CONFIG: SODecisionKind
SO_DECISION_KIND_CHECKPOINT: SODecisionKind
SO_CONTROL_MESSAGE_TYPE_UNKNOWN: SOControlMessageType
SO_CONTROL_MESSAGE_TYPE_AGREE: SOControlMessageType
SO_CONTROL_MESSAGE_TYPE_PROPOSAL: SOControlMessageType
SO_CONTROL_MESSAGE_TYPE_PREVOTE: SOControlMessageType
SO_CONTROL_MESSAGE_TYPE_PRECOMMIT: SOControlMessageType

class SharedObjectRef(_message.Message):
    __slots__ = ("provider_resource_ref", "block_store_id")
    PROVIDER_RESOURCE_REF_FIELD_NUMBER: _ClassVar[int]
    BLOCK_STORE_ID_FIELD_NUMBER: _ClassVar[int]
    provider_resource_ref: _provider_pb2.ProviderResourceRef
    block_store_id: str
    def __init__(self, provider_resource_ref: _Optional[_Union[_provider_pb2.ProviderResourceRef, _Mapping]] = ..., block_store_id: _Optional[str] = ...) -> None: ...

class SharedObjectList(_message.Message):
    __slots__ = ("shared_objects", "state")
    SHARED_OBJECTS_FIELD_NUMBER: _ClassVar[int]
    STATE_FIELD_NUMBER: _ClassVar[int]
    shared_objects: _containers.RepeatedCompositeFieldContainer[SharedObjectListEntry]
    state: SharedObjectListState
    def __init__(self, shared_objects: _Optional[_Iterable[_Union[SharedObjectListEntry, _Mapping]]] = ..., state: _Optional[_Union[SharedObjectListState, str]] = ...) -> None: ...

class SharedObjectListEntry(_message.Message):
    __slots__ = ("ref", "meta", "source", "updated_at", "udp_peer_addrs", "generation")
    class UdpPeerAddrsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    REF_FIELD_NUMBER: _ClassVar[int]
    META_FIELD_NUMBER: _ClassVar[int]
    SOURCE_FIELD_NUMBER: _ClassVar[int]
    UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    UDP_PEER_ADDRS_FIELD_NUMBER: _ClassVar[int]
    GENERATION_FIELD_NUMBER: _ClassVar[int]
    ref: SharedObjectRef
    meta: SharedObjectMeta
    source: str
    updated_at: int
    udp_peer_addrs: _containers.ScalarMap[str, str]
    generation: str
    def __init__(self, ref: _Optional[_Union[SharedObjectRef, _Mapping]] = ..., meta: _Optional[_Union[SharedObjectMeta, _Mapping]] = ..., source: _Optional[str] = ..., updated_at: _Optional[int] = ..., udp_peer_addrs: _Optional[_Mapping[str, str]] = ..., generation: _Optional[str] = ...) -> None: ...

class SharedObjectMeta(_message.Message):
    __slots__ = ("body_type", "body_meta", "account_private")
    BODY_TYPE_FIELD_NUMBER: _ClassVar[int]
    BODY_META_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_PRIVATE_FIELD_NUMBER: _ClassVar[int]
    body_type: str
    body_meta: bytes
    account_private: bool
    def __init__(self, body_type: _Optional[str] = ..., body_meta: _Optional[bytes] = ..., account_private: _Optional[bool] = ...) -> None: ...

class SharedObjectHealth(_message.Message):
    __slots__ = ("status", "layer", "common_reason", "remediation_hint", "error", "metadata", "sync_denied_peer_ids", "sync_recovery_peer_ids", "rejected_edits", "checkpoint_mismatch", "unordered_count", "sync_peers", "replay", "root_waits", "config_change")
    STATUS_FIELD_NUMBER: _ClassVar[int]
    LAYER_FIELD_NUMBER: _ClassVar[int]
    COMMON_REASON_FIELD_NUMBER: _ClassVar[int]
    REMEDIATION_HINT_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    METADATA_FIELD_NUMBER: _ClassVar[int]
    SYNC_DENIED_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    SYNC_RECOVERY_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    REJECTED_EDITS_FIELD_NUMBER: _ClassVar[int]
    CHECKPOINT_MISMATCH_FIELD_NUMBER: _ClassVar[int]
    UNORDERED_COUNT_FIELD_NUMBER: _ClassVar[int]
    SYNC_PEERS_FIELD_NUMBER: _ClassVar[int]
    REPLAY_FIELD_NUMBER: _ClassVar[int]
    ROOT_WAITS_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHANGE_FIELD_NUMBER: _ClassVar[int]
    status: SharedObjectHealthStatus
    layer: SharedObjectHealthLayer
    common_reason: SharedObjectHealthCommonReason
    remediation_hint: SharedObjectHealthRemediationHint
    error: str
    metadata: bytes
    sync_denied_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    sync_recovery_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    rejected_edits: _containers.RepeatedCompositeFieldContainer[SORejectedEdit]
    checkpoint_mismatch: SOCheckpointMismatch
    unordered_count: int
    sync_peers: _containers.RepeatedCompositeFieldContainer[SOSyncPeer]
    replay: SOReplayState
    root_waits: _containers.RepeatedCompositeFieldContainer[SORootWait]
    config_change: SOConfigChangeState
    def __init__(self, status: _Optional[_Union[SharedObjectHealthStatus, str]] = ..., layer: _Optional[_Union[SharedObjectHealthLayer, str]] = ..., common_reason: _Optional[_Union[SharedObjectHealthCommonReason, str]] = ..., remediation_hint: _Optional[_Union[SharedObjectHealthRemediationHint, str]] = ..., error: _Optional[str] = ..., metadata: _Optional[bytes] = ..., sync_denied_peer_ids: _Optional[_Iterable[str]] = ..., sync_recovery_peer_ids: _Optional[_Iterable[str]] = ..., rejected_edits: _Optional[_Iterable[_Union[SORejectedEdit, _Mapping]]] = ..., checkpoint_mismatch: _Optional[_Union[SOCheckpointMismatch, _Mapping]] = ..., unordered_count: _Optional[int] = ..., sync_peers: _Optional[_Iterable[_Union[SOSyncPeer, _Mapping]]] = ..., replay: _Optional[_Union[SOReplayState, _Mapping]] = ..., root_waits: _Optional[_Iterable[_Union[SORootWait, _Mapping]]] = ..., config_change: _Optional[_Union[SOConfigChangeState, _Mapping]] = ...) -> None: ...

class SOConfigChangeState(_message.Message):
    __slots__ = ("change_type", "uploads", "sending", "retrying")
    CHANGE_TYPE_FIELD_NUMBER: _ClassVar[int]
    UPLOADS_FIELD_NUMBER: _ClassVar[int]
    SENDING_FIELD_NUMBER: _ClassVar[int]
    RETRYING_FIELD_NUMBER: _ClassVar[int]
    change_type: SOConfigChangeType
    uploads: SOConfigChangeUploads
    sending: SOConfigChangeSending
    retrying: SOConfigChangeRetrying
    def __init__(self, change_type: _Optional[_Union[SOConfigChangeType, str]] = ..., uploads: _Optional[_Union[SOConfigChangeUploads, _Mapping]] = ..., sending: _Optional[_Union[SOConfigChangeSending, _Mapping]] = ..., retrying: _Optional[_Union[SOConfigChangeRetrying, _Mapping]] = ...) -> None: ...

class SOConfigChangeUploads(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOConfigChangeSending(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOConfigChangeRetrying(_message.Message):
    __slots__ = ("error", "failing_since")
    ERROR_FIELD_NUMBER: _ClassVar[int]
    FAILING_SINCE_FIELD_NUMBER: _ClassVar[int]
    error: str
    failing_since: _timestamp_pb2.Timestamp
    def __init__(self, error: _Optional[str] = ..., failing_since: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class SOReplayState(_message.Message):
    __slots__ = ("opening", "waiting", "caught_up")
    OPENING_FIELD_NUMBER: _ClassVar[int]
    WAITING_FIELD_NUMBER: _ClassVar[int]
    CAUGHT_UP_FIELD_NUMBER: _ClassVar[int]
    opening: SOReplayOpening
    waiting: SOReplayWait
    caught_up: SOReplayCaughtUp
    def __init__(self, opening: _Optional[_Union[SOReplayOpening, _Mapping]] = ..., waiting: _Optional[_Union[SOReplayWait, _Mapping]] = ..., caught_up: _Optional[_Union[SOReplayCaughtUp, _Mapping]] = ...) -> None: ...

class SOReplayOpening(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOReplayCaughtUp(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOReplayWait(_message.Message):
    __slots__ = ("checkpoint_height", "position", "op_type_id", "plugin_id", "handler", "approval", "gap", "retry", "upgrade")
    CHECKPOINT_HEIGHT_FIELD_NUMBER: _ClassVar[int]
    POSITION_FIELD_NUMBER: _ClassVar[int]
    OP_TYPE_ID_FIELD_NUMBER: _ClassVar[int]
    PLUGIN_ID_FIELD_NUMBER: _ClassVar[int]
    HANDLER_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_FIELD_NUMBER: _ClassVar[int]
    GAP_FIELD_NUMBER: _ClassVar[int]
    RETRY_FIELD_NUMBER: _ClassVar[int]
    UPGRADE_FIELD_NUMBER: _ClassVar[int]
    checkpoint_height: int
    position: int
    op_type_id: str
    plugin_id: str
    handler: SOReplayWaitHandler
    approval: SOReplayWaitApproval
    gap: SOReplayWaitGap
    retry: SOReplayWaitRetry
    upgrade: SOReplayWaitUpgrade
    def __init__(self, checkpoint_height: _Optional[int] = ..., position: _Optional[int] = ..., op_type_id: _Optional[str] = ..., plugin_id: _Optional[str] = ..., handler: _Optional[_Union[SOReplayWaitHandler, _Mapping]] = ..., approval: _Optional[_Union[SOReplayWaitApproval, _Mapping]] = ..., gap: _Optional[_Union[SOReplayWaitGap, _Mapping]] = ..., retry: _Optional[_Union[SOReplayWaitRetry, _Mapping]] = ..., upgrade: _Optional[_Union[SOReplayWaitUpgrade, _Mapping]] = ...) -> None: ...

class SORootWait(_message.Message):
    __slots__ = ("name", "root_ref")
    NAME_FIELD_NUMBER: _ClassVar[int]
    ROOT_REF_FIELD_NUMBER: _ClassVar[int]
    name: str
    root_ref: str
    def __init__(self, name: _Optional[str] = ..., root_ref: _Optional[str] = ...) -> None: ...

class SOReplayWaitHandler(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOReplayWaitApproval(_message.Message):
    __slots__ = ("plugin_ids",)
    PLUGIN_IDS_FIELD_NUMBER: _ClassVar[int]
    plugin_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, plugin_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class SOReplayWaitGap(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOReplayWaitUpgrade(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SOReplayWaitRetry(_message.Message):
    __slots__ = ("deadline_unix_ms",)
    DEADLINE_UNIX_MS_FIELD_NUMBER: _ClassVar[int]
    deadline_unix_ms: int
    def __init__(self, deadline_unix_ms: _Optional[int] = ...) -> None: ...

class SOSyncPeer(_message.Message):
    __slots__ = ("peer_id", "connected", "since", "error")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    CONNECTED_FIELD_NUMBER: _ClassVar[int]
    SINCE_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    connected: bool
    since: _timestamp_pb2.Timestamp
    error: str
    def __init__(self, peer_id: _Optional[str] = ..., connected: _Optional[bool] = ..., since: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., error: _Optional[str] = ...) -> None: ...

class SORejectedEdit(_message.Message):
    __slots__ = ("op_hash", "reason", "lost_to_peer_ids")
    OP_HASH_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    LOST_TO_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    op_hash: bytes
    reason: str
    lost_to_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, op_hash: _Optional[bytes] = ..., reason: _Optional[str] = ..., lost_to_peer_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class SOCheckpointMismatch(_message.Message):
    __slots__ = ("height",)
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    height: int
    def __init__(self, height: _Optional[int] = ...) -> None: ...

class SharedObjectConfig(_message.Message):
    __slots__ = ("participants", "config_chain_hash", "config_chain_seqno", "removed_authors", "roster_dropped_peer_ids", "sequencer", "control", "sealed_checkpoint", "skipped_operations", "quorum_recovery")
    PARTICIPANTS_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHAIN_HASH_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHAIN_SEQNO_FIELD_NUMBER: _ClassVar[int]
    REMOVED_AUTHORS_FIELD_NUMBER: _ClassVar[int]
    ROSTER_DROPPED_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    SEQUENCER_FIELD_NUMBER: _ClassVar[int]
    CONTROL_FIELD_NUMBER: _ClassVar[int]
    SEALED_CHECKPOINT_FIELD_NUMBER: _ClassVar[int]
    SKIPPED_OPERATIONS_FIELD_NUMBER: _ClassVar[int]
    QUORUM_RECOVERY_FIELD_NUMBER: _ClassVar[int]
    participants: _containers.RepeatedCompositeFieldContainer[SOParticipantConfig]
    config_chain_hash: bytes
    config_chain_seqno: int
    removed_authors: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    roster_dropped_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    sequencer: SOSequencer
    control: SOControl
    sealed_checkpoint: SOCheckpointHead
    skipped_operations: _containers.RepeatedCompositeFieldContainer[SOSkippedOperation]
    quorum_recovery: SOQuorumRecoveryEnvelope
    def __init__(self, participants: _Optional[_Iterable[_Union[SOParticipantConfig, _Mapping]]] = ..., config_chain_hash: _Optional[bytes] = ..., config_chain_seqno: _Optional[int] = ..., removed_authors: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ..., roster_dropped_peer_ids: _Optional[_Iterable[str]] = ..., sequencer: _Optional[_Union[SOSequencer, _Mapping]] = ..., control: _Optional[_Union[SOControl, str]] = ..., sealed_checkpoint: _Optional[_Union[SOCheckpointHead, _Mapping]] = ..., skipped_operations: _Optional[_Iterable[_Union[SOSkippedOperation, _Mapping]]] = ..., quorum_recovery: _Optional[_Union[SOQuorumRecoveryEnvelope, _Mapping]] = ...) -> None: ...

class SOSkippedOperation(_message.Message):
    __slots__ = ("position", "reason")
    POSITION_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    position: SOOperationPosition
    reason: str
    def __init__(self, position: _Optional[_Union[SOOperationPosition, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class SOCheckpointHead(_message.Message):
    __slots__ = ("height", "hash")
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    HASH_FIELD_NUMBER: _ClassVar[int]
    height: int
    hash: bytes
    def __init__(self, height: _Optional[int] = ..., hash: _Optional[bytes] = ...) -> None: ...

class SOSequencer(_message.Message):
    __slots__ = ("peer_id", "start")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    START_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    start: SOSequenceHead
    def __init__(self, peer_id: _Optional[str] = ..., start: _Optional[_Union[SOSequenceHead, _Mapping]] = ...) -> None: ...

class SOSequenceHead(_message.Message):
    __slots__ = ("height", "hash")
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    HASH_FIELD_NUMBER: _ClassVar[int]
    height: int
    hash: bytes
    def __init__(self, height: _Optional[int] = ..., hash: _Optional[bytes] = ...) -> None: ...

class SOSequence(_message.Message):
    __slots__ = ("inner", "signature")
    INNER_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    inner: bytes
    signature: _peer_pb2.Signature
    def __init__(self, inner: _Optional[bytes] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ...) -> None: ...

class SOSequenceInner(_message.Message):
    __slots__ = ("shared_object_id", "height", "prev_hash", "op", "peer_id")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    PREV_HASH_FIELD_NUMBER: _ClassVar[int]
    OP_FIELD_NUMBER: _ClassVar[int]
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    height: int
    prev_hash: bytes
    op: SOOperationPosition
    peer_id: str
    def __init__(self, shared_object_id: _Optional[str] = ..., height: _Optional[int] = ..., prev_hash: _Optional[bytes] = ..., op: _Optional[_Union[SOOperationPosition, _Mapping]] = ..., peer_id: _Optional[str] = ...) -> None: ...

class SOLeaveRequest(_message.Message):
    __slots__ = ("shared_object_id", "config_hash", "signatures")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    SIGNATURES_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    config_hash: bytes
    signatures: _containers.RepeatedCompositeFieldContainer[_peer_pb2.Signature]
    def __init__(self, shared_object_id: _Optional[str] = ..., config_hash: _Optional[bytes] = ..., signatures: _Optional[_Iterable[_Union[_peer_pb2.Signature, _Mapping]]] = ...) -> None: ...

class SOLeaveResponse(_message.Message):
    __slots__ = ("changes",)
    CHANGES_FIELD_NUMBER: _ClassVar[int]
    changes: _containers.RepeatedCompositeFieldContainer[SOConfigChange]
    def __init__(self, changes: _Optional[_Iterable[_Union[SOConfigChange, _Mapping]]] = ...) -> None: ...

class SORevocationInfo(_message.Message):
    __slots__ = ("reason", "timestamp", "nonce", "leave_request_hash")
    REASON_FIELD_NUMBER: _ClassVar[int]
    TIMESTAMP_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    LEAVE_REQUEST_HASH_FIELD_NUMBER: _ClassVar[int]
    reason: SORevocationReason
    timestamp: _timestamp_pb2.Timestamp
    nonce: int
    leave_request_hash: bytes
    def __init__(self, reason: _Optional[_Union[SORevocationReason, str]] = ..., timestamp: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., nonce: _Optional[int] = ..., leave_request_hash: _Optional[bytes] = ...) -> None: ...

class SOConfigChange(_message.Message):
    __slots__ = ("config_seqno", "config", "previous_hash", "change_type", "revocation_info", "leave_request", "shared_object_id", "signatures", "commit", "merge", "key_bundles")
    CONFIG_SEQNO_FIELD_NUMBER: _ClassVar[int]
    CONFIG_FIELD_NUMBER: _ClassVar[int]
    PREVIOUS_HASH_FIELD_NUMBER: _ClassVar[int]
    CHANGE_TYPE_FIELD_NUMBER: _ClassVar[int]
    REVOCATION_INFO_FIELD_NUMBER: _ClassVar[int]
    LEAVE_REQUEST_FIELD_NUMBER: _ClassVar[int]
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    SIGNATURES_FIELD_NUMBER: _ClassVar[int]
    COMMIT_FIELD_NUMBER: _ClassVar[int]
    MERGE_FIELD_NUMBER: _ClassVar[int]
    KEY_BUNDLES_FIELD_NUMBER: _ClassVar[int]
    config_seqno: int
    config: SharedObjectConfig
    previous_hash: bytes
    change_type: SOConfigChangeType
    revocation_info: SORevocationInfo
    leave_request: SOLeaveRequest
    shared_object_id: str
    signatures: _containers.RepeatedCompositeFieldContainer[_peer_pb2.Signature]
    commit: _containers.RepeatedCompositeFieldContainer[SOControlMessage]
    merge: SOConfigMerge
    key_bundles: _containers.RepeatedCompositeFieldContainer[_peer_pb2.PeerKeyBundle]
    def __init__(self, config_seqno: _Optional[int] = ..., config: _Optional[_Union[SharedObjectConfig, _Mapping]] = ..., previous_hash: _Optional[bytes] = ..., change_type: _Optional[_Union[SOConfigChangeType, str]] = ..., revocation_info: _Optional[_Union[SORevocationInfo, _Mapping]] = ..., leave_request: _Optional[_Union[SOLeaveRequest, _Mapping]] = ..., shared_object_id: _Optional[str] = ..., signatures: _Optional[_Iterable[_Union[_peer_pb2.Signature, _Mapping]]] = ..., commit: _Optional[_Iterable[_Union[SOControlMessage, _Mapping]]] = ..., merge: _Optional[_Union[SOConfigMerge, _Mapping]] = ..., key_bundles: _Optional[_Iterable[_Union[_peer_pb2.PeerKeyBundle, _Mapping]]] = ...) -> None: ...

class SOConfigMerge(_message.Message):
    __slots__ = ("fork", "branch")
    FORK_FIELD_NUMBER: _ClassVar[int]
    BRANCH_FIELD_NUMBER: _ClassVar[int]
    fork: SOConfigChange
    branch: _containers.RepeatedCompositeFieldContainer[SOConfigChange]
    def __init__(self, fork: _Optional[_Union[SOConfigChange, _Mapping]] = ..., branch: _Optional[_Iterable[_Union[SOConfigChange, _Mapping]]] = ...) -> None: ...

class SOParticipantConfig(_message.Message):
    __slots__ = ("peer_id", "role", "entity_id", "username", "voting_weight", "account_claim")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    VOTING_WEIGHT_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_CLAIM_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    role: SOParticipantRole
    entity_id: str
    username: str
    voting_weight: int
    account_claim: SOAccountClaim
    def __init__(self, peer_id: _Optional[str] = ..., role: _Optional[_Union[SOParticipantRole, str]] = ..., entity_id: _Optional[str] = ..., username: _Optional[str] = ..., voting_weight: _Optional[int] = ..., account_claim: _Optional[_Union[SOAccountClaim, _Mapping]] = ...) -> None: ...

class SOAccountClaim(_message.Message):
    __slots__ = ("account_id", "storage_peer_id")
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    STORAGE_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    account_id: str
    storage_peer_id: str
    def __init__(self, account_id: _Optional[str] = ..., storage_peer_id: _Optional[str] = ...) -> None: ...

class SOCheckpoint(_message.Message):
    __slots__ = ("inner", "signatures", "commit")
    INNER_FIELD_NUMBER: _ClassVar[int]
    SIGNATURES_FIELD_NUMBER: _ClassVar[int]
    COMMIT_FIELD_NUMBER: _ClassVar[int]
    inner: bytes
    signatures: _containers.RepeatedCompositeFieldContainer[_peer_pb2.Signature]
    commit: _containers.RepeatedCompositeFieldContainer[SOControlMessage]
    def __init__(self, inner: _Optional[bytes] = ..., signatures: _Optional[_Iterable[_Union[_peer_pb2.Signature, _Mapping]]] = ..., commit: _Optional[_Iterable[_Union[SOControlMessage, _Mapping]]] = ...) -> None: ...

class SOControlMessage(_message.Message):
    __slots__ = ("inner", "signature")
    INNER_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    inner: bytes
    signature: _peer_pb2.Signature
    def __init__(self, inner: _Optional[bytes] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ...) -> None: ...

class SOControlMessageInner(_message.Message):
    __slots__ = ("shared_object_id", "peer_id", "kind", "height", "config_hash", "round", "type", "value_hash", "valid_round", "value")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    ROUND_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    VALUE_HASH_FIELD_NUMBER: _ClassVar[int]
    VALID_ROUND_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    peer_id: str
    kind: SODecisionKind
    height: int
    config_hash: bytes
    round: int
    type: SOControlMessageType
    value_hash: bytes
    valid_round: int
    value: bytes
    def __init__(self, shared_object_id: _Optional[str] = ..., peer_id: _Optional[str] = ..., kind: _Optional[_Union[SODecisionKind, str]] = ..., height: _Optional[int] = ..., config_hash: _Optional[bytes] = ..., round: _Optional[int] = ..., type: _Optional[_Union[SOControlMessageType, str]] = ..., value_hash: _Optional[bytes] = ..., valid_round: _Optional[int] = ..., value: _Optional[bytes] = ...) -> None: ...

class SOCheckpointInner(_message.Message):
    __slots__ = ("shared_object_id", "height", "prev_checkpoint_hash", "config_hash", "state_data", "replay_version", "key_epoch", "authors", "sequence", "outcomes")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    PREV_CHECKPOINT_HASH_FIELD_NUMBER: _ClassVar[int]
    CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    STATE_DATA_FIELD_NUMBER: _ClassVar[int]
    REPLAY_VERSION_FIELD_NUMBER: _ClassVar[int]
    KEY_EPOCH_FIELD_NUMBER: _ClassVar[int]
    AUTHORS_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    OUTCOMES_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    height: int
    prev_checkpoint_hash: bytes
    config_hash: bytes
    state_data: bytes
    replay_version: int
    key_epoch: int
    authors: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    sequence: SOSequenceHead
    outcomes: SOCheckpointOutcomes
    def __init__(self, shared_object_id: _Optional[str] = ..., height: _Optional[int] = ..., prev_checkpoint_hash: _Optional[bytes] = ..., config_hash: _Optional[bytes] = ..., state_data: _Optional[bytes] = ..., replay_version: _Optional[int] = ..., key_epoch: _Optional[int] = ..., authors: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ..., sequence: _Optional[_Union[SOSequenceHead, _Mapping]] = ..., outcomes: _Optional[_Union[SOCheckpointOutcomes, _Mapping]] = ...) -> None: ...

class SOCheckpointOutcomes(_message.Message):
    __slots__ = ("refused", "prev_authors", "carried")
    REFUSED_FIELD_NUMBER: _ClassVar[int]
    PREV_AUTHORS_FIELD_NUMBER: _ClassVar[int]
    CARRIED_FIELD_NUMBER: _ClassVar[int]
    refused: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    prev_authors: SOCheckpointAuthors
    carried: _containers.RepeatedCompositeFieldContainer[SOCheckpointCarried]
    def __init__(self, refused: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ..., prev_authors: _Optional[_Union[SOCheckpointAuthors, _Mapping]] = ..., carried: _Optional[_Iterable[_Union[SOCheckpointCarried, _Mapping]]] = ...) -> None: ...

class SOCheckpointCarried(_message.Message):
    __slots__ = ("peer_id", "refused", "height")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    FROM_FIELD_NUMBER: _ClassVar[int]
    REFUSED_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    refused: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    height: int
    def __init__(self, peer_id: _Optional[str] = ..., refused: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ..., height: _Optional[int] = ..., **kwargs) -> None: ...

class SOCheckpointAuthors(_message.Message):
    __slots__ = ("authors",)
    AUTHORS_FIELD_NUMBER: _ClassVar[int]
    authors: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    def __init__(self, authors: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ...) -> None: ...

class SOOperationPosition(_message.Message):
    __slots__ = ("peer_id", "nonce", "op_hash")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    OP_HASH_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    nonce: int
    op_hash: bytes
    def __init__(self, peer_id: _Optional[str] = ..., nonce: _Optional[int] = ..., op_hash: _Optional[bytes] = ...) -> None: ...

class SOOperation(_message.Message):
    __slots__ = ("inner", "signature")
    INNER_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    inner: bytes
    signature: _peer_pb2.Signature
    def __init__(self, inner: _Optional[bytes] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ...) -> None: ...

class SOOperationInner(_message.Message):
    __slots__ = ("peer_id", "local_id", "nonce", "op_data", "shared_object_id", "protocol_version", "prev_op_hash", "parents", "config_hash", "key_epoch")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    LOCAL_ID_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    OP_DATA_FIELD_NUMBER: _ClassVar[int]
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    PROTOCOL_VERSION_FIELD_NUMBER: _ClassVar[int]
    PREV_OP_HASH_FIELD_NUMBER: _ClassVar[int]
    PARENTS_FIELD_NUMBER: _ClassVar[int]
    CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    KEY_EPOCH_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    local_id: str
    nonce: int
    op_data: bytes
    shared_object_id: str
    protocol_version: int
    prev_op_hash: bytes
    parents: _containers.RepeatedCompositeFieldContainer[SOOperationPosition]
    config_hash: bytes
    key_epoch: int
    def __init__(self, peer_id: _Optional[str] = ..., local_id: _Optional[str] = ..., nonce: _Optional[int] = ..., op_data: _Optional[bytes] = ..., shared_object_id: _Optional[str] = ..., protocol_version: _Optional[int] = ..., prev_op_hash: _Optional[bytes] = ..., parents: _Optional[_Iterable[_Union[SOOperationPosition, _Mapping]]] = ..., config_hash: _Optional[bytes] = ..., key_epoch: _Optional[int] = ...) -> None: ...

class SOOperationRef(_message.Message):
    __slots__ = ("peer_id", "nonce")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    NONCE_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    nonce: int
    def __init__(self, peer_id: _Optional[str] = ..., nonce: _Optional[int] = ...) -> None: ...

class SOOperationResult(_message.Message):
    __slots__ = ("op_ref", "success", "error_details")
    OP_REF_FIELD_NUMBER: _ClassVar[int]
    SUCCESS_FIELD_NUMBER: _ClassVar[int]
    ERROR_DETAILS_FIELD_NUMBER: _ClassVar[int]
    op_ref: SOOperationRef
    success: bool
    error_details: SOOperationRejectionErrorDetails
    def __init__(self, op_ref: _Optional[_Union[SOOperationRef, _Mapping]] = ..., success: _Optional[bool] = ..., error_details: _Optional[_Union[SOOperationRejectionErrorDetails, _Mapping]] = ...) -> None: ...

class SOOperationRejectionErrorDetails(_message.Message):
    __slots__ = ("error_msg", "missing_block")
    ERROR_MSG_FIELD_NUMBER: _ClassVar[int]
    MISSING_BLOCK_FIELD_NUMBER: _ClassVar[int]
    error_msg: str
    missing_block: bool
    def __init__(self, error_msg: _Optional[str] = ..., missing_block: _Optional[bool] = ...) -> None: ...

class SOGrant(_message.Message):
    __slots__ = ("peer_id", "inner_data", "signature")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    INNER_DATA_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    inner_data: bytes
    signature: _peer_pb2.Signature
    def __init__(self, peer_id: _Optional[str] = ..., inner_data: _Optional[bytes] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ...) -> None: ...

class SOGrantInner(_message.Message):
    __slots__ = ("transform_conf",)
    TRANSFORM_CONF_FIELD_NUMBER: _ClassVar[int]
    transform_conf: _transform_pb2.Config
    def __init__(self, transform_conf: _Optional[_Union[_transform_pb2.Config, _Mapping]] = ...) -> None: ...

class SOEntityRecoveryEnvelope(_message.Message):
    __slots__ = ("entity_id", "key_epoch", "config_chain_seqno", "config_chain_hash", "envelope_data")
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    KEY_EPOCH_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHAIN_SEQNO_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHAIN_HASH_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_DATA_FIELD_NUMBER: _ClassVar[int]
    entity_id: str
    key_epoch: int
    config_chain_seqno: int
    config_chain_hash: bytes
    envelope_data: bytes
    def __init__(self, entity_id: _Optional[str] = ..., key_epoch: _Optional[int] = ..., config_chain_seqno: _Optional[int] = ..., config_chain_hash: _Optional[bytes] = ..., envelope_data: _Optional[bytes] = ...) -> None: ...

class SOEntityRecoveryMaterial(_message.Message):
    __slots__ = ("entity_id", "role", "grant_inner")
    ENTITY_ID_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    GRANT_INNER_FIELD_NUMBER: _ClassVar[int]
    entity_id: str
    role: SOParticipantRole
    grant_inner: SOGrantInner
    def __init__(self, entity_id: _Optional[str] = ..., role: _Optional[_Union[SOParticipantRole, str]] = ..., grant_inner: _Optional[_Union[SOGrantInner, _Mapping]] = ...) -> None: ...

class SOQuorumRecoveryEnvelope(_message.Message):
    __slots__ = ("recovery_peer_id", "envelope_id", "threshold", "total_shares", "envelope_data", "shares_handed_out")
    RECOVERY_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_ID_FIELD_NUMBER: _ClassVar[int]
    THRESHOLD_FIELD_NUMBER: _ClassVar[int]
    TOTAL_SHARES_FIELD_NUMBER: _ClassVar[int]
    ENVELOPE_DATA_FIELD_NUMBER: _ClassVar[int]
    SHARES_HANDED_OUT_FIELD_NUMBER: _ClassVar[int]
    recovery_peer_id: str
    envelope_id: str
    threshold: int
    total_shares: int
    envelope_data: bytes
    shares_handed_out: bool
    def __init__(self, recovery_peer_id: _Optional[str] = ..., envelope_id: _Optional[str] = ..., threshold: _Optional[int] = ..., total_shares: _Optional[int] = ..., envelope_data: _Optional[bytes] = ..., shares_handed_out: _Optional[bool] = ...) -> None: ...

class SOQuorumRecoveryMaterial(_message.Message):
    __slots__ = ("shared_object_id", "recovery_priv_key_pem")
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    RECOVERY_PRIV_KEY_PEM_FIELD_NUMBER: _ClassVar[int]
    shared_object_id: str
    recovery_priv_key_pem: bytes
    def __init__(self, shared_object_id: _Optional[str] = ..., recovery_priv_key_pem: _Optional[bytes] = ...) -> None: ...

class SOSneakernetPackManifest(_message.Message):
    __slots__ = ("version", "shared_object_id", "since_ref", "base_config_hash", "base_config_seqno", "head_config_hash", "head_config_seqno", "head_checkpoint_height", "state_sha256", "config_changes_sha256", "block_count", "op_count")
    VERSION_FIELD_NUMBER: _ClassVar[int]
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    SINCE_REF_FIELD_NUMBER: _ClassVar[int]
    BASE_CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    BASE_CONFIG_SEQNO_FIELD_NUMBER: _ClassVar[int]
    HEAD_CONFIG_HASH_FIELD_NUMBER: _ClassVar[int]
    HEAD_CONFIG_SEQNO_FIELD_NUMBER: _ClassVar[int]
    HEAD_CHECKPOINT_HEIGHT_FIELD_NUMBER: _ClassVar[int]
    STATE_SHA256_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHANGES_SHA256_FIELD_NUMBER: _ClassVar[int]
    BLOCK_COUNT_FIELD_NUMBER: _ClassVar[int]
    OP_COUNT_FIELD_NUMBER: _ClassVar[int]
    version: int
    shared_object_id: str
    since_ref: str
    base_config_hash: bytes
    base_config_seqno: int
    head_config_hash: bytes
    head_config_seqno: int
    head_checkpoint_height: int
    state_sha256: bytes
    config_changes_sha256: bytes
    block_count: int
    op_count: int
    def __init__(self, version: _Optional[int] = ..., shared_object_id: _Optional[str] = ..., since_ref: _Optional[str] = ..., base_config_hash: _Optional[bytes] = ..., base_config_seqno: _Optional[int] = ..., head_config_hash: _Optional[bytes] = ..., head_config_seqno: _Optional[int] = ..., head_checkpoint_height: _Optional[int] = ..., state_sha256: _Optional[bytes] = ..., config_changes_sha256: _Optional[bytes] = ..., block_count: _Optional[int] = ..., op_count: _Optional[int] = ...) -> None: ...

class SOInvite(_message.Message):
    __slots__ = ("invite_id", "token_hash", "role", "target_peer_id", "max_uses", "uses", "expires_at", "revoked", "target_account_id", "approval_required", "participant_of")
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    TOKEN_HASH_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    TARGET_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    MAX_USES_FIELD_NUMBER: _ClassVar[int]
    USES_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    REVOKED_FIELD_NUMBER: _ClassVar[int]
    TARGET_ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    APPROVAL_REQUIRED_FIELD_NUMBER: _ClassVar[int]
    PARTICIPANT_OF_FIELD_NUMBER: _ClassVar[int]
    invite_id: str
    token_hash: bytes
    role: SOParticipantRole
    target_peer_id: str
    max_uses: int
    uses: int
    expires_at: _timestamp_pb2.Timestamp
    revoked: bool
    target_account_id: str
    approval_required: bool
    participant_of: SOInviteParticipation
    def __init__(self, invite_id: _Optional[str] = ..., token_hash: _Optional[bytes] = ..., role: _Optional[_Union[SOParticipantRole, str]] = ..., target_peer_id: _Optional[str] = ..., max_uses: _Optional[int] = ..., uses: _Optional[int] = ..., expires_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., revoked: _Optional[bool] = ..., target_account_id: _Optional[str] = ..., approval_required: _Optional[bool] = ..., participant_of: _Optional[_Union[SOInviteParticipation, _Mapping]] = ...) -> None: ...

class SOInviteParticipation(_message.Message):
    __slots__ = ("shared_object_ids",)
    SHARED_OBJECT_IDS_FIELD_NUMBER: _ClassVar[int]
    shared_object_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, shared_object_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class SOJoinRequest(_message.Message):
    __slots__ = ("join_response", "created_at", "storage_join_response")
    JOIN_RESPONSE_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    STORAGE_JOIN_RESPONSE_FIELD_NUMBER: _ClassVar[int]
    join_response: SOJoinResponse
    created_at: _timestamp_pb2.Timestamp
    storage_join_response: SOJoinResponse
    def __init__(self, join_response: _Optional[_Union[SOJoinResponse, _Mapping]] = ..., created_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., storage_join_response: _Optional[_Union[SOJoinResponse, _Mapping]] = ...) -> None: ...

class SOJoinRequestList(_message.Message):
    __slots__ = ("requests",)
    REQUESTS_FIELD_NUMBER: _ClassVar[int]
    requests: _containers.RepeatedCompositeFieldContainer[SOJoinRequest]
    def __init__(self, requests: _Optional[_Iterable[_Union[SOJoinRequest, _Mapping]]] = ...) -> None: ...

class SOState(_message.Message):
    __slots__ = ("config", "checkpoint", "key_epochs", "ops", "invites", "sequence", "control_messages")
    CONFIG_FIELD_NUMBER: _ClassVar[int]
    CHECKPOINT_FIELD_NUMBER: _ClassVar[int]
    KEY_EPOCHS_FIELD_NUMBER: _ClassVar[int]
    OPS_FIELD_NUMBER: _ClassVar[int]
    INVITES_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    CONTROL_MESSAGES_FIELD_NUMBER: _ClassVar[int]
    config: SharedObjectConfig
    checkpoint: SOCheckpoint
    key_epochs: _containers.RepeatedCompositeFieldContainer[SOKeyEpoch]
    ops: _containers.RepeatedCompositeFieldContainer[SOOperation]
    invites: _containers.RepeatedCompositeFieldContainer[SOInvite]
    sequence: _containers.RepeatedCompositeFieldContainer[SOSequence]
    control_messages: _containers.RepeatedCompositeFieldContainer[SOControlMessage]
    def __init__(self, config: _Optional[_Union[SharedObjectConfig, _Mapping]] = ..., checkpoint: _Optional[_Union[SOCheckpoint, _Mapping]] = ..., key_epochs: _Optional[_Iterable[_Union[SOKeyEpoch, _Mapping]]] = ..., ops: _Optional[_Iterable[_Union[SOOperation, _Mapping]]] = ..., invites: _Optional[_Iterable[_Union[SOInvite, _Mapping]]] = ..., sequence: _Optional[_Iterable[_Union[SOSequence, _Mapping]]] = ..., control_messages: _Optional[_Iterable[_Union[SOControlMessage, _Mapping]]] = ...) -> None: ...

class SOKeyEpoch(_message.Message):
    __slots__ = ("epoch", "grants", "config_chain_seqno")
    EPOCH_FIELD_NUMBER: _ClassVar[int]
    GRANTS_FIELD_NUMBER: _ClassVar[int]
    CONFIG_CHAIN_SEQNO_FIELD_NUMBER: _ClassVar[int]
    epoch: int
    grants: _containers.RepeatedCompositeFieldContainer[SOGrant]
    config_chain_seqno: int
    def __init__(self, epoch: _Optional[int] = ..., grants: _Optional[_Iterable[_Union[SOGrant, _Mapping]]] = ..., config_chain_seqno: _Optional[int] = ...) -> None: ...

class SOConfigChainResponse(_message.Message):
    __slots__ = ("config_changes", "key_epochs")
    CONFIG_CHANGES_FIELD_NUMBER: _ClassVar[int]
    KEY_EPOCHS_FIELD_NUMBER: _ClassVar[int]
    config_changes: _containers.RepeatedCompositeFieldContainer[SOConfigChange]
    key_epochs: _containers.RepeatedCompositeFieldContainer[SOKeyEpoch]
    def __init__(self, config_changes: _Optional[_Iterable[_Union[SOConfigChange, _Mapping]]] = ..., key_epochs: _Optional[_Iterable[_Union[SOKeyEpoch, _Mapping]]] = ...) -> None: ...

class SOInviteMessage(_message.Message):
    __slots__ = ("invite_id", "shared_object_id", "owner_peer_id", "provider_id", "token", "role", "target_peer_id", "expires_at", "max_uses", "signature", "transport_peer_id")
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    SHARED_OBJECT_ID_FIELD_NUMBER: _ClassVar[int]
    OWNER_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    PROVIDER_ID_FIELD_NUMBER: _ClassVar[int]
    TOKEN_FIELD_NUMBER: _ClassVar[int]
    ROLE_FIELD_NUMBER: _ClassVar[int]
    TARGET_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    MAX_USES_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    TRANSPORT_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    invite_id: str
    shared_object_id: str
    owner_peer_id: str
    provider_id: str
    token: bytes
    role: SOParticipantRole
    target_peer_id: str
    expires_at: _timestamp_pb2.Timestamp
    max_uses: int
    signature: _peer_pb2.Signature
    transport_peer_id: str
    def __init__(self, invite_id: _Optional[str] = ..., shared_object_id: _Optional[str] = ..., owner_peer_id: _Optional[str] = ..., provider_id: _Optional[str] = ..., token: _Optional[bytes] = ..., role: _Optional[_Union[SOParticipantRole, str]] = ..., target_peer_id: _Optional[str] = ..., expires_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., max_uses: _Optional[int] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ..., transport_peer_id: _Optional[str] = ...) -> None: ...

class SOJoinResponse(_message.Message):
    __slots__ = ("invite_id", "responder_peer_id", "responder_pubkey", "signature", "account_id")
    INVITE_ID_FIELD_NUMBER: _ClassVar[int]
    RESPONDER_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    RESPONDER_PUBKEY_FIELD_NUMBER: _ClassVar[int]
    SIGNATURE_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_ID_FIELD_NUMBER: _ClassVar[int]
    invite_id: str
    responder_peer_id: str
    responder_pubkey: bytes
    signature: _peer_pb2.Signature
    account_id: str
    def __init__(self, invite_id: _Optional[str] = ..., responder_peer_id: _Optional[str] = ..., responder_pubkey: _Optional[bytes] = ..., signature: _Optional[_Union[_peer_pb2.Signature, _Mapping]] = ..., account_id: _Optional[str] = ...) -> None: ...
