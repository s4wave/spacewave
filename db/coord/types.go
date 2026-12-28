package coord

// BackendKind identifies the storage backend behind a coordination capability.
type BackendKind string

const (
	// BackendKindUnknown means the backend was not identified.
	BackendKindUnknown BackendKind = ""
	// BackendKindInMemory identifies the in-memory coordinator.
	BackendKindInMemory BackendKind = "in-memory"
	// BackendKindBbolt identifies the bbolt coordinator adapter.
	BackendKindBbolt BackendKind = "bbolt"
	// BackendKindFileLock identifies the advisory file lock coordinator adapter.
	BackendKindFileLock BackendKind = "filelock"
	// BackendKindS4db identifies the s4db file coordinator.
	BackendKindS4db BackendKind = "s4db"
	// BackendKindRedis identifies the redis coordinator adapter.
	BackendKindRedis BackendKind = "redis"
	// BackendKindRPC identifies a remote coordinator adapter.
	BackendKindRPC BackendKind = "rpc"
	// BackendKindUnsupported identifies a backend with no direct coordinator.
	BackendKindUnsupported BackendKind = "unsupported"
)

// FallbackReason explains why a caller must use the proxy/RPC fallback path.
type FallbackReason string

const (
	// FallbackReasonNone means no fallback is required.
	FallbackReasonNone FallbackReason = ""
	// FallbackReasonUnsupported means the scoped backend has no coordinator.
	FallbackReasonUnsupported FallbackReason = "unsupported"
	// FallbackReasonDescriptorInvalid means a direct descriptor failed validation.
	FallbackReasonDescriptorInvalid FallbackReason = "descriptor-invalid"
	// FallbackReasonDescriptorStale means the direct descriptor was for an old generation.
	FallbackReasonDescriptorStale FallbackReason = "descriptor-stale"
)

// Scope identifies the coordinated ObjectStore or exclusion subject inside a Volume.
type Scope struct {
	// VolumeID is the owning Volume id.
	VolumeID string
	// ObjectStoreID is the ObjectStore id inside the Volume.
	ObjectStoreID string
	// ParticipantID identifies the process or handle performing the operation.
	ParticipantID string
	// Key identifies a caller-chosen exclusion subject inside the Volume.
	Key string
}
