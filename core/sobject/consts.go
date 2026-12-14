package sobject

const (
	// MaxBlockRefSize is the maximum size in bytes for block references.
	MaxBlockRefSize = 256

	// MaxInnerDataSize is the maximum size in bytes for inner data.
	MaxInnerDataSize = 1024 * 1024 // 1 MB

	// MaxBatchSize is the size in bytes at which a long-running write commits
	// its batch and continues in the next. It is half of MaxInnerDataSize,
	// leaving room for the entries the size accounting does not count and for
	// the operation envelope.
	MaxBatchSize = MaxInnerDataSize / 2

	// MaxOperations is the maximum number of operations above the checkpoint.
	MaxOperations = 65536

	// MaxPendingBytes bounds the total encoded bytes of pending operations
	// above the checkpoint for one shared object, matching Spacewave Cloud.
	// It bounds only what a replica accepts from others: Validate on pulled
	// Cloud state and invitations, AddOperation on Cloud change log entries,
	// and the peer snapshot merge, which takes each author's longest nonce
	// prefix within the caps and does not count the replica's own
	// operations. A peer's sync snapshot carries at most MaxPeerPendingBytes
	// of each author (PeerSnapshot). A local write (AddAcceptedOperation) is never
	// refused for it, since a refused write is lost; the Cloud's refusal of a
	// published batch keeps the batch pending until a checkpoint frees room
	// (PendingByteCap.tla).
	MaxPendingBytes = 16 << 20

	// MaxPeerPendingBytes bounds the encoded bytes of pending operations above
	// the checkpoint for one author, matching Spacewave Cloud. Enforced on the
	// same boundaries as MaxPendingBytes.
	MaxPeerPendingBytes = MaxPendingBytes / 4

	// MaxCheckpointBytes is the one size limit of a checkpoint: Verify refuses
	// a checkpoint whose encoding, signatures or commit included, exceeds it,
	// and CoSign refuses to sign one, so every checkpoint a writer builds also
	// loads. It also bounds the checkpoint's state data.
	MaxCheckpointBytes = 10 * 1024 * 1024

	// MaxConfigBytes bounds an encoded SharedObjectConfig. The participant
	// list has no count of its own, so this bounds it, and with it the voting
	// weight sums and the work of verifying a config.
	MaxConfigBytes = 10 * 1024 * 1024

	// MaxStateBytes is the largest encoded state a peer import accepts as a
	// candidate, and the most bytes the pieces of transfers in flight may
	// stage. It bounds the untrusted work of one import, not the frame that
	// carries the state: a snapshot still fits one frame, while a transfer
	// fetches a state in pieces.
	MaxStateBytes = 64 * 1024 * 1024
)
