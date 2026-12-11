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
	// Enforced on AddOperation (local writes and peer snapshot merges) and
	// remote/peer/Cloud Validate, but skipped by ValidateStored on local load
	// so pre-existing over-cap Spaces still open and can checkpoint down.
	MaxPendingBytes = 16 << 20

	// MaxPeerPendingBytes bounds the encoded bytes of pending operations above
	// the checkpoint for one author, matching Spacewave Cloud. Enforced on the
	// same boundaries as MaxPendingBytes and skipped by ValidateStored.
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
