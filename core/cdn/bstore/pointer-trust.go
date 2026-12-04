package cdn_bstore

import (
	"bytes"
	"slices"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/cdn"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrRootPointerUntrusted is returned for a root pointer whose checkpoint none
// of the trusted signers signed.
var ErrRootPointerUntrusted = errors.New("cdn root pointer is not signed by a trusted signer")

// ErrRootPointerRollback is returned for a root pointer older than, or
// conflicting with, a checkpoint already admitted.
var ErrRootPointerRollback = errors.New("cdn root pointer is behind a checkpoint already read")

// PointerTrust admits a CDN Space's root pointers only when one of its signers
// signed the pointer's checkpoint, and never below the highest checkpoint it
// admitted. The Space's writer signs each checkpoint and advances it one height
// at a time, so a lower height is a replayed pointer, a second checkpoint at the
// admitted height is a fork, and a missing pointer after a checkpoint is a
// withheld one; each is refused. The checkpoint's state data carries the World
// head and every block read verifies its hash, so an admitted pointer
// authenticates the whole World it names. The unsigned pack list only says
// where blocks are. A nil PointerTrust admits every pointer. Safe for
// concurrent use.
type PointerTrust struct {
	// spaceID is the Space each checkpoint must be bound to.
	spaceID string
	// signers are the trusted signer peer IDs.
	signers []string

	// mtx guards height and hash.
	mtx sync.Mutex
	// admitted is set once a checkpoint was admitted.
	admitted bool
	// height and hash identify the highest admitted checkpoint.
	height uint64
	hash   []byte
}

// NewPointerTrust constructs the trust for spaceID's pointers under signers.
// Returns nil, which admits every pointer, when signers is empty.
func NewPointerTrust(spaceID string, signers []peer.ID) *PointerTrust {
	if len(signers) == 0 {
		return nil
	}
	ids := make([]string, len(signers))
	for i, signer := range signers {
		ids[i] = signer.String()
	}
	return &PointerTrust{spaceID: spaceID, signers: ids}
}

// Admit checks ptr and raises the admitted floor to its checkpoint. A nil ptr,
// an absent pointer, is admitted only before any checkpoint was.
func (t *PointerTrust) Admit(ptr *cdn.CdnRootPointer) error {
	// A reader without trusted signers admits every pointer.
	if t == nil {
		return nil
	}

	// Refuse a withheld pointer once a checkpoint was admitted.
	if ptr == nil {
		t.mtx.Lock()
		defer t.mtx.Unlock()
		if t.admitted {
			return errors.Wrap(ErrRootPointerRollback, "root pointer missing")
		}
		return nil
	}

	// Authenticate the checkpoint and require a trusted signer.
	checkpoint := ptr.GetCheckpoint()
	if checkpoint == nil {
		return errors.Wrap(ErrRootPointerUntrusted, "root pointer has no checkpoint")
	}
	inner, signers, err := checkpoint.Verify(t.spaceID)
	if err != nil {
		return errors.Wrap(ErrRootPointerUntrusted, err.Error())
	}
	if !slices.ContainsFunc(signers, func(signer string) bool { return slices.Contains(t.signers, signer) }) {
		return ErrRootPointerUntrusted
	}

	// Refuse a lower or conflicting checkpoint, then raise the floor.
	height, hash := inner.GetHeight(), checkpoint.Hash()
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if t.admitted && (height < t.height || height == t.height && !bytes.Equal(hash, t.hash)) {
		return errors.Wrapf(ErrRootPointerRollback, "checkpoint height %d, admitted %d", height, t.height)
	}
	t.admitted, t.height, t.hash = true, height, hash
	return nil
}
