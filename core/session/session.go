// Package session defines the Session, an unlocked identity mounted on a
// provider account, and the contracts around it: the SessionController that
// lists and registers sessions, the SessionProvider feature that mounts them,
// the MountSession and LookupSessionController directives, and the session
// protobufs.
//
// The package shows almost everything it holds, and the depth check reports
// it as shallow. It is kept that way because it is the vocabulary shared by
// the providers, resources and clients of a Session: each export is an
// interface another package implements, a directive another package resolves,
// or a message another package stores, and none is a body this package hides.
package session

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	resource_state "github.com/s4wave/spacewave/bldr/resource/state"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// Session is a handle referring to an active session.
type Session interface {
	// GetBus returns the bus used by the session.
	GetBus() bus.Bus

	// GetSessionRef returns the ref to the session.
	GetSessionRef() *SessionRef

	// GetPeerId returns the peer id used by the session.
	GetPeerId() peer.ID

	// GetPrivKey returns the session private key.
	// Returns nil if the session is locked.
	GetPrivKey() crypto.PrivKey

	// GetProviderAccount returns the handle to the session provider account.
	GetProviderAccount() provider.ProviderAccount

	// AccessStateAtomStore gets or creates a shared session state atom store.
	AccessStateAtomStore(ctx context.Context, storeID string) (resource_state.StateAtomStore, error)

	// SnapshotStateAtomStoreIDs returns the known session state atom store ids.
	SnapshotStateAtomStoreIDs(ctx context.Context) ([]string, error)

	// WatchStateAtomStoreIDs watches the known session state atom store ids.
	WatchStateAtomStoreIDs(ctx context.Context, cb func(storeIDs []string) error) error

	// GetLockState returns the current lock mode and whether the session is locked.
	GetLockState(ctx context.Context) (SessionLockMode, bool, error)

	// WatchLockState calls the callback with the current lock state and on changes.
	// Blocks until ctx is canceled or an error occurs.
	WatchLockState(ctx context.Context, cb func(mode SessionLockMode, locked bool)) error

	// UnlockSession unlocks a PIN-locked session with the given PIN.
	UnlockSession(ctx context.Context, pin []byte) error

	// SetLockMode changes the session lock mode.
	// Pin is required when mode is PIN_ENCRYPTED.
	SetLockMode(ctx context.Context, mode SessionLockMode, pin []byte) error

	// LockSession locks a running session, scrubbing the privkey and
	// requiring PIN re-entry. Only works when PIN mode is configured.
	LockSession(ctx context.Context) error
}

// PQIdentityHolder is an optional interface implemented by Sessions that hold
// an X-Wing KEM decapsulation key and verified PeerKeyBundle alongside their
// signing key.
type PQIdentityHolder interface {
	// GetKemPrivKey returns the session KEM decapsulation key, or nil when
	// locked or using a legacy Ed25519 identity.
	GetKemPrivKey() crypto.KemPrivKey

	// GetKeyBundle returns a clone of the session's self-signed PeerKeyBundle,
	// or nil when using a legacy Ed25519 identity.
	GetKeyBundle() *peer.PeerKeyBundle
}

// GetSessionKeyBundle returns the key bundle sess's peer ID hashes, or nil when
// sess is locked or its peer ID embeds its key.
func GetSessionKeyBundle(sess Session) *peer.PeerKeyBundle {
	if holder, ok := sess.(PQIdentityHolder); ok {
		return holder.GetKeyBundle()
	}
	return nil
}
