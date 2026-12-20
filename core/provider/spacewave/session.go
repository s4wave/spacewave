package provider_spacewave

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	resource_state "github.com/s4wave/spacewave/bldr/resource/state"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

// Session implements the session interface attached to sessionTracker.
type Session struct {
	// tkr links this handle to its mounted Session lifecycle.
	tkr *sessionTracker
	// objStore persists Session lock material and local indexes.
	objStore object.ObjectStore
	// stateAtomMgr manages shared session state atom stores.
	stateAtomMgr *resource_state.StateAtomManager
	// stateAtomStoreIndex tracks known session state atom store ids.
	stateAtomStoreIndex *session.StateAtomStoreIndex
	// sessionPriv signs as this Session and is nil while the Session is locked.
	sessionPriv *SessionCredential
	// sessionKemPriv decapsulates PQ grants and is nil while locked or on legacy keys.
	sessionKemPriv crypto.KemPrivKey
	// sessionBundle holds the verified self-signed PeerKeyBundle for PQ sessions.
	sessionBundle *peer.PeerKeyBundle
	// sessionPid identifies sessionPriv on transports and cloud APIs.
	sessionPid peer.ID
	// storageKey encrypts auto-unlock material in objStore.
	storageKey [32]byte

	// lifecycleCtx owns direct transport mechanics for this mounted Session.
	lifecycleCtx context.Context

	// directP2PEnabled is the persisted Session-local transport policy.
	directP2PEnabled bool
	// pairingMu guards the engine for this unlocked Session lifetime.
	pairingMu sync.Mutex
	// pairingEngine serves pairing during the unlocked Session lifetime.
	pairingEngine *pairing.Engine
	// pairingCancel ends the pairing engine, guarded by pairingMu.
	pairingCancel context.CancelFunc
	// transitionWatcher follows account authority only while this Session is unlocked.
	transitionWatcher *routine.RoutineContainer
	// transportWatcher follows credential generations and owns direct setup and repair.
	transportWatcher *routine.RoutineContainer

	// lockTransition serializes startup and changes to the unlocked lifetime.
	lockTransition csync.Mutex

	// lockMode is the current lock mode, set during init and SetLockMode.
	lockMode session_lock.SessionLockMode
	// bcast guards lock state and policy changes.
	bcast broadcast.Broadcast
}

// GetBus returns the live Session child bus, falling back to the account bus.
func (s *Session) GetBus() bus.Bus {
	return s.tkr.a.getSessionBusForSession(s.tkr.id)
}

// GetSessionRef returns the ref to the session.
func (s *Session) GetSessionRef() *session.SessionRef {
	return &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                s.tkr.id,
			ProviderId:        s.tkr.a.p.info.GetProviderId(),
			ProviderAccountId: s.tkr.a.accountID,
		},
	}
}

// GetPeerId returns the peer id used by the session.
func (s *Session) GetPeerId() peer.ID {
	return s.sessionPid
}

// GetPrivKey returns the session private key.
// Returns nil if the session is locked.
func (s *Session) GetPrivKey() crypto.PrivKey {
	var priv crypto.PrivKey
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.sessionPriv != nil {
			priv = s.sessionPriv
		}
	})
	return priv
}

// GetKemPrivKey returns the session KEM decapsulation key, or nil when locked
// or using a legacy Ed25519 identity.
func (s *Session) GetKemPrivKey() crypto.KemPrivKey {
	var kem crypto.KemPrivKey
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		kem = s.sessionKemPriv
	})
	return kem
}

// GetKeyBundle returns a clone of the session's self-signed PeerKeyBundle, or
// nil when using a legacy Ed25519 identity.
func (s *Session) GetKeyBundle() *peer.PeerKeyBundle {
	var bundle *peer.PeerKeyBundle
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		bundle = s.sessionBundle.CloneVT()
	})
	return bundle
}

// GetProviderAccount returns the handle to the session provider account.
func (s *Session) GetProviderAccount() provider.ProviderAccount {
	return s.tkr.a
}

// AccessStateAtomStore gets or creates a shared session state atom store.
func (s *Session) AccessStateAtomStore(ctx context.Context, storeID string) (resource_state.StateAtomStore, error) {
	// Resolve the shared state atom store through its lifecycle manager.
	store, err := s.stateAtomMgr.GetOrCreateStore(ctx, storeID)
	if err != nil {
		return nil, err
	}

	// Record the store ID in the Session-local discovery index.
	s.stateAtomStoreIndex.TrackStoreID(storeID)
	return store, nil
}

// SnapshotStateAtomStoreIDs returns the known session state atom store ids.
func (s *Session) SnapshotStateAtomStoreIDs(ctx context.Context) ([]string, error) {
	return s.stateAtomStoreIndex.SnapshotStoreIDs(ctx)
}

// WatchStateAtomStoreIDs watches the known session state atom store ids.
func (s *Session) WatchStateAtomStoreIDs(
	ctx context.Context,
	cb func(storeIDs []string) error,
) error {
	return s.stateAtomStoreIndex.WatchStoreIDs(ctx, cb)
}

// GetLockState returns the current lock mode and whether the session is locked.
func (s *Session) GetLockState(ctx context.Context) (session.SessionLockMode, bool, error) {
	// Read the persisted mode so the result reflects durable lock state.
	mode, err := session_lock.ReadLockMode(ctx, s.objStore, s.tkr.id)
	if err != nil {
		return 0, false, err
	}

	// Derive the active lock state from the in-memory private key.
	locked := s.GetPrivKey() == nil
	return session.SessionLockMode(mode), locked, nil
}

// GetDirectP2PEnabled returns the persisted Session-local transport policy.
func (s *Session) GetDirectP2PEnabled() bool {
	var enabled bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		enabled = s.directP2PEnabled
	})
	return enabled
}

// SetDirectP2PEnabled persists and reconciles the Session-local transport policy.
func (s *Session) SetDirectP2PEnabled(ctx context.Context, enabled bool) error {
	// Acquire the session controller and read mounted metadata.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, s.GetBus(), "", false, nil)
	if err != nil {
		return err
	}
	defer sessionCtrlRef.Release()

	// Resolve the session metadata record.
	ref := s.GetSessionRef()
	meta, err := session.LookupSessionMetadata(ctx, sessionCtrl, ref)
	if err != nil {
		return err
	}

	// Fill metadata defaults for a first update.
	if meta == nil {
		meta = &session.SessionMetadata{
			ProviderDisplayName: "Cloud",
			ProviderId:          "spacewave",
		}
	}

	// Persist the direct-transport policy in session metadata.
	meta.DirectP2PDisabled = !enabled
	if err := sessionCtrl.UpdateSessionMetadata(ctx, ref, meta); err != nil {
		return err
	}

	// Publish the local policy and persist the account setting.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.directP2PEnabled = enabled
		broadcast()
	})
	return s.tkr.a.SetSessionDirectP2PEnabled(ctx, s.tkr.id, enabled)
}

// UnlockSession unlocks a PIN-locked session with the given PIN.
// No-op if the session is already unlocked.
func (s *Session) UnlockSession(ctx context.Context, pin []byte) error {
	// Serialize unlock with startup and other lock transitions.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Require a mounted, locked Session configured for PIN encryption.
	if err := s.lifecycleCtx.Err(); err != nil {
		return err
	}
	if s.sessionPriv != nil {
		return nil
	}
	if s.lockMode != session_lock.SessionLockMode_PIN_ENCRYPTED {
		return errors.New("session is not PIN-locked")
	}

	// Read the encrypted PIN-lock material.
	encPriv, encSymKey, config, err := session_lock.ReadPINLockFiles(ctx, s.objStore, s.tkr.id)
	if err != nil {
		return errors.Wrap(err, "read PIN lock files")
	}
	if encPriv == nil || encSymKey == nil || config == nil {
		return errors.New("PIN lock files not found")
	}

	// Decrypt the session private key and scrub its plaintext after install.
	privPEM, err := session_lock.UnlockPIN(encPriv, encSymKey, config, pin)
	if err != nil {
		return err
	}
	defer scrub.Scrub(privPEM)

	// Install the unlocked identity on this running Session.
	return s.installUnlockedKey(privPEM)
}

// unlockWithPEM installs a key UnlockPINSession already opened with the PIN on
// this running Session, which LockSession locked while another mount kept its
// tracker alive. No-op if the Session is already unlocked.
func (s *Session) unlockWithPEM(ctx context.Context, privPEM []byte) error {
	// Serialize the install with startup and other lock transitions.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Install the key unless the Session stopped or a concurrent unlock won.
	if err := s.lifecycleCtx.Err(); err != nil {
		return err
	}
	if s.sessionPriv != nil {
		return nil
	}
	return s.installUnlockedKey(privPEM)
}

// installUnlockedKey parses a PIN-unlocked identity and republishes this
// Session with a new credential generation. The caller holds lockTransition.
func (s *Session) installUnlockedKey(privPEM []byte) error {
	// Parse the unlocked identity; the caller scrubs its serialized plaintext.
	privKey, kemKey, bundle, err := keypem.ParseIdentityPem(privPEM)
	if err != nil {
		return errors.Wrap(err, "parse unlocked key")
	}

	// Install a new credential generation before publishing the unlocked Session.
	if bundle != nil {
		privKey = peer.WrapBundlePrivKey(privKey, kemKey, bundle)
	}
	credential := newSessionCredential(s.lifecycleCtx, privKey)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		s.sessionPriv = credential
		s.sessionKemPriv = kemKey
		if bundle != nil {
			s.sessionBundle = bundle
		}
	})
	s.tkr.a.maybeSetSessionClient(s.tkr.id, credential, s.sessionPid)

	// Republish the retained Session and its unlocked transition lifetime.
	s.tkr.unlock.ClearLocked(s)
	selfRef, _, _ := s.tkr.a.sessions.AddKeyRef(s.tkr.id)
	s.tkr.unlock.Pin(selfRef.Release)
	s.tkr.sessionProm.SetResult(s, nil)
	if s.transitionWatcher != nil {
		s.transitionWatcher.SetContext(credential.Context(), true)
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
	return nil
}

// LockSession locks a running session, scrubbing the privkey from memory.
// Existing mounted references remain valid, but future mounts must wait for a
// fresh tracker run instead of reusing this in-memory session.
func (s *Session) LockSession(ctx context.Context) error {
	// Serialize locking with startup and other lock transitions.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Require a running PIN-encrypted Session before locking it.
	if s.lockMode != session_lock.SessionLockMode_PIN_ENCRYPTED {
		return errors.New("cannot lock: PIN mode not configured")
	}
	if s.sessionPriv == nil {
		return nil
	}

	// Revoke the generation before clearing the key, without joining network work.
	s.revokeCredential()
	s.clearPairingEngine()
	if s.transitionWatcher != nil {
		s.transitionWatcher.ClearContext()
	}

	// Invalidate future mounts, record the locked Session so a pre-mount
	// unlock reaches it while other mounts hold it, and release the pin.
	s.tkr.sessionProm.SetPromise(nil)
	s.tkr.unlock.MarkLocked(s)
	s.tkr.unlock.Unpin()

	// Publish the locked session state.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})

	return nil
}

// closeCredential serializes logout with local lock and unlock transitions.
func (s *Session) closeCredential() {
	// Wait only for the local transition before revoking the mounted lifetime.
	release, _ := s.lockTransition.Lock(context.Background())
	defer release()
	s.revokeCredential()
}

// installSessionClient retains the current key under the same lock as revocation.
func (s *Session) installSessionClient() *SessionClient {
	// Exclude revocation until the account slot has retained the current handle.
	var client *SessionClient
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.sessionPriv != nil {
			client = s.tkr.a.installSessionClient(s.tkr.id, s.sessionPriv, s.sessionPid)
		}
	})
	return client
}

// revokeCredential fences retained key handles before clearing the Session key.
func (s *Session) revokeCredential() {
	// Retire the key under the state lock before account repair can read it again.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.sessionKemPriv != nil {
			if raw, err := s.sessionKemPriv.Raw(); err == nil {
				scrub.Scrub(raw)
			}
			s.sessionKemPriv = nil
		}
		if s.sessionPriv != nil {
			s.sessionPriv.revoke()
			s.sessionPriv = nil
			broadcast()
		}
	})
	s.tkr.a.dropSessionClientForSession(s.tkr.id)
}

// SetLockMode changes the session lock mode. Hot switch: session stays running.
func (s *Session) SetLockMode(ctx context.Context, mode session.SessionLockMode, pin []byte) error {
	// Serialize mode changes with startup and other lock transitions.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Require an unlocked Session before reading its private key.
	if s.sessionPriv == nil {
		return errors.New("session is locked")
	}

	// Serialize the full identity PEM for the selected lock representation.
	privPEM, err := keypem.MarshalIdentityPem(s.sessionPriv, s.sessionKemPriv, s.sessionBundle)
	if err != nil {
		return err
	}
	defer scrub.Scrub(privPEM)

	// Persist the selected auto-unlock or PIN-encrypted lock material.
	switch mode {
	case session.SessionLockMode_SESSION_LOCK_MODE_AUTO_UNLOCK:
		encPriv, err := session_lock.EncryptAutoUnlock(s.storageKey, privPEM)
		if err != nil {
			return err
		}
		if err := session_lock.WriteAutoUnlock(ctx, s.objStore, s.tkr.id, encPriv); err != nil {
			return err
		}
	case session.SessionLockMode_SESSION_LOCK_MODE_PIN_ENCRYPTED:
		encPriv, encSymKey, config, err := session_lock.CreatePINLock(privPEM, pin)
		if err != nil {
			return err
		}
		if err := session_lock.WritePINLock(ctx, s.objStore, s.tkr.id, encPriv, encSymKey, config); err != nil {
			return err
		}
	default:
		return nil
	}

	// Publish the new lock mode to live Session watchers.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.lockMode = session_lock.SessionLockMode(mode)
		broadcast()
	})

	// Update session metadata so the pre-mount PIN overlay hint stays current.
	s.updateSessionMetadata(ctx, mode)
	return nil
}

// updateSessionMetadata mirrors the current lock mode without replacing other
// Session presentation metadata.
func (s *Session) updateSessionMetadata(ctx context.Context, mode session.SessionLockMode) {
	// Acquire the controller that owns persisted Session metadata.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, s.GetBus(), "", false, nil)
	if err != nil {
		return
	}
	defer sessionCtrlRef.Release()

	// Read the current record so unrelated metadata fields remain intact.
	ref := s.GetSessionRef()
	meta, err := session.LookupSessionMetadata(ctx, sessionCtrl, ref)
	if err != nil {
		return
	}
	if meta == nil {
		meta = &session.SessionMetadata{
			ProviderDisplayName: "Cloud",
			ProviderId:          "spacewave",
		}
	}

	// Submit the best-effort lock-mode projection to the metadata owner.
	meta.LockMode = mode
	_ = sessionCtrl.UpdateSessionMetadata(ctx, ref, meta)
}

// directP2PEnabledFromMetadata applies the enabled-by-default transport policy.
func directP2PEnabledFromMetadata(meta *session.SessionMetadata) bool {
	return meta == nil || !meta.GetDirectP2PDisabled()
}

// WatchLockState calls the callback with the current lock state and on changes.
func (s *Session) WatchLockState(ctx context.Context, cb func(mode session.SessionLockMode, locked bool)) error {
	for {
		// Snapshot the lock state and the wait channel for its next change.
		var ch <-chan struct{}
		var mode session.SessionLockMode
		var locked bool
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch = getWaitCh()
			mode = session.SessionLockMode(s.lockMode)
			locked = s.sessionPriv == nil
		})

		// Publish the current state before waiting for another transition.
		cb(mode, locked)

		// Wait for cancellation or a state change without missing a broadcast.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// UnlockPINSession unlocks a PIN-locked session before it is mounted.
// Decrypts the session key with the PIN and unblocks the tracker.
func (a *ProviderAccount) UnlockPINSession(ctx context.Context, ref *session.SessionRef, pin []byte) error {
	// Validate the provider reference before resolving Session storage.
	if err := ref.Validate(); err != nil {
		return err
	}

	// Resolve the account and Session identifiers used by the lock store.
	provRef := ref.GetProviderResourceRef()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Build the object store to read PIN lock files.
	volID := a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, a.p.b, false, objectStoreID, volID, nil)
	if err != nil {
		return errors.Wrap(err, "mount session object store for unlock")
	}
	defer diRef.Release()
	objStore := objStoreHandle.GetObjectStore()

	// Read the PIN lock files.
	encPriv, encSymKey, config, err := session_lock.ReadPINLockFiles(ctx, objStore, sessionID)
	if err != nil {
		return errors.Wrap(err, "read PIN lock files")
	}
	if encPriv == nil || encSymKey == nil || config == nil {
		return errors.New("session is not PIN-locked")
	}

	// Decrypt the session private key with the PIN.
	privPEM, err := session_lock.UnlockPIN(encPriv, encSymKey, config, pin)
	if err != nil {
		return err
	}

	// Unblock the tracker waiting on its unlock, or install the key on the
	// locked Session that other mounts keep running past that wait.
	defer scrub.Scrub(privPEM)
	tkrRef, tkr, _ := a.sessions.AddKeyRef(sessionID)
	defer tkrRef.Release()
	tkr.ref.SetResult(ref, nil)
	if held, ok := tkr.unlock.Deliver(privPEM); ok {
		if err := held.unlockWithPEM(ctx, privPEM); err != nil {
			return err
		}
	}

	// Retain the unlock until the Session has installed its own lifetime pin.
	_, err = tkr.sessionProm.Await(ctx)
	return err
}

// GetPINSessionRecoveryState reports that cloud PIN reset can use the account
// credential recovery path.
func (a *ProviderAccount) GetPINSessionRecoveryState(ctx context.Context, ref *session.SessionRef) (session.SessionRecoveryState, error) {
	// Validate the Session reference and advertise account recovery.
	if err := ref.Validate(); err != nil {
		return session.SessionRecoveryState_SESSION_RECOVERY_STATE_UNKNOWN, err
	}
	return session.SessionRecoveryState_SESSION_RECOVERY_STATE_AVAILABLE, nil
}

// ResetPINSession resets a PIN-locked session by deleting all lock files
// and the stored key. The session tracker will generate a fresh key on
// next mount.
func (a *ProviderAccount) ResetPINSession(ctx context.Context, ref *session.SessionRef, _ *session.EntityCredential) error {
	// Validate the provider reference before deleting Session lock material.
	if err := ref.Validate(); err != nil {
		return err
	}

	// Resolve the account and Session identifiers used by the lock store.
	provRef := ref.GetProviderResourceRef()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Mount the Session object store that owns lock and registration records.
	volID := a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, a.p.b, false, objectStoreID, volID, nil)
	if err != nil {
		return errors.Wrap(err, "mount session object store for reset")
	}
	defer diRef.Release()
	objStore := objStoreHandle.GetObjectStore()

	// Delete all lock files and the stored key.
	err = kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) {
			return objStore.NewTransaction(ctx, true)
		},
		func(ctx context.Context, tx kvtx.Tx) error {
			// Delete the Session lock records before replacing its tracker.
			for _, key := range [][]byte{
				session_lock.MakeKey(sessionID, session_lock.SuffixPK),
				session_lock.MakeKey(sessionID, session_lock.SuffixLocked),
				session_lock.MakeKey(sessionID, session_lock.SuffixLockKey),
				session_lock.MakeKey(sessionID, session_lock.SuffixLockParams),
				session_lock.MakeKey(sessionID, session_lock.SuffixEnvelope),
				[]byte(sessionID + "/registered"),
			} {
				if err := tx.Delete(ctx, key); err != nil {
					return err
				}
			}
			return nil
		},
	)
	if err != nil {
		return errors.Wrap(err, "delete lock files")
	}

	// Restart the tracker so it generates a fresh key.
	a.sessions.RemoveKey(sessionID)

	return nil
}

// MountSession tries to mount a Session returning the session and a release
// function.
func (a *ProviderAccount) MountSession(ctx context.Context, ref *session.SessionRef, released func()) (session.Session, func(), error) {
	// Validate the provider reference before acquiring its tracker.
	if err := ref.Validate(); err != nil {
		return nil, nil, err
	}

	// Acquire the keyed tracker that exclusively owns this Session lifecycle.
	sessionID := ref.GetProviderResourceRef().GetId()
	tkrRef, tkr, _ := a.sessions.AddKeyRef(sessionID)

	// Set the ref in the tracker if not set.
	tkr.ref.SetResult(ref, nil)

	// Await the session handle to be ready.
	ws, err := tkr.sessionProm.Await(ctx)
	if err != nil {
		tkrRef.Release()
		return nil, nil, err
	}

	// Return the mounted Session with the caller's tracker release callback.
	return ws, tkrRef.Release, nil
}

// _ is a type assertion
var (
	_ session.SessionProvider = (*ProviderAccount)(nil)
	_ session.Session         = (*Session)(nil)
)
