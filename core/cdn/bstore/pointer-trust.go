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

	// mtx guards signers, admitted, height and hash.
	mtx sync.Mutex
	// signers is the set of trusted signer peer IDs.
	signers map[string]struct{}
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
	return &PointerTrust{spaceID: spaceID, signers: signerIDs(signers)}
}

// SetSigners replaces the trusted signers, such as when the set of peers
// allowed to write the Space changes. The admitted floor stays, so a new
// signer moves the Space only forward. An empty list trusts no signer, and
// every later pointer is refused. Unlike NewPointerTrust, it needs a non-nil
// trust: a reader built without signers stays unverified.
func (t *PointerTrust) SetSigners(signers []peer.ID) {
	// Format the signers before taking the lock.
	ids := signerIDs(signers)

	// Replace the signers the next Admit checks.
	t.mtx.Lock()
	t.signers = ids
	t.mtx.Unlock()
}

// signerIDs returns the set of the signers' string forms.
func signerIDs(signers []peer.ID) map[string]struct{} {
	ids := make(map[string]struct{}, len(signers))
	for _, signer := range signers {
		ids[signer.String()] = struct{}{}
	}
	return ids
}

// Admit checks ptr and raises the admitted floor to its checkpoint. A nil ptr,
// an absent pointer, is admitted only before any checkpoint was.
func (t *PointerTrust) Admit(ptr *cdn.CdnRootPointer) error {
	return t.admit(ptr, true)
}

// Restore raises the admitted floor to ptr's checkpoint, a pointer this
// reader admitted before and stored, such as across a restart. It must carry
// a valid signature bound to the Space, but its signer is not checked, so a
// pointer whose signer has since left the trusted set still sets the floor:
// an older checkpoint from a signer still trusted stays refused. A lower or
// conflicting checkpoint is refused as by Admit.
func (t *PointerTrust) Restore(ptr *cdn.CdnRootPointer) error {
	if ptr == nil {
		return nil
	}
	return t.admit(ptr, false)
}

// admit checks ptr, requiring a trusted signer when signed is set, and
// raises the admitted floor to its checkpoint.
func (t *PointerTrust) admit(ptr *cdn.CdnRootPointer, signed bool) error {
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

	// Authenticate the checkpoint.
	checkpoint := ptr.GetCheckpoint()
	if checkpoint == nil {
		return errors.Wrap(ErrRootPointerUntrusted, "root pointer has no checkpoint")
	}
	inner, signers, err := checkpoint.Verify(t.spaceID)
	if err != nil {
		return errors.Wrap(ErrRootPointerUntrusted, err.Error())
	}

	// Verify passes a commit-only checkpoint without checking its commit, so
	// a checkpoint with no verified signer is refused even when restoring.
	if len(signers) == 0 {
		return errors.Wrap(ErrRootPointerUntrusted, "checkpoint has no verified signature")
	}

	// Require a trusted signer unless restoring.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if signed && !slices.ContainsFunc(signers, func(signer string) bool { _, ok := t.signers[signer]; return ok }) {
		return ErrRootPointerUntrusted
	}

	// Refuse a lower or conflicting checkpoint, then raise the floor.
	height, hash := inner.GetHeight(), checkpoint.Hash()
	if t.admitted && (height < t.height || height == t.height && !bytes.Equal(hash, t.hash)) {
		return errors.Wrapf(ErrRootPointerRollback, "checkpoint height %d, admitted %d", height, t.height)
	}
	t.admitted, t.height, t.hash = true, height, hash
	return nil
}
