from core.session import session_pb2 as _session_pb2
from core.provider import provider_pb2 as _provider_pb2
from core.sobject import sobject_pb2 as _sobject_pb2
from db.block.store.s3 import s3_pb2 as _s3_pb2
from net.peer import peer_pb2 as _peer_pb2
from sdk.command import command_pb2 as _command_pb2
from sdk.secret import secret_pb2 as _secret_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class AccountSettings(_message.Message):
    __slots__ = ("display_name", "paired_devices", "entity_keypairs", "session_presentations", "keybinding_overrides", "sessions", "catalog", "transition", "accepted_migrations", "storage_backends", "default_storage_backend_id", "block_store_placements", "storage_releases", "developer_space_id", "plugin_ids")
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    PAIRED_DEVICES_FIELD_NUMBER: _ClassVar[int]
    ENTITY_KEYPAIRS_FIELD_NUMBER: _ClassVar[int]
    SESSION_PRESENTATIONS_FIELD_NUMBER: _ClassVar[int]
    KEYBINDING_OVERRIDES_FIELD_NUMBER: _ClassVar[int]
    SESSIONS_FIELD_NUMBER: _ClassVar[int]
    CATALOG_FIELD_NUMBER: _ClassVar[int]
    TRANSITION_FIELD_NUMBER: _ClassVar[int]
    ACCEPTED_MIGRATIONS_FIELD_NUMBER: _ClassVar[int]
    STORAGE_BACKENDS_FIELD_NUMBER: _ClassVar[int]
    DEFAULT_STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    BLOCK_STORE_PLACEMENTS_FIELD_NUMBER: _ClassVar[int]
    STORAGE_RELEASES_FIELD_NUMBER: _ClassVar[int]
    DEVELOPER_SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    PLUGIN_IDS_FIELD_NUMBER: _ClassVar[int]
    display_name: str
    paired_devices: _containers.RepeatedCompositeFieldContainer[PairedDevice]
    entity_keypairs: _containers.RepeatedCompositeFieldContainer[_session_pb2.EntityKeypair]
    session_presentations: _containers.RepeatedCompositeFieldContainer[SessionPresentation]
    keybinding_overrides: _command_pb2.KeybindingOverrideSet
    sessions: _containers.RepeatedCompositeFieldContainer[AccountSession]
    catalog: _containers.RepeatedCompositeFieldContainer[AccountCatalogEntry]
    transition: _provider_pb2.AccountTransition
    accepted_migrations: _containers.RepeatedCompositeFieldContainer[_provider_pb2.AccountTransition]
    storage_backends: _containers.RepeatedCompositeFieldContainer[StorageBackend]
    default_storage_backend_id: str
    block_store_placements: _containers.RepeatedCompositeFieldContainer[BlockStorePlacement]
    storage_releases: _containers.RepeatedCompositeFieldContainer[BlockStorePlacement]
    developer_space_id: str
    plugin_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, display_name: _Optional[str] = ..., paired_devices: _Optional[_Iterable[_Union[PairedDevice, _Mapping]]] = ..., entity_keypairs: _Optional[_Iterable[_Union[_session_pb2.EntityKeypair, _Mapping]]] = ..., session_presentations: _Optional[_Iterable[_Union[SessionPresentation, _Mapping]]] = ..., keybinding_overrides: _Optional[_Union[_command_pb2.KeybindingOverrideSet, _Mapping]] = ..., sessions: _Optional[_Iterable[_Union[AccountSession, _Mapping]]] = ..., catalog: _Optional[_Iterable[_Union[AccountCatalogEntry, _Mapping]]] = ..., transition: _Optional[_Union[_provider_pb2.AccountTransition, _Mapping]] = ..., accepted_migrations: _Optional[_Iterable[_Union[_provider_pb2.AccountTransition, _Mapping]]] = ..., storage_backends: _Optional[_Iterable[_Union[StorageBackend, _Mapping]]] = ..., default_storage_backend_id: _Optional[str] = ..., block_store_placements: _Optional[_Iterable[_Union[BlockStorePlacement, _Mapping]]] = ..., storage_releases: _Optional[_Iterable[_Union[BlockStorePlacement, _Mapping]]] = ..., developer_space_id: _Optional[str] = ..., plugin_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class StorageBackend(_message.Message):
    __slots__ = ("id", "display_name", "s3", "credential", "sql", "ftps", "gdrive")
    ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    S3_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_FIELD_NUMBER: _ClassVar[int]
    SQL_FIELD_NUMBER: _ClassVar[int]
    FTPS_FIELD_NUMBER: _ClassVar[int]
    GDRIVE_FIELD_NUMBER: _ClassVar[int]
    id: str
    display_name: str
    s3: S3Location
    credential: _secret_pb2.Secret
    sql: SqlLocation
    ftps: FtpsLocation
    gdrive: GdriveLocation
    def __init__(self, id: _Optional[str] = ..., display_name: _Optional[str] = ..., s3: _Optional[_Union[S3Location, _Mapping]] = ..., credential: _Optional[_Union[_secret_pb2.Secret, _Mapping]] = ..., sql: _Optional[_Union[SqlLocation, _Mapping]] = ..., ftps: _Optional[_Union[FtpsLocation, _Mapping]] = ..., gdrive: _Optional[_Union[GdriveLocation, _Mapping]] = ...) -> None: ...

class GdriveLocation(_message.Message):
    __slots__ = ("root_folder_id", "account_label")
    ROOT_FOLDER_ID_FIELD_NUMBER: _ClassVar[int]
    ACCOUNT_LABEL_FIELD_NUMBER: _ClassVar[int]
    root_folder_id: str
    account_label: str
    def __init__(self, root_folder_id: _Optional[str] = ..., account_label: _Optional[str] = ...) -> None: ...

class FtpsLocation(_message.Message):
    __slots__ = ("host", "port", "netrc_path", "root", "prefix", "max_conns", "conns_per_login", "sftp", "host_key", "ftps_port", "merge_tail_bytes", "sole_writer")
    HOST_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    NETRC_PATH_FIELD_NUMBER: _ClassVar[int]
    ROOT_FIELD_NUMBER: _ClassVar[int]
    PREFIX_FIELD_NUMBER: _ClassVar[int]
    MAX_CONNS_FIELD_NUMBER: _ClassVar[int]
    CONNS_PER_LOGIN_FIELD_NUMBER: _ClassVar[int]
    SFTP_FIELD_NUMBER: _ClassVar[int]
    HOST_KEY_FIELD_NUMBER: _ClassVar[int]
    FTPS_PORT_FIELD_NUMBER: _ClassVar[int]
    MERGE_TAIL_BYTES_FIELD_NUMBER: _ClassVar[int]
    SOLE_WRITER_FIELD_NUMBER: _ClassVar[int]
    host: str
    port: int
    netrc_path: str
    root: str
    prefix: str
    max_conns: int
    conns_per_login: int
    sftp: bool
    host_key: str
    ftps_port: int
    merge_tail_bytes: int
    sole_writer: bool
    def __init__(self, host: _Optional[str] = ..., port: _Optional[int] = ..., netrc_path: _Optional[str] = ..., root: _Optional[str] = ..., prefix: _Optional[str] = ..., max_conns: _Optional[int] = ..., conns_per_login: _Optional[int] = ..., sftp: _Optional[bool] = ..., host_key: _Optional[str] = ..., ftps_port: _Optional[int] = ..., merge_tail_bytes: _Optional[int] = ..., sole_writer: _Optional[bool] = ...) -> None: ...

class SqlLocation(_message.Message):
    __slots__ = ("host", "port", "database", "table_prefix", "tls", "tls_cert_sha256")
    HOST_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    TABLE_PREFIX_FIELD_NUMBER: _ClassVar[int]
    TLS_FIELD_NUMBER: _ClassVar[int]
    TLS_CERT_SHA256_FIELD_NUMBER: _ClassVar[int]
    host: str
    port: int
    database: str
    table_prefix: str
    tls: bool
    tls_cert_sha256: str
    def __init__(self, host: _Optional[str] = ..., port: _Optional[int] = ..., database: _Optional[str] = ..., table_prefix: _Optional[str] = ..., tls: _Optional[bool] = ..., tls_cert_sha256: _Optional[str] = ...) -> None: ...

class S3Location(_message.Message):
    __slots__ = ("endpoint", "region", "bucket", "object_prefix", "disable_ssl", "pricing", "keep_packs", "index_only", "max_pack_bytes", "linger_seconds", "public_url")
    ENDPOINT_FIELD_NUMBER: _ClassVar[int]
    REGION_FIELD_NUMBER: _ClassVar[int]
    BUCKET_FIELD_NUMBER: _ClassVar[int]
    OBJECT_PREFIX_FIELD_NUMBER: _ClassVar[int]
    DISABLE_SSL_FIELD_NUMBER: _ClassVar[int]
    PRICING_FIELD_NUMBER: _ClassVar[int]
    KEEP_PACKS_FIELD_NUMBER: _ClassVar[int]
    INDEX_ONLY_FIELD_NUMBER: _ClassVar[int]
    MAX_PACK_BYTES_FIELD_NUMBER: _ClassVar[int]
    LINGER_SECONDS_FIELD_NUMBER: _ClassVar[int]
    PUBLIC_URL_FIELD_NUMBER: _ClassVar[int]
    endpoint: str
    region: str
    bucket: str
    object_prefix: str
    disable_ssl: bool
    pricing: _s3_pb2.Pricing
    keep_packs: bool
    index_only: bool
    max_pack_bytes: int
    linger_seconds: int
    public_url: str
    def __init__(self, endpoint: _Optional[str] = ..., region: _Optional[str] = ..., bucket: _Optional[str] = ..., object_prefix: _Optional[str] = ..., disable_ssl: _Optional[bool] = ..., pricing: _Optional[_Union[_s3_pb2.Pricing, _Mapping]] = ..., keep_packs: _Optional[bool] = ..., index_only: _Optional[bool] = ..., max_pack_bytes: _Optional[int] = ..., linger_seconds: _Optional[int] = ..., public_url: _Optional[str] = ...) -> None: ...

class BlockStorePlacement(_message.Message):
    __slots__ = ("block_store_id", "storage_backend_id", "cache", "fallback_storage_backend_id")
    BLOCK_STORE_ID_FIELD_NUMBER: _ClassVar[int]
    STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    CACHE_FIELD_NUMBER: _ClassVar[int]
    FALLBACK_STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    block_store_id: str
    storage_backend_id: str
    cache: BlockStoreCache
    fallback_storage_backend_id: str
    def __init__(self, block_store_id: _Optional[str] = ..., storage_backend_id: _Optional[str] = ..., cache: _Optional[_Union[BlockStoreCache, _Mapping]] = ..., fallback_storage_backend_id: _Optional[str] = ...) -> None: ...

class BlockStoreCache(_message.Message):
    __slots__ = ("settle_seconds", "max_pending_bytes", "resident_high_bytes", "resident_low_bytes", "skip_backfill", "max_upload_reads", "upload_read_slow_millis", "fill_queue_bytes")
    SETTLE_SECONDS_FIELD_NUMBER: _ClassVar[int]
    MAX_PENDING_BYTES_FIELD_NUMBER: _ClassVar[int]
    RESIDENT_HIGH_BYTES_FIELD_NUMBER: _ClassVar[int]
    RESIDENT_LOW_BYTES_FIELD_NUMBER: _ClassVar[int]
    SKIP_BACKFILL_FIELD_NUMBER: _ClassVar[int]
    MAX_UPLOAD_READS_FIELD_NUMBER: _ClassVar[int]
    UPLOAD_READ_SLOW_MILLIS_FIELD_NUMBER: _ClassVar[int]
    FILL_QUEUE_BYTES_FIELD_NUMBER: _ClassVar[int]
    settle_seconds: int
    max_pending_bytes: int
    resident_high_bytes: int
    resident_low_bytes: int
    skip_backfill: bool
    max_upload_reads: int
    upload_read_slow_millis: int
    fill_queue_bytes: int
    def __init__(self, settle_seconds: _Optional[int] = ..., max_pending_bytes: _Optional[int] = ..., resident_high_bytes: _Optional[int] = ..., resident_low_bytes: _Optional[int] = ..., skip_backfill: _Optional[bool] = ..., max_upload_reads: _Optional[int] = ..., upload_read_slow_millis: _Optional[int] = ..., fill_queue_bytes: _Optional[int] = ...) -> None: ...

class AccountSession(_message.Message):
    __slots__ = ("peer_id", "storage_peer_id", "revoked", "revoked_by_storage_peer_id", "peer_key_bundle", "storage_key_bundle")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    STORAGE_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    REVOKED_FIELD_NUMBER: _ClassVar[int]
    REVOKED_BY_STORAGE_PEER_ID_FIELD_NUMBER: _ClassVar[int]
    PEER_KEY_BUNDLE_FIELD_NUMBER: _ClassVar[int]
    STORAGE_KEY_BUNDLE_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    storage_peer_id: str
    revoked: bool
    revoked_by_storage_peer_id: str
    peer_key_bundle: _peer_pb2.PeerKeyBundle
    storage_key_bundle: _peer_pb2.PeerKeyBundle
    def __init__(self, peer_id: _Optional[str] = ..., storage_peer_id: _Optional[str] = ..., revoked: _Optional[bool] = ..., revoked_by_storage_peer_id: _Optional[str] = ..., peer_key_bundle: _Optional[_Union[_peer_pb2.PeerKeyBundle, _Mapping]] = ..., storage_key_bundle: _Optional[_Union[_peer_pb2.PeerKeyBundle, _Mapping]] = ...) -> None: ...

class AccountCatalogEntry(_message.Message):
    __slots__ = ("entry", "deleted", "deleted_generations")
    ENTRY_FIELD_NUMBER: _ClassVar[int]
    DELETED_FIELD_NUMBER: _ClassVar[int]
    DELETED_GENERATIONS_FIELD_NUMBER: _ClassVar[int]
    entry: _sobject_pb2.SharedObjectListEntry
    deleted: bool
    deleted_generations: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, entry: _Optional[_Union[_sobject_pb2.SharedObjectListEntry, _Mapping]] = ..., deleted: _Optional[bool] = ..., deleted_generations: _Optional[_Iterable[str]] = ...) -> None: ...

class PairedDevice(_message.Message):
    __slots__ = ("peer_id", "display_name", "paired_at", "storage_peer_ids")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    PAIRED_AT_FIELD_NUMBER: _ClassVar[int]
    STORAGE_PEER_IDS_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    display_name: str
    paired_at: int
    storage_peer_ids: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, peer_id: _Optional[str] = ..., display_name: _Optional[str] = ..., paired_at: _Optional[int] = ..., storage_peer_ids: _Optional[_Iterable[str]] = ...) -> None: ...

class SessionPresentation(_message.Message):
    __slots__ = ("peer_id", "label", "device_type", "client_name", "os", "location")
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    LABEL_FIELD_NUMBER: _ClassVar[int]
    DEVICE_TYPE_FIELD_NUMBER: _ClassVar[int]
    CLIENT_NAME_FIELD_NUMBER: _ClassVar[int]
    OS_FIELD_NUMBER: _ClassVar[int]
    LOCATION_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    label: str
    device_type: str
    client_name: str
    os: str
    location: str
    def __init__(self, peer_id: _Optional[str] = ..., label: _Optional[str] = ..., device_type: _Optional[str] = ..., client_name: _Optional[str] = ..., os: _Optional[str] = ..., location: _Optional[str] = ...) -> None: ...

class AccountSettingsOp(_message.Message):
    __slots__ = ("update_display_name", "add_paired_device", "remove_paired_device", "add_entity_keypair", "remove_entity_keypair", "upsert_session_presentation", "remove_session_presentation", "replace_keybinding_override_set", "upsert_account_session", "upsert_catalog_entry", "accept_account_migration", "commit_account_transition", "upsert_storage_backend", "remove_storage_backend", "set_default_storage_backend", "set_block_store_placement", "complete_storage_release", "set_developer_space", "add_plugin", "remove_plugin")
    UPDATE_DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    ADD_PAIRED_DEVICE_FIELD_NUMBER: _ClassVar[int]
    REMOVE_PAIRED_DEVICE_FIELD_NUMBER: _ClassVar[int]
    ADD_ENTITY_KEYPAIR_FIELD_NUMBER: _ClassVar[int]
    REMOVE_ENTITY_KEYPAIR_FIELD_NUMBER: _ClassVar[int]
    UPSERT_SESSION_PRESENTATION_FIELD_NUMBER: _ClassVar[int]
    REMOVE_SESSION_PRESENTATION_FIELD_NUMBER: _ClassVar[int]
    REPLACE_KEYBINDING_OVERRIDE_SET_FIELD_NUMBER: _ClassVar[int]
    UPSERT_ACCOUNT_SESSION_FIELD_NUMBER: _ClassVar[int]
    UPSERT_CATALOG_ENTRY_FIELD_NUMBER: _ClassVar[int]
    ACCEPT_ACCOUNT_MIGRATION_FIELD_NUMBER: _ClassVar[int]
    COMMIT_ACCOUNT_TRANSITION_FIELD_NUMBER: _ClassVar[int]
    UPSERT_STORAGE_BACKEND_FIELD_NUMBER: _ClassVar[int]
    REMOVE_STORAGE_BACKEND_FIELD_NUMBER: _ClassVar[int]
    SET_DEFAULT_STORAGE_BACKEND_FIELD_NUMBER: _ClassVar[int]
    SET_BLOCK_STORE_PLACEMENT_FIELD_NUMBER: _ClassVar[int]
    COMPLETE_STORAGE_RELEASE_FIELD_NUMBER: _ClassVar[int]
    SET_DEVELOPER_SPACE_FIELD_NUMBER: _ClassVar[int]
    ADD_PLUGIN_FIELD_NUMBER: _ClassVar[int]
    REMOVE_PLUGIN_FIELD_NUMBER: _ClassVar[int]
    update_display_name: UpdateDisplayNameOp
    add_paired_device: PairedDevice
    remove_paired_device: RemovePairedDeviceOp
    add_entity_keypair: _session_pb2.EntityKeypair
    remove_entity_keypair: RemoveEntityKeypairOp
    upsert_session_presentation: SessionPresentation
    remove_session_presentation: RemoveSessionPresentationOp
    replace_keybinding_override_set: ReplaceKeybindingOverrideSetOp
    upsert_account_session: AccountSession
    upsert_catalog_entry: AccountCatalogEntry
    accept_account_migration: _provider_pb2.AccountTransition
    commit_account_transition: _provider_pb2.AccountTransition
    upsert_storage_backend: StorageBackend
    remove_storage_backend: RemoveStorageBackendOp
    set_default_storage_backend: SetDefaultStorageBackendOp
    set_block_store_placement: BlockStorePlacement
    complete_storage_release: BlockStorePlacement
    set_developer_space: SetDeveloperSpaceOp
    add_plugin: AccountPluginOp
    remove_plugin: AccountPluginOp
    def __init__(self, update_display_name: _Optional[_Union[UpdateDisplayNameOp, _Mapping]] = ..., add_paired_device: _Optional[_Union[PairedDevice, _Mapping]] = ..., remove_paired_device: _Optional[_Union[RemovePairedDeviceOp, _Mapping]] = ..., add_entity_keypair: _Optional[_Union[_session_pb2.EntityKeypair, _Mapping]] = ..., remove_entity_keypair: _Optional[_Union[RemoveEntityKeypairOp, _Mapping]] = ..., upsert_session_presentation: _Optional[_Union[SessionPresentation, _Mapping]] = ..., remove_session_presentation: _Optional[_Union[RemoveSessionPresentationOp, _Mapping]] = ..., replace_keybinding_override_set: _Optional[_Union[ReplaceKeybindingOverrideSetOp, _Mapping]] = ..., upsert_account_session: _Optional[_Union[AccountSession, _Mapping]] = ..., upsert_catalog_entry: _Optional[_Union[AccountCatalogEntry, _Mapping]] = ..., accept_account_migration: _Optional[_Union[_provider_pb2.AccountTransition, _Mapping]] = ..., commit_account_transition: _Optional[_Union[_provider_pb2.AccountTransition, _Mapping]] = ..., upsert_storage_backend: _Optional[_Union[StorageBackend, _Mapping]] = ..., remove_storage_backend: _Optional[_Union[RemoveStorageBackendOp, _Mapping]] = ..., set_default_storage_backend: _Optional[_Union[SetDefaultStorageBackendOp, _Mapping]] = ..., set_block_store_placement: _Optional[_Union[BlockStorePlacement, _Mapping]] = ..., complete_storage_release: _Optional[_Union[BlockStorePlacement, _Mapping]] = ..., set_developer_space: _Optional[_Union[SetDeveloperSpaceOp, _Mapping]] = ..., add_plugin: _Optional[_Union[AccountPluginOp, _Mapping]] = ..., remove_plugin: _Optional[_Union[AccountPluginOp, _Mapping]] = ...) -> None: ...

class AccountPluginOp(_message.Message):
    __slots__ = ("plugin_id",)
    PLUGIN_ID_FIELD_NUMBER: _ClassVar[int]
    plugin_id: str
    def __init__(self, plugin_id: _Optional[str] = ...) -> None: ...

class SetDeveloperSpaceOp(_message.Message):
    __slots__ = ("space_id", "previous_space_id")
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    PREVIOUS_SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    space_id: str
    previous_space_id: str
    def __init__(self, space_id: _Optional[str] = ..., previous_space_id: _Optional[str] = ...) -> None: ...

class RemoveStorageBackendOp(_message.Message):
    __slots__ = ("storage_backend_id",)
    STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    storage_backend_id: str
    def __init__(self, storage_backend_id: _Optional[str] = ...) -> None: ...

class SetDefaultStorageBackendOp(_message.Message):
    __slots__ = ("storage_backend_id",)
    STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    storage_backend_id: str
    def __init__(self, storage_backend_id: _Optional[str] = ...) -> None: ...

class ReplaceKeybindingOverrideSetOp(_message.Message):
    __slots__ = ("expected_override_set", "override_set")
    EXPECTED_OVERRIDE_SET_FIELD_NUMBER: _ClassVar[int]
    OVERRIDE_SET_FIELD_NUMBER: _ClassVar[int]
    expected_override_set: _command_pb2.KeybindingOverrideSet
    override_set: _command_pb2.KeybindingOverrideSet
    def __init__(self, expected_override_set: _Optional[_Union[_command_pb2.KeybindingOverrideSet, _Mapping]] = ..., override_set: _Optional[_Union[_command_pb2.KeybindingOverrideSet, _Mapping]] = ...) -> None: ...

class UpdateDisplayNameOp(_message.Message):
    __slots__ = ("display_name",)
    DISPLAY_NAME_FIELD_NUMBER: _ClassVar[int]
    display_name: str
    def __init__(self, display_name: _Optional[str] = ...) -> None: ...

class RemoveEntityKeypairOp(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class RemovePairedDeviceOp(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class RemoveSessionPresentationOp(_message.Message):
    __slots__ = ("peer_id",)
    PEER_ID_FIELD_NUMBER: _ClassVar[int]
    peer_id: str
    def __init__(self, peer_id: _Optional[str] = ...) -> None: ...

class SpaceBackup(_message.Message):
    __slots__ = ("id", "space_id", "storage_backend_id", "min_interval_seconds", "automatic", "schedule_time_of_day")
    ID_FIELD_NUMBER: _ClassVar[int]
    SPACE_ID_FIELD_NUMBER: _ClassVar[int]
    STORAGE_BACKEND_ID_FIELD_NUMBER: _ClassVar[int]
    MIN_INTERVAL_SECONDS_FIELD_NUMBER: _ClassVar[int]
    AUTOMATIC_FIELD_NUMBER: _ClassVar[int]
    SCHEDULE_TIME_OF_DAY_FIELD_NUMBER: _ClassVar[int]
    id: str
    space_id: str
    storage_backend_id: str
    min_interval_seconds: int
    automatic: bool
    schedule_time_of_day: str
    def __init__(self, id: _Optional[str] = ..., space_id: _Optional[str] = ..., storage_backend_id: _Optional[str] = ..., min_interval_seconds: _Optional[int] = ..., automatic: _Optional[bool] = ..., schedule_time_of_day: _Optional[str] = ...) -> None: ...

class SpaceBackupProgress(_message.Message):
    __slots__ = ("read", "read_bytes", "held", "written", "written_bytes", "packs", "proven", "holes", "complete", "queued")
    class HolesEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: int
        def __init__(self, key: _Optional[str] = ..., value: _Optional[int] = ...) -> None: ...
    READ_FIELD_NUMBER: _ClassVar[int]
    READ_BYTES_FIELD_NUMBER: _ClassVar[int]
    HELD_FIELD_NUMBER: _ClassVar[int]
    WRITTEN_FIELD_NUMBER: _ClassVar[int]
    WRITTEN_BYTES_FIELD_NUMBER: _ClassVar[int]
    PACKS_FIELD_NUMBER: _ClassVar[int]
    PROVEN_FIELD_NUMBER: _ClassVar[int]
    HOLES_FIELD_NUMBER: _ClassVar[int]
    COMPLETE_FIELD_NUMBER: _ClassVar[int]
    QUEUED_FIELD_NUMBER: _ClassVar[int]
    read: int
    read_bytes: int
    held: int
    written: int
    written_bytes: int
    packs: int
    proven: int
    holes: _containers.ScalarMap[str, int]
    complete: bool
    queued: bool
    def __init__(self, read: _Optional[int] = ..., read_bytes: _Optional[int] = ..., held: _Optional[int] = ..., written: _Optional[int] = ..., written_bytes: _Optional[int] = ..., packs: _Optional[int] = ..., proven: _Optional[int] = ..., holes: _Optional[_Mapping[str, int]] = ..., complete: _Optional[bool] = ..., queued: _Optional[bool] = ...) -> None: ...

class SpaceBackupIndexInfo(_message.Message):
    __slots__ = ("key", "seqno", "published_unix_seconds")
    KEY_FIELD_NUMBER: _ClassVar[int]
    SEQNO_FIELD_NUMBER: _ClassVar[int]
    PUBLISHED_UNIX_SECONDS_FIELD_NUMBER: _ClassVar[int]
    key: str
    seqno: int
    published_unix_seconds: int
    def __init__(self, key: _Optional[str] = ..., seqno: _Optional[int] = ..., published_unix_seconds: _Optional[int] = ...) -> None: ...

class SpaceBackupHole(_message.Message):
    __slots__ = ("ref", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: str
    reason: str
    def __init__(self, ref: _Optional[str] = ..., reason: _Optional[str] = ...) -> None: ...

class SpaceBackupIncomplete(_message.Message):
    __slots__ = ("progress", "hole_count", "holes")
    PROGRESS_FIELD_NUMBER: _ClassVar[int]
    HOLE_COUNT_FIELD_NUMBER: _ClassVar[int]
    HOLES_FIELD_NUMBER: _ClassVar[int]
    progress: SpaceBackupProgress
    hole_count: int
    holes: _containers.RepeatedCompositeFieldContainer[SpaceBackupHole]
    def __init__(self, progress: _Optional[_Union[SpaceBackupProgress, _Mapping]] = ..., hole_count: _Optional[int] = ..., holes: _Optional[_Iterable[_Union[SpaceBackupHole, _Mapping]]] = ...) -> None: ...

class SpaceBackupWaiting(_message.Message):
    __slots__ = ("resume_unix_seconds",)
    RESUME_UNIX_SECONDS_FIELD_NUMBER: _ClassVar[int]
    resume_unix_seconds: int
    def __init__(self, resume_unix_seconds: _Optional[int] = ...) -> None: ...

class SpaceBackupFailure(_message.Message):
    __slots__ = ("message",)
    MESSAGE_FIELD_NUMBER: _ClassVar[int]
    message: str
    def __init__(self, message: _Optional[str] = ...) -> None: ...

class SpaceBackupIdle(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class SpaceBackupState(_message.Message):
    __slots__ = ("backup", "run_sequence", "newest_index", "idle", "copying", "up_to_date", "incomplete", "waiting_upload_limit", "waiting_quota", "waiting_sign_in", "failed")
    BACKUP_FIELD_NUMBER: _ClassVar[int]
    RUN_SEQUENCE_FIELD_NUMBER: _ClassVar[int]
    NEWEST_INDEX_FIELD_NUMBER: _ClassVar[int]
    IDLE_FIELD_NUMBER: _ClassVar[int]
    COPYING_FIELD_NUMBER: _ClassVar[int]
    UP_TO_DATE_FIELD_NUMBER: _ClassVar[int]
    INCOMPLETE_FIELD_NUMBER: _ClassVar[int]
    WAITING_UPLOAD_LIMIT_FIELD_NUMBER: _ClassVar[int]
    WAITING_QUOTA_FIELD_NUMBER: _ClassVar[int]
    WAITING_SIGN_IN_FIELD_NUMBER: _ClassVar[int]
    FAILED_FIELD_NUMBER: _ClassVar[int]
    backup: SpaceBackup
    run_sequence: int
    newest_index: SpaceBackupIndexInfo
    idle: SpaceBackupIdle
    copying: SpaceBackupProgress
    up_to_date: SpaceBackupIndexInfo
    incomplete: SpaceBackupIncomplete
    waiting_upload_limit: SpaceBackupWaiting
    waiting_quota: SpaceBackupWaiting
    waiting_sign_in: SpaceBackupWaiting
    failed: SpaceBackupFailure
    def __init__(self, backup: _Optional[_Union[SpaceBackup, _Mapping]] = ..., run_sequence: _Optional[int] = ..., newest_index: _Optional[_Union[SpaceBackupIndexInfo, _Mapping]] = ..., idle: _Optional[_Union[SpaceBackupIdle, _Mapping]] = ..., copying: _Optional[_Union[SpaceBackupProgress, _Mapping]] = ..., up_to_date: _Optional[_Union[SpaceBackupIndexInfo, _Mapping]] = ..., incomplete: _Optional[_Union[SpaceBackupIncomplete, _Mapping]] = ..., waiting_upload_limit: _Optional[_Union[SpaceBackupWaiting, _Mapping]] = ..., waiting_quota: _Optional[_Union[SpaceBackupWaiting, _Mapping]] = ..., waiting_sign_in: _Optional[_Union[SpaceBackupWaiting, _Mapping]] = ..., failed: _Optional[_Union[SpaceBackupFailure, _Mapping]] = ...) -> None: ...

class SpaceBackupList(_message.Message):
    __slots__ = ("backups",)
    BACKUPS_FIELD_NUMBER: _ClassVar[int]
    backups: _containers.RepeatedCompositeFieldContainer[SpaceBackupState]
    def __init__(self, backups: _Optional[_Iterable[_Union[SpaceBackupState, _Mapping]]] = ...) -> None: ...
