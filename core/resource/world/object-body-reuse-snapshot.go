package resource_world

// ObjectBodyReuseSnapshot is a point-in-time copy of bounded object body reuse
// counters. Every counter uses anonymous process-local hashes and never records
// object keys, credentials, peer IDs, or body payloads.
type ObjectBodyReuseSnapshot struct {
	// Requests counts completed or in-progress GetObjectBodiesBatch calls.
	Requests uint64
	// Pages counts streamed GetObjectBodiesBatch response pages.
	Pages uint64
	// ReturnedBodies counts returned ObjectBody entries with Exists set.
	ReturnedBodies uint64
	// ReturnedBodyBytes counts serialized body bytes returned across pages.
	ReturnedBodyBytes uint64
	// SameSubscriberSameSnapshotRepeats counts unchanged object revisions read
	// again by the same subscriber and access scope at the same World seqno.
	SameSubscriberSameSnapshotRepeats uint64
	// SameSubscriberCrossSnapshotRepeats counts unchanged object revisions read
	// again by the same subscriber and access scope across a later World seqno.
	SameSubscriberCrossSnapshotRepeats uint64
	// SameSubscriberUnchangedBytes counts body bytes returned for unchanged
	// object revisions repeated by the same subscriber and access scope.
	SameSubscriberUnchangedBytes uint64
	// CrossSubscriberSameRevRepeats counts object revisions read by a different
	// subscriber than the one that first observed that revision in the window.
	CrossSubscriberSameRevRepeats uint64
	// CrossSubscriberSameBytesRepeats counts non-empty bodies whose bytes match
	// a body previously read by a different subscriber in the window.
	CrossSubscriberSameBytesRepeats uint64
	// CrossSubscriberSharedBytes counts body bytes for cross-subscriber matches.
	CrossSubscriberSharedBytes uint64
	// ScopeChanges counts times a subscriber presented a different access scope
	// hash than on its previous observation in the window.
	ScopeChanges uint64
	// Evictions counts entries evicted to keep tracking maps within their cap.
	Evictions uint64
}
