package track

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
)

// ErrKeyEpochUnavailable reports a Space key epoch the keyring never held or
// already dropped.
var ErrKeyEpochUnavailable = errors.New("space key epoch is unavailable")

// ErrKeyringClosed reports that the source feeding a keyring stopped.
var ErrKeyringClosed = errors.New("space frame keyring closed")

// futureEpochWait bounds how long KeyForEpoch waits for an epoch newer than
// the current one, such as a frame a publisher sealed just after a rotation
// this viewer has not synced yet.
const futureEpochWait = 10 * time.Second

// EpochKeyring is a live KeyProvider holding the raw keys of the newest Space
// key epochs. Its source replaces the held epochs on each rotation, keeping
// recent epochs so frames sealed before the rotation still open.
type EpochKeyring struct {
	// bcast guards current, keys, and err and wakes waiting lookups.
	bcast broadcast.Broadcast
	// current is the epoch publishers seal new frames with, 0 before the first.
	current uint64
	// keys maps each held epoch to its raw key. Values are never modified.
	keys map[uint64][]byte
	// err fails every lookup once the source stops.
	err error
}

// NewEpochKeyring constructs an empty keyring that waits for SetEpochs.
func NewEpochKeyring() *EpochKeyring {
	return &EpochKeyring{keys: make(map[uint64][]byte)}
}

// SetEpochs replaces the held epoch keys with keys and selects current as the
// epoch for new frames. A current epoch missing from keys holds CurrentKey
// until a later update supplies it.
func (k *EpochKeyring) SetEpochs(current uint64, keys map[uint64][]byte) {
	// Copy the keys so the caller may reuse its map and slices.
	held := make(map[uint64][]byte, len(keys))
	for epoch, key := range keys {
		held[epoch] = bytes.Clone(key)
	}

	// Publish the new epochs and wake lookups waiting on a rotation.
	k.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		k.current, k.keys = current, held
		broadcast()
	})
}

// Close fails pending and later lookups with err, or ErrKeyringClosed when
// err is nil.
func (k *EpochKeyring) Close(err error) {
	// Default to the generic closed error so lookups never see a nil cause.
	if err == nil {
		err = ErrKeyringClosed
	}

	// Record the first cause and wake every waiting lookup.
	k.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if k.err == nil {
			k.err = err
			broadcast()
		}
	})
}

// HeldEpochs returns the sorted epochs the keyring holds keys for.
func (k *EpochKeyring) HeldEpochs() []uint64 {
	var epochs []uint64
	k.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		epochs = slices.Sorted(maps.Keys(k.keys))
	})
	return epochs
}

// CurrentKey waits for the current epoch's key and returns it.
func (k *EpochKeyring) CurrentKey(ctx context.Context) (uint64, []byte, error) {
	for {
		// Snapshot the current epoch and the wait channel together.
		var epoch uint64
		var key []byte
		var err error
		var wait <-chan struct{}
		k.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			epoch, key, err, wait = k.current, k.keys[k.current], k.err, getWaitCh()
		})

		// Return the key once held, or the source's failure.
		if err != nil {
			return 0, nil, err
		}
		if epoch != 0 && key != nil {
			return epoch, bytes.Clone(key), nil
		}

		// Wait for the source to publish the current epoch's key.
		select {
		case <-ctx.Done():
			return 0, nil, context.Cause(ctx)
		case <-wait:
		}
	}
}

// KeyForEpoch returns the key of epoch. It waits a bounded time for an epoch
// newer than the current one and fails at once for an older epoch the
// keyring dropped.
func (k *EpochKeyring) KeyForEpoch(ctx context.Context, epoch uint64) ([]byte, error) {
	// Reject the unencrypted epoch and bound the wait for a future epoch.
	if epoch == 0 {
		return nil, errors.Wrap(ErrKeyEpochUnavailable, "epoch 0")
	}
	waitCtx, cancel := context.WithTimeout(ctx, futureEpochWait)
	defer cancel()

	for {
		// Snapshot the requested key, the current epoch, and the wait channel.
		var key []byte
		var current uint64
		var err error
		var wait <-chan struct{}
		k.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			key, current, err, wait = k.keys[epoch], k.current, k.err, getWaitCh()
		})

		// Return a held key, the source's failure, or a dropped epoch.
		if key != nil {
			return bytes.Clone(key), nil
		}
		if err != nil {
			return nil, err
		}
		if current != 0 && epoch <= current {
			return nil, errors.Wrapf(ErrKeyEpochUnavailable, "epoch %d", epoch)
		}

		// Wait for a rotation that may bring the newer epoch.
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			return nil, errors.Wrapf(ErrKeyEpochUnavailable, "epoch %d did not arrive", epoch)
		case <-wait:
		}
	}
}

// _ is a type assertion.
var _ KeyProvider = (*EpochKeyring)(nil)
