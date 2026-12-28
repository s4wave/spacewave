package provider_transfer

import (
	"context"
	"crypto/sha256"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// TargetHolds is what a target holds under the id of a Space a transfer
// would move there, as the transfer's source sees it.
type TargetHolds int

const (
	// TargetHoldsNothing means the target does not list the id.
	TargetHoldsNothing TargetHolds = iota
	// TargetHoldsArriving means a transfer from this source listed the Space
	// and has not written its state. The target lets nothing else write it.
	TargetHoldsArriving
	// TargetHoldsWritten means the target holds the source World
	// TargetSpace.Head identifies. When that is not the source's current
	// World, a transfer from this source wrote it and nothing changed the
	// Space since, so a write over it loses nothing.
	TargetHoldsWritten
	// TargetHoldsShared means the target lists the id as a Space shared with
	// its account.
	TargetHoldsShared
	// TargetHoldsOther means anything else: a Space created on the target,
	// moved from another source, or changed since a transfer wrote it.
	TargetHoldsOther
	// TargetHoldsNoOrigin means the target holds a Space with no stored
	// origin whose World is not the source's current one: on a cloud
	// account, a Space an older client or a run with the cloud origin
	// switched off (CloudOriginEnv) wrote, since changed on either side. It
	// cannot tell an earlier copy this source wrote from any other Space, so
	// the transfer writes nothing over it and deletes nothing for it.
	TargetHoldsNoOrigin
)

// TargetSpace is what a target holds under a Space's id, read before the
// transfer decides what to do with the Space.
type TargetSpace struct {
	// Holds is what the target holds.
	Holds TargetHolds
	// Head is the SHA-256 of the source World the transfer wrote, set when
	// Holds is TargetHoldsWritten.
	Head []byte
	// Expect is the target's record of the state it read, opaque to the
	// transfer. WriteSharedObjectState writes only while the target still
	// holds that state.
	Expect any
}

// TransferTarget provides write access to a provider account for transfer.
type TransferTarget interface {
	// GetBlockStore returns the block store ops for a shared object's block store.
	// Creates the block store if it does not exist.
	GetBlockStore(ctx context.Context, ref *sobject.SharedObjectRef) (block.StoreOps, func(), error)
	// ReadSharedObject returns what the target holds under the id of a Space
	// from the source origin identifies. For a Space the source holds
	// itself, origin's SourceHead is the head of the source's current World.
	ReadSharedObject(ctx context.Context, le *logrus.Entry, sharedObjectID string, origin *TransferOrigin) (*TargetSpace, error)
	// WaitSharedOperation waits until the target's copy of the shared Space
	// holds the operation at pos, or a checkpoint covering it. It returns
	// false when the target does not list the Space as shared, and ctx's
	// error when ctx ends first.
	WaitSharedOperation(ctx context.Context, sharedObjectID string, pos *sobject.SOOperationPosition) (bool, error)
	// AddSharedObject lists a Space the target does not list, arriving from
	// the source origin identifies, and returns what the target then holds.
	// It returns sobject.ErrSharedObjectExists, writing nothing, when the
	// target lists the id.
	// The ref should already have the target's provider resource ref.
	AddSharedObject(ctx context.Context, ref *sobject.SharedObjectRef, meta *sobject.SharedObjectMeta, origin *TransferOrigin) (*TargetSpace, error)
	// WriteSharedObjectState replaces the state of a Space with a new lineage
	// owned solely by owner whose checkpoint holds stateData, and records
	// origin, whose head identifies that World, in the same write. It
	// writes only while the target holds the state expect read, and otherwise
	// returns ErrTargetChanged, writing nothing.
	WriteSharedObjectState(
		ctx context.Context,
		le *logrus.Entry,
		sharedObjectID string,
		owner crypto.PrivKey,
		stateData []byte,
		origin *TransferOrigin,
		expect *TargetSpace,
	) error
}

// ErrTargetChanged is returned by WriteSharedObjectState when the target's
// Space changed after the transfer read it.
var ErrTargetChanged = errors.New("the Space changed on the target during the transfer")

// ErrTargetKeysClosed is returned by ReadSharedObject and
// WriteSharedObjectState, writing nothing, when the target's session holds no
// grant that opens the Space's current keys, as after a sign-in made a new
// session the Space never enrolled. The Space stays where it is; the run goes
// on with the next.
var ErrTargetKeysClosed = errors.New("the target's session cannot open the Space's current keys")

// GetExpect returns the target's record of the state it read, nil for a nil
// TargetSpace.
func (s *TargetSpace) GetExpect() any {
	if s == nil {
		return nil
	}
	return s.Expect
}

// sameSource reports whether two origins identify the same source account and
// storage volume. A legacy origin with no SourceVolumeId does not match an
// origin with one, because the target cannot tell which device wrote it;
// ReadSharedObject treats it as TargetHoldsOther and leaves both copies intact.
func sameSource(a, b *TransferOrigin) bool {
	return a.GetSourceProviderId() == b.GetSourceProviderId() &&
		a.GetSourceAccountId() == b.GetSourceAccountId() &&
		a.GetSourceVolumeId() == b.GetSourceVolumeId()
}

// worldHead returns the SHA-256 of the encoded World, identifying the World:
// replay encodes the same World to the same bytes.
func worldHead(world *space_world.InnerState) ([]byte, error) {
	data, err := world.MarshalVT()
	if err != nil {
		return nil, err
	}
	return encodedWorldHead(data), nil
}

// encodedWorldHead returns the head of the World data encodes.
func encodedWorldHead(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}
