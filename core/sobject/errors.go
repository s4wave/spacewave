package sobject

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

var (
	// ErrEmptySharedObjectID is returned if the shared object id was empty.
	ErrEmptySharedObjectID = errors.New("shared object id cannot be empty")

	// ErrSharedObjectExists is returned if the shared object already exists.
	ErrSharedObjectExists = errors.New("shared object with that id already exists")

	// ErrSharedObjectNotFound is returned if the sobject was not found.
	ErrSharedObjectNotFound = errors.New("shared object not found")

	// ErrSharedObjectArriving is returned when mounting a shared object a
	// transfer has listed and not yet written: nothing may write to it until
	// the transfer does.
	ErrSharedObjectArriving = errors.New("this Space is still arriving from a transfer")

	// ErrInvalidSOParticipantRole is returned if the shared object participant role is invalid.
	ErrInvalidSOParticipantRole = errors.New("invalid shared object participant role")

	// ErrEmptyParticipants is returned if no participants are specified in the SharedObjectConfig.
	ErrEmptyParticipants = errors.New("empty shared object participants list")

	// ErrNoOwner is returned if a nonempty SharedObjectConfig has no OWNER.
	ErrNoOwner = errors.New("shared object participants have no owner")

	// ErrEmptyBodyType is returned if the sobject body type was empty.
	ErrEmptyBodyType = errors.New("empty shared object body type")

	// ErrUnsupportedBodyType identifies a body the mounted resource cannot serve.
	ErrUnsupportedBodyType = errors.New("unsupported shared object type")

	// ErrEmptyInnerData is returned if the inner data was empty.
	ErrEmptyInnerData = errors.New("empty inner data")

	// ErrConfigChainHeadMismatch is returned if a config change does not
	// extend the held config chain head. The writer read a stale head and may
	// rebuild the change against the current one.
	ErrConfigChainHeadMismatch = errors.New("config change previous_hash does not match current config_chain_hash")

	// ErrInvalidNonce is returned if the op nonce was unexpected.
	ErrInvalidNonce = errors.New("invalid shared object op nonce")

	// ErrCannotDecode is returned if the local peer cannot decode the inner
	// data (no valid grant).
	ErrCannotDecode = errors.New("access denied: no valid grant for our peer")

	// ErrKeyEpochUnavailable is returned if the local peer holds no grant for
	// the key epoch an operation or checkpoint references. Replay stops
	// instead of deciding an outcome, so members never diverge on what they
	// could read.
	ErrKeyEpochUnavailable = errors.New("no grant for the key epoch")

	// ErrKeyEpochUnreadable is returned if the local peer's grant for a key
	// epoch does not open, or names a transform this build cannot construct.
	// Other holders, a later grant or a later build can read the epoch, so
	// replay holds and retries instead of refusing what the epoch encrypted.
	ErrKeyEpochUnreadable = errors.New("grant for the key epoch does not open")

	// ErrNotParticipant is returned if the peer is not a participant in the shared object.
	ErrNotParticipant = errors.New("access denied: peer is not a participant")

	// ErrEmptyTransformConfig is returned if the transform config was empty.
	ErrEmptyTransformConfig = errors.New("transform config is required")

	// ErrMaxSizeExceeded is returned if a size limit is exceeded.
	ErrMaxSizeExceeded = errors.New("maximum size exceeded")

	// ErrStateTooLarge is returned if a snapshot of the state is larger than
	// one sync frame carries. The checkpointer shrinks the state by trimming the
	// operation set. A peer that cannot fetch the state recovers by other
	// means.
	ErrStateTooLarge = errors.New("shared object state exceeds the sync frame")

	// ErrMaxCountExceeded is returned if a count limit is exceeded.
	ErrMaxCountExceeded = errors.New("maximum count exceeded")

	// ErrPendingOperationsLimit is returned when pending operations above the
	// checkpoint exceed MaxPendingBytes overall or MaxPeerPendingBytes for one
	// author, matching Cloud's pending_operations_limit refusal.
	ErrPendingOperationsLimit = errors.New("pending_operations_limit: shared object is waiting for a checkpoint before adding more changes")

	// ErrRejectedOp is returned if the op was rejected.
	ErrRejectedOp = errors.New("rejected op")

	// ErrReplayWaits is returned to a write while replay waits, for a
	// handler, a block or a retry, short of the end of its order: nothing
	// was written. A write while replay opens waits instead. A BodyWait or
	// WriteWait matches it, and a remote client restores it from the World
	// error code.
	// Its text reaches the person where a save fails, so it is plain words.
	ErrReplayWaits = errors.New("the Space is catching up and is read only until it does")

	// ErrInvalidMeta is returned if the metadata is invalid.
	ErrInvalidMeta = errors.New("sobject: meta: invalid shared object metadata")

	// ErrSharedObjectRecoveryCredentialRequired is returned if recovery needs entity credentials.
	ErrSharedObjectRecoveryCredentialRequired = errors.New("shared object recovery requires entity credentials")

	// ErrResourceBlocked is matched by provider errors that block access to a
	// shared object until the user retries after the block is lifted.
	ErrResourceBlocked = errors.New("shared object resource is blocked")

	// ErrSharedObjectRecoveryEntityMismatch is returned if recovery material does not match the current entity.
	ErrSharedObjectRecoveryEntityMismatch = errors.New("shared object recovery entity mismatch")

	// ErrHandingOver is returned when an owner that is handing over asks to
	// leave again. Its successor commits the departure it already requested.
	ErrHandingOver = errors.New("shared object owner is already handing over")

	// ErrStateWriteUnknown is returned by a state write that failed after it
	// may have committed, when storage could not be read to settle whether it
	// did. The write may be durable, so a caller must not send it again
	// blindly: it re-reads the state and looks for its write first. The
	// mount reloads the state storage holds.
	ErrStateWriteUnknown = errors.New("shared object state write outcome unknown")
	// ErrMountReloading is returned by a state write on a mount whose state
	// will reload after an unknown or refused write. Nothing was written; the
	// caller writes again on the reloaded mount.
	ErrMountReloading = errors.New("shared object mount is reloading")
	// ErrMountEnded is returned by state watches once their mount ends. GetValue
	// returns nil after the mount ends, so callers never mistake an ended mount
	// for an empty snapshot.
	ErrMountEnded = errors.New("shared object mount ended")
	// ErrAccountClaimed is returned when an invitee claims an account that
	// another storage peer already holds in the shared object.
	ErrAccountClaimed = errors.New("account is claimed by another member")
)

func init() {
	// Keep these errors' identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_SOBJECT_REPLAY_WAITS, ErrReplayWaits)
	bifrost_rpc_errcode.Register(
		bifrost_rpc_errcode.ErrorCode_ERROR_CODE_SOBJECT_RECOVERY_CREDENTIAL_REQUIRED,
		ErrSharedObjectRecoveryCredentialRequired,
	)
}
