package coord

// Capability describes direct coordination support for a scoped ObjectStore.
type Capability struct {
	// Supported is true when direct coordination is available.
	Supported bool
	// Backend identifies the backend that would coordinate the scope.
	Backend BackendKind
	// VolumeID is the owning Volume id.
	VolumeID string
	// ObjectStoreID is the ObjectStore id inside the Volume.
	ObjectStoreID string
	// Generation is the latest durable generation observed by the coordinator.
	Generation uint64
	// Generations is true when the scope carries durable generation fencing,
	// Snapshot, Publish, and Watch.
	Generations bool
	// DetectsLoss is true when the backend closes WriteLease.Done and reports
	// WriteLease.Err on involuntary loss.
	DetectsLoss bool
	// FallbackReason explains why Supported is false.
	FallbackReason FallbackReason
}
