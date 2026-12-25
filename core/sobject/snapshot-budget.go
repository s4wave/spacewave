package sobject

import (
	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/pkg/errors"
)

// The snapshot budget.
//
// A peer that needs a state receives it as one sync snapshot: an SOState in a
// frame of at most MaxSyncStateSize. Every part of the state has its own limit,
// and those limits are derived here from the frame, so that a state with every
// part at its limit still fits it. The arithmetic, in KiB, with the frame at
// 10240:
//
//	framing   64   SnapshotFramingBytes: the message tag and length, the
//	               revision, the base hash and the restore runs
//	config    256  MaxConfigBytes: the SharedObjectConfig, whose chain is
//	               carried as the hash it ends in; the history is sent in pages
//	               before the snapshot, each in a frame of its own
//	epochs    2304 MaxKeyEpochsBytes: every SOKeyEpoch with its grants
//	checkpt   2560 MaxCheckpointBytes: the signed checkpoint, split below
//	control   2688 SnapshotControlBytes: the open decision's messages, one
//	               proposal of at most MaxCheckpointBytes with the votes and
//	               envelopes around it
//	sequence  512  SnapshotSequenceBytes: the sequence positions
//	reserve   256  SnapshotReserveBytes: headroom no part may take
//	ops       1600 SnapshotOpsBytes: the remainder, for the operations held
//	               above the checkpoint
//
// A participant takes about 58 bytes of config, so the config holds about 4500
// participants. A grant takes about 290 bytes of an epoch for an ed25519
// reader. A post quantum reader's grant, sealed to its X-Wing key and signed
// with ML-DSA-65, takes about 6.5 KiB, and about 12.8 KiB when the signer is a
// bundle key whose signature embeds its PeerKeyBundle, as a device with a
// bundle identity signs. The key epochs hold about 8000 ed25519 grants, about
// 360 post quantum grants, or about 180 bundle signed ones in all, shared by
// every epoch the state keeps. A sequence position takes about 310 bytes and
// places an operation of at least 600 bytes, so the sequence budget never
// exceeds the share of the operation budget that its operations take.
//
// The checkpoint's own limit splits the same way:
//
//	state data  1984 MaxStateDataBytes: the remainder
//	carried     256  carriedBudget: one tenth of the checkpoint
//	meta        256  CheckpointMetaBytes: the body's header, the author
//	                 heads and the refusals it records
//	signatures  64   carriedReserve: the signatures and length prefixes
//
// Invites and unknown fields never enter a snapshot: PeerSnapshot clears them.
//
// The config, key epochs and checkpoint are required. Every path that writes
// one enforces its limit before the write persists or publishes: Config
// Validate and BuildSOConfigChange for the config, MergeKeyEpochs and the
// cloud key epoch posts (KeyEpochsFit) for the key epochs, and CoSign for the
// checkpoint, so a writer returns ErrMaxSizeExceeded instead of keeping a
// state that fails to load. Validate and ValidateStored both refuse a state
// whose required part is over its limit. A state an earlier build stored with
// a part over a limit that this build lowered is refused on load, since the
// limits it is refused by also bound what a peer sends; a part that large was
// never carried by a snapshot of one frame. The operations, sequence positions
// and control messages are optional: PeerSnapshot gives the snapshot only the
// part of each that fits its budget, and the sender keeps the rest and offers
// it once a checkpoint covers it or the decision moves on. A snapshot that
// still exceeds the frame fails with ErrStateTooLarge.
//
// A transfer (sobject_sync.TransferProtocolID) fetches only the records the
// receiver lacks, in pieces, so no frame bounds its state. TransferSnapshot
// gives its operations TransferOpsBytes instead of SnapshotOpsBytes. Under the
// smaller budget, operations that both peers already hold would fill the
// snapshot and keep every new one out of it, an acknowledgment included. No
// checkpoint could then make room, and neither peer would hear from the other.
const (
	// MaxSyncStateSize is the frame a peer can receive: the encoded size of
	// one sync snapshot message, state included. Every other limit of this
	// file is derived from it.
	MaxSyncStateSize = 10 * 1024 * 1024

	// SnapshotFramingBytes is the room for what a snapshot message holds
	// besides its state: the tags and length prefixes, the revision, the base
	// hash of at most 128 bytes and the runs that put held records back, each
	// of which stands in for records of at least the size of its own bytes.
	SnapshotFramingBytes = 64 * 1024

	// MaxConfigBytes bounds an encoded SharedObjectConfig. The participant
	// list has no count of its own, so this bounds it, and with it the voting
	// weight sums and the work of verifying a config.
	MaxConfigBytes = 256 * 1024

	// MaxKeyEpochsBytes bounds the encoded key epochs of a state, each as an
	// element of the repeated field, grants included.
	MaxKeyEpochsBytes = 2304 * 1024

	// MaxCheckpointBytes is the one size limit of a checkpoint: Verify refuses
	// a checkpoint whose encoding, signatures or commit included, exceeds it,
	// and CoSign refuses to sign one, so every checkpoint a writer builds also
	// loads. MaxStateDataBytes bounds the state data within it.
	MaxCheckpointBytes = 2560 * 1024

	// CheckpointMetaBytes is the part of MaxCheckpointBytes for the body's
	// header, the author heads, the refusals it records and the sequence head.
	CheckpointMetaBytes = 256 * 1024

	// MaxStateDataBytes bounds the state data of a checkpoint: what
	// MaxCheckpointBytes leaves after the carried outcomes, the metadata and
	// the signatures, so a checkpoint with state data at the limit still holds
	// every other part at its limit.
	MaxStateDataBytes = MaxCheckpointBytes - carriedBudget - CheckpointMetaBytes - carriedReserve

	// MaxControlValueBytes bounds the value a control message carries: a
	// checkpoint body, which MaxCheckpointBytes bounds, or a control record,
	// which holds a config of at most MaxConfigBytes.
	MaxControlValueBytes = MaxCheckpointBytes

	// SnapshotControlBytes is the budget of the control messages in a
	// snapshot: one proposal at MaxControlValueBytes and the room for the
	// votes and envelopes around it.
	SnapshotControlBytes = MaxControlValueBytes + 128*1024

	// SnapshotSequenceBytes is the budget of the sequence positions in a
	// snapshot, each as an element of the repeated field.
	SnapshotSequenceBytes = 512 * 1024

	// SnapshotReserveBytes is headroom that no part may take, so a miscount
	// of an element's framing or a field this budget does not list cannot push
	// a snapshot over the frame.
	SnapshotReserveBytes = 256 * 1024

	// SnapshotOpsBytes is the budget of the operations held above the
	// checkpoint in a snapshot, each as an element of the repeated field: the
	// frame less every other part at its limit and the reserve.
	SnapshotOpsBytes = MaxSyncStateSize - SnapshotFramingBytes - MaxConfigBytes -
		MaxKeyEpochsBytes - MaxCheckpointBytes - SnapshotControlBytes -
		SnapshotSequenceBytes - SnapshotReserveBytes

	// TransferOpsBytes is the budget of the operations held above the
	// checkpoint in a transferred state. It is the most a receiver admits from
	// its peers, so a larger state would only offer operations it refuses. The
	// state still fits MaxStateBytes with every other part at its limit.
	TransferOpsBytes = MaxPendingBytes

	// SnapshotLimitsBytes is the sum of every part at its limit, the framing
	// and the reserve. It never exceeds MaxSyncStateSize.
	SnapshotLimitsBytes = SnapshotFramingBytes + MaxConfigBytes + MaxKeyEpochsBytes +
		MaxCheckpointBytes + SnapshotControlBytes + SnapshotSequenceBytes +
		SnapshotOpsBytes + SnapshotReserveBytes
)

// carriedBudget bounds the encoded size of a checkpoint's carried entries,
// about ten thousand refusals, so they never crowd out the state data. A
// signer over budget drops whole entries, the oldest by Height first. By
// invariant 3 that costs only unknown outcomes.
const carriedBudget = MaxCheckpointBytes / 10

// carriedReserve is the part of MaxCheckpointBytes that carriedRoom leaves for
// what is added to a checkpoint body after its carried entries: the
// signatures, and the growth of the enclosing length prefixes. A signature
// takes about a hundred bytes for an ed25519 key and about a kilobyte for
// RSA-4096, so the reserve holds hundreds of ed25519 co-signers or about sixty
// RSA-4096 ones.
const carriedReserve = 64 * 1024

// The limits fit the frame, and a checkpointer that waits for CheckpointBytes
// of stable operations never starts later than the snapshot holds them.
const (
	_ = uint(MaxSyncStateSize - SnapshotLimitsBytes)
	_ = uint(MaxStateBytes - (SnapshotLimitsBytes - SnapshotOpsBytes + TransferOpsBytes))
	_ = uint(MaxStateDataBytes)
	_ = uint(SnapshotOpsBytes - CheckpointBytes)
	_ = uint(SnapshotReserveBytes - 1)
)

// framedSize returns the encoded size of an element of size bytes in a
// repeated message field of SOState, its tag and length prefix included. Every
// such field has a number below 16, so its tag takes one byte.
func framedSize(size int) int {
	return protobuf_go_lite.SizeMessage(1, size)
}

// KeyEpochsSize returns the encoded size of epochs as the repeated key epoch
// field of a state, which MaxKeyEpochsBytes bounds.
func KeyEpochsSize(epochs []*SOKeyEpoch) int {
	size := 0
	for _, epoch := range epochs {
		size += framedSize(epoch.SizeVT())
	}
	return size
}

// KeyEpochsFit returns ErrMaxSizeExceeded when the key epochs held with epoch
// added, or replacing the held epoch of its number, exceed MaxKeyEpochsBytes.
// A writer calls it before it persists or publishes epoch, so it never keeps
// a state that fails to load.
func KeyEpochsFit(held []*SOKeyEpoch, epoch *SOKeyEpoch) error {
	// Check only the held epochs when there is nothing to add.
	if epoch == nil {
		if KeyEpochsSize(held) > MaxKeyEpochsBytes {
			return errors.Wrap(ErrMaxSizeExceeded, "key epochs")
		}
		return nil
	}
	size := framedSize(epoch.SizeVT())
	for _, e := range held {
		if e.GetEpoch() != epoch.GetEpoch() {
			size += framedSize(e.SizeVT())
		}
	}
	if size > MaxKeyEpochsBytes {
		return errors.Wrap(ErrMaxSizeExceeded, "key epochs")
	}
	return nil
}
