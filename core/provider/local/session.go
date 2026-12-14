package provider_local

import (
	"context"
	"crypto/rand"
	"os"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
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
	ctx context.Context
	tkr *sessionTracker

	objStore object.ObjectStore
	// stateAtomMgr manages shared session state atom stores.
	stateAtomMgr *resource_state.StateAtomManager
	// stateAtomStoreIndex tracks known session state atom store ids.
	stateAtomStoreIndex *session.StateAtomStoreIndex
	sessionPriv         crypto.PrivKey
	sessionKemPriv      crypto.KemPrivKey
	sessionBundle       *peer.PeerKeyBundle
	sessionPid          peer.ID
	storageKey          [32]byte

	// pairingMu guards the engine for this unlocked Session lifetime.
	pairingMu     sync.Mutex
	pairingEngine *pairing.Engine
	pairingCancel context.CancelFunc

	// transitionWatcher follows account redirects only while unlocked.
	transitionWatcher *routine.RoutineContainer

	// lockTransition serializes startup and changes to the unlocked lifetime.
	lockTransition csync.Mutex

	// lockMode is the current lock mode, set during init and SetLockMode.
	lockMode session_lock.SessionLockMode
	// directP2PEnabled is the persisted Session-local transport policy.
	directP2PEnabled bool
	// bcast guards lock state and transport policy changes.
	bcast broadcast.Broadcast
}

// GetBus returns the bus used for the session.
func (s *Session) GetBus() bus.Bus {
	return s.tkr.a.t.p.b
}

// GetSessionRef returns the ref to the session.
func (s *Session) GetSessionRef() *session.SessionRef {
	return &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                s.tkr.id,
			ProviderId:        s.tkr.a.t.p.info.GetProviderId(),
			ProviderAccountId: s.tkr.a.t.accountInfo.GetProviderAccountId(),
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
		priv = s.sessionPriv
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
	store, err := s.stateAtomMgr.GetOrCreateStore(ctx, storeID)
	if err != nil {
		return nil, err
	}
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
	mode, err := session_lock.ReadLockMode(ctx, s.objStore, s.tkr.id)
	if err != nil {
		return 0, false, err
	}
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

// SetDirectP2PEnabled persists and updates the Session-local transport policy.
func (s *Session) SetDirectP2PEnabled(ctx context.Context, enabled bool) error {
	// Acquire the session controller and read mounted metadata.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, s.GetBus(), "", false, nil)
	if err != nil {
		return err
	}
	defer sessionCtrlRef.Release()

	// Resolve the session metadata record and fill defaults on first update.
	ref := s.GetSessionRef()
	meta, err := session.LookupSessionMetadata(ctx, sessionCtrl, ref)
	if err != nil {
		return err
	}
	if meta == nil {
		meta = &session.SessionMetadata{
			ProviderDisplayName: "Local",
			ProviderId:          ProviderID,
		}
	}

	// Persist the direct-transport policy in session metadata.
	meta.DirectP2PDisabled = !enabled
	if err := sessionCtrl.UpdateSessionMetadata(ctx, ref, meta); err != nil {
		return err
	}

	// Publish the updated transport policy to watchers.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.directP2PEnabled = enabled
		broadcast()
	})
	return nil
}

// UnlockSession unlocks a PIN-locked session. No-op if already unlocked.
func (s *Session) UnlockSession(ctx context.Context, pin []byte) error {
	// Hold the lock transition until unlock finishes.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Return when the session is already unlocked or not PIN-locked.
	if s.sessionPriv != nil {
		return nil
	}
	if s.lockMode != session_lock.SessionLockMode_PIN_ENCRYPTED {
		return errors.New("session is not PIN-locked")
	}

	// Read the PIN lock files for this session.
	encPriv, encSymKey, config, err := session_lock.ReadPINLockFiles(ctx, s.objStore, s.tkr.id)
	if err != nil {
		return errors.Wrap(err, "read PIN lock files")
	}
	if encPriv == nil || encSymKey == nil || config == nil {
		return errors.New("PIN lock files not found")
	}

	// Unlock the session private key with the PIN and scrub the PEM.
	privPEM, err := session_lock.UnlockPIN(encPriv, encSymKey, config, pin)
	if err != nil {
		return err
	}
	defer scrub.Scrub(privPEM)

	// Install the unlocked identity on this running Session.
	return s.installUnlockedKey(ctx, privPEM)
}

// unlockWithPEM installs a key UnlockPINSession already opened with the PIN on
// this running Session, which LockSession locked while another mount kept its
// tracker alive. No-op if the Session is already unlocked.
func (s *Session) unlockWithPEM(ctx context.Context, privPEM []byte) error {
	// Hold the lock transition until the key is installed.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Install the key unless a concurrent unlock already restored it.
	if s.sessionPriv != nil {
		return nil
	}
	return s.installUnlockedKey(ctx, privPEM)
}

// installUnlockedKey parses a PIN-unlocked identity and republishes this
// Session as unlocked. The caller holds lockTransition.
func (s *Session) installUnlockedKey(ctx context.Context, privPEM []byte) error {
	// Parse the unlocked session identity (signing key + optional KEM key/bundle).
	privKey, kemKey, bundle, err := keypem.ParseIdentityPem(privPEM)
	if err != nil {
		return errors.Wrap(err, "parse unlocked key")
	}
	if bundle != nil {
		privKey = peer.WrapBundlePrivKey(privKey, kemKey, bundle)
	}

	// Install the unlocked private key and optional PQ identity on the session.
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		s.sessionPriv = privKey
		s.sessionKemPriv = kemKey
		if bundle != nil {
			s.sessionBundle = bundle
		}
	})

	// Pin the session, publish it, and start its account-transition watcher.
	s.tkr.clearLocked(s)
	selfRef, _, _ := s.tkr.a.sessions.AddKeyRef(s.tkr.id)
	s.tkr.setPinnedRef(selfRef.Release)
	s.tkr.sessionProm.SetResult(s, nil)
	if s.transitionWatcher != nil {
		s.transitionWatcher.SetContext(s.ctx, true)
	}

	// Broadcast the unlocked state.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})

	return s.tkr.startTransport(ctx, privKey)
}

// LockSession locks a running session, scrubbing the privkey from memory.
// The session tracker will restart and enter PIN-wait state when re-mounted.
func (s *Session) LockSession(ctx context.Context) error {
	// Hold the lock transition until locking finishes.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Refuse a session that is not PIN-locked, and return when it is already locked.
	if s.lockMode != session_lock.SessionLockMode_PIN_ENCRYPTED {
		return errors.New("cannot lock: PIN mode not configured")
	}
	if s.sessionPriv == nil {
		return nil
	}

	// Stop pairing and the account-transition watcher before the transport ends.
	s.clearPairingEngine()
	if s.transitionWatcher != nil {
		s.transitionWatcher.ClearContext()
		if err := s.transitionWatcher.WaitExited(ctx, true, nil); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}

	// End authenticated transport use before clearing the unlocked credential.
	if err := s.tkr.a.stopSessionPeerTransport(ctx, s.sessionPid); err != nil {
		return err
	}

	// Scrub the private signing and KEM keys from memory.
	if raw, err := s.sessionPriv.Raw(); err == nil {
		scrub.Scrub(raw)
	}
	if s.sessionKemPriv != nil {
		if raw, err := s.sessionKemPriv.Raw(); err == nil {
			scrub.Scrub(raw)
		}
	}
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		s.sessionPriv = nil
		s.sessionKemPriv = nil
	})

	// Invalidate the session so new mounts trigger a tracker restart, and
	// record it so a pre-mount unlock reaches it while other mounts hold it.
	s.tkr.sessionProm.SetPromise(nil)
	s.tkr.markLocked(s)
	s.tkr.releasePinnedRef()

	// Broadcast locked=true so WatchLockState emits.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})

	return nil
}

// SetLockMode changes the session lock mode. Hot switch: session stays running.
func (s *Session) SetLockMode(ctx context.Context, mode session.SessionLockMode, pin []byte) error {
	// Hold the lock transition until the mode change finishes.
	release, err := s.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Require an unlocked session and marshal its full identity PEM.
	if s.sessionPriv == nil {
		return errors.New("session is locked")
	}
	privPEM, err := keypem.MarshalIdentityPem(s.sessionPriv, s.sessionKemPriv, s.sessionBundle)
	if err != nil {
		return err
	}
	defer scrub.Scrub(privPEM)

	// Write the private key in the requested lock mode.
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

	// Publish the new lock mode to lock-state watchers.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.lockMode = session_lock.SessionLockMode(mode)
		broadcast()
	})

	// Update session metadata so the pre-mount PIN overlay hint stays current.
	s.updateSessionMetadata(ctx, mode)
	return nil
}

// updateSessionMetadata updates the session controller metadata with the
// current lock mode. It reads existing metadata first to preserve other fields.
func (s *Session) updateSessionMetadata(ctx context.Context, mode session.SessionLockMode) {
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, s.GetBus(), "", true, nil)
	if err != nil || sessionCtrl == nil {
		return
	}
	defer sessionCtrlRef.Release()

	_ = updateSessionLockModeMetadata(ctx, sessionCtrl, s.GetSessionRef(), mode)
}

// updateSessionLockModeMetadata mirrors the lock mode without replacing the
// stable identity that keeps a mounted Session attached.
func updateSessionLockModeMetadata(
	ctx context.Context,
	ctrl session.SessionController,
	ref *session.SessionRef,
	mode session.SessionLockMode,
) error {
	// Load the current metadata, or start one for an unregistered Session.
	meta, err := session.LookupSessionMetadata(ctx, ctrl, ref)
	if err != nil {
		return err
	}
	if meta == nil {
		providerRef := ref.GetProviderResourceRef()
		meta = &session.SessionMetadata{
			ProviderDisplayName: "Local",
			ProviderId:          providerRef.GetProviderId(),
			ProviderAccountId:   providerRef.GetProviderAccountId(),
		}
	}

	// Store the new lock mode.
	meta.LockMode = mode
	return ctrl.UpdateSessionMetadata(ctx, ref, meta)
}

// WatchLockState calls the callback with the current lock state and on changes.
func (s *Session) WatchLockState(ctx context.Context, cb func(mode session.SessionLockMode, locked bool)) error {
	for {
		var ch <-chan struct{}
		var mode session.SessionLockMode
		var locked bool
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch = getWaitCh()
			mode = session.SessionLockMode(s.lockMode)
			locked = s.sessionPriv == nil
		})
		cb(mode, locked)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// sessionTracker tracks a Session in the ProviderAccount.
type sessionTracker struct {
	// a is the provider account.
	a *ProviderAccount
	// id is the session ID.
	id string
	// cloudAccountID links this local session to a cloud account (empty for standalone).
	cloudAccountID string
	// seedPEM is an optional session private key PEM used only when the
	// session has no stored key yet. An existing stored key wins so the
	// session reopens with its durable identity.
	seedPEM []byte
	// ref is the reference set when instantiating the tracker.
	ref *promise.Promise[*session.SessionRef]
	// sessionProm is the session promise container.
	sessionProm *promise.PromiseContainer[*Session]
	// unlockProm is set when PIN-locked. Unblocks when UnlockSession is called.
	// LockSession replaces it under lockedMtx.
	unlockProm *promise.PromiseContainer[[]byte]
	// lockedMtx guards locked and the LockSession replacement of unlockProm.
	lockedMtx sync.Mutex
	// locked is the running Session LockSession locked. Other mounts can keep
	// it alive past its unlock wait, so a pre-mount unlock installs the key on it.
	locked *Session
	// pinnedRefMtx guards the reference retaining this unlocked Session.
	pinnedRefMtx       sync.Mutex
	releasePinnedRefFn func()
}

// setPinnedRef retains the tracker across temporary mount handoffs.
func (t *sessionTracker) setPinnedRef(release func()) {
	// Replace the pinned session reference and release the previous one.
	t.pinnedRefMtx.Lock()
	previous := t.releasePinnedRefFn
	t.releasePinnedRefFn = release
	t.pinnedRefMtx.Unlock()
	if previous != nil {
		previous()
	}
}

// markLocked records a running Session that LockSession locked and arms a
// fresh unlock wait for the tracker's next run.
func (t *sessionTracker) markLocked(s *Session) {
	// Swap the unlock wait and record the locked Session under one guard.
	t.lockedMtx.Lock()
	t.unlockProm = promise.NewPromiseContainer[[]byte]()
	t.locked = s
	t.lockedMtx.Unlock()
}

// clearLocked forgets s as the locked running Session once it unlocks or stops.
func (t *sessionTracker) clearLocked(s *Session) {
	// Clear the record only if it still names this Session.
	t.lockedMtx.Lock()
	if t.locked == s {
		t.locked = nil
	}
	t.lockedMtx.Unlock()
}

// deliverUnlock hands a PIN-unlocked key to the tracker run waiting for it, or
// returns the running locked Session that must install the key instead.
func (t *sessionTracker) deliverUnlock(privPEM []byte) *Session {
	// Prefer the running locked Session, which no longer awaits unlockProm.
	t.lockedMtx.Lock()
	defer t.lockedMtx.Unlock()
	if t.locked != nil {
		return t.locked
	}

	// Resolve the unlock wait of the tracker's next run.
	t.unlockProm.SetResult(slices.Clone(privPEM), nil)
	return nil
}

// releasePinnedRef releases the unlocked lifetime outside the reference guard.
func (t *sessionTracker) releasePinnedRef() {
	// Clear and release the pinned session reference.
	t.pinnedRefMtx.Lock()
	release := t.releasePinnedRefFn
	t.releasePinnedRefFn = nil
	t.pinnedRefMtx.Unlock()
	if release != nil {
		release()
	}
}

// startTransport starts the account's session transport and restores P2P
// sync for accounts with paired devices. Callers publish the Session first so
// local work never waits on transport startup. Returns only context.Canceled.
// Other failures are logged.
func (t *sessionTracker) startTransport(ctx context.Context, sessionPriv crypto.PrivKey) error {
	// Resolve the cloud relay for a linked account.
	relay := cloudRelayEndpoint{}
	if t.cloudAccountID != "" {
		relay = t.a.lookupCloudRelayEndpoint(ctx)
	}
	if relay.url == "" {
		relay = t.a.fallbackSignalingEndpoint()
	}

	// Start the session transport and its persistent peer sync.
	le := t.a.le.WithField("session-id", t.id)
	_, _, err := t.a.ensureSessionTransportWithOwner(ctx, t.a.lifecycleCtx, sessionPriv, relay.url, relay.signingEnvPrefix, false)
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if err != nil {
		le.WithError(err).Warn("failed to start session transport")
		return nil
	}
	if st := t.a.GetSessionTransport(); st != nil {
		if err := t.a.AutoStartP2PSyncIfNeeded(ctx, st); err != nil {
			le.WithError(err).Warn("failed to auto-start P2P sync")
		}
	}
	return nil
}

// buildSessionTracker builds a new sessionTracker for a session id.
func (a *ProviderAccount) buildSessionTracker(sessionID string) (keyed.Routine, *sessionTracker) {
	tracker := &sessionTracker{
		a:           a,
		id:          sessionID,
		ref:         promise.NewPromise[*session.SessionRef](),
		sessionProm: promise.NewPromiseContainer[*Session](),
		unlockProm:  promise.NewPromiseContainer[[]byte](),
	}
	return tracker.executeSessionTracker, tracker
}

// executeSessionTracker executes the sessionTracker for the session.
func (t *sessionTracker) executeSessionTracker(rctx context.Context) (rerr error) {
	// Clear old state if any.
	t.sessionProm.SetPromise(nil)
	defer func() {
		if rerr != nil && rerr != context.Canceled {
			t.sessionProm.SetResult(nil, rerr)
		}
	}()

	// Cancel the tracker context when this execution returns.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()

	// Log the session mount.
	le := t.a.le.WithField("session-id", t.id)
	le.Debug("mounting session")

	// Wait for the ref.
	sessionRef, err := t.ref.Await(ctx)
	if err != nil {
		return err
	}

	// Read the provider, account, and session ids from the session reference.
	provRef := sessionRef.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Mount ObjectStore in the account volume for session key storage.
	volID := t.a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerID, providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(
		ctx,
		t.a.t.p.b,
		false,
		objectStoreID,
		volID,
		ctxCancel,
	)
	if err != nil {
		return err
	}
	defer diRef.Release()

	// Log that the session object store mounted.
	le.Debug("mounted object store for session successfully")

	// Take the object store from the mounted handle.
	objStore := objStoreHandle.GetObjectStore()

	// Derive storage key from volume peer key.
	volPeer, err := t.a.vol.GetPeer(ctx, true)
	if err != nil {
		return err
	}
	volPrivKey, err := volPeer.GetPrivKey(ctx)
	if err != nil {
		return err
	}
	storageKey, err := session_lock.DeriveStorageKey(volPrivKey)
	if err != nil {
		return err
	}

	// Check lock mode.
	lockMode, err := session_lock.ReadLockMode(ctx, objStore, sessionID)
	if err != nil {
		return err
	}
	if t.cloudAccountID == "" {
		var linkedCloudAccountID string
		err := kvtx.RunTransaction(ctx, false,
			func(ctx context.Context) (kvtx.Tx, error) {
				return objStore.NewTransaction(ctx, false)
			},
			func(ctx context.Context, tx kvtx.Tx) error {
				data, found, err := tx.Get(ctx, LinkedCloudKey(sessionID))
				if err != nil {
					return err
				}
				if found && len(data) != 0 {
					linkedCloudAccountID = string(data)
				}
				return nil
			},
		)
		if err != nil {
			return err
		}
		t.cloudAccountID = linkedCloudAccountID
	}

	// Hold the unlocked PEM and private key across the lock-mode branches.
	var privPEM []byte
	var sessionPriv crypto.PrivKey

	// Load or wait for the session private key according to the lock mode.
	var (
		sessionKemPriv crypto.KemPrivKey
		sessionBundle  *peer.PeerKeyBundle
	)
	if lockMode == session_lock.SessionLockMode_PIN_ENCRYPTED {
		// Block until unlock RPC is called.
		le.Debug("session is PIN-locked, waiting for unlock")
		privPEM, err = t.unlockProm.Await(ctx)
		if err != nil {
			return err
		}
		sessionPriv, sessionKemPriv, sessionBundle, err = keypem.ParseIdentityPem(privPEM)
		if err != nil {
			return err
		}
	}
	if lockMode != session_lock.SessionLockMode_PIN_ENCRYPTED {
		// Auto-unlock: read and decrypt the session key.
		data, found, err := session_lock.ReadAutoUnlockKey(ctx, objStore, sessionID)
		if err != nil {
			return err
		}

		if found {
			privPEM, err = session_lock.DecryptAutoUnlock(storageKey, data)
			if err != nil {
				return err
			}
			sessionPriv, sessionKemPriv, sessionBundle, err = keypem.ParseIdentityPem(privPEM)
			if err != nil {
				return err
			}
		}
		if !found {
			// Generate new key (first time), or seed from the supplied key.
			le.Debug("initializing session priv key")
			seedPEM := t.seedPEM
			if len(seedPEM) == 0 {
				// The account volume can restart before the
				// caller re-opens the session. The
				// provider-level seed keeps the identity.
				seedPEM = t.a.t.p.getSeedKey(providerID, providerAccountID, sessionID)
			}
			if len(seedPEM) != 0 {
				sessionPriv, sessionKemPriv, sessionBundle, err = keypem.ParseIdentityPem(seedPEM)
				if err != nil {
					return errors.Wrap(err, "parse session seed key")
				}
			} else if os.Getenv("SPACEWAVE_PQ_DEFAULT_KEYS") == "1" {
				// PQ identities stay opt-in: Spacewave Cloud
				// caches a PQ key only for a peer registered
				// as a Cloud Session and refuses the upload of
				// any other with unknown_session, so a local
				// PQ session cannot reach Cloud signaling,
				// pairing or account migration. Making PQ the
				// default needs a Cloud admission path for
				// local peers first.
				sessionPriv, sessionKemPriv, sessionBundle, _, err = peer.GeneratePQIdentity(rand.Reader)
				if err != nil {
					return err
				}
			} else {
				sessionPriv, _, err = crypto.GenerateEd25519Key(rand.Reader)
				if err != nil {
					return err
				}
			}
			privPEM, err = keypem.MarshalIdentityPem(sessionPriv, sessionKemPriv, sessionBundle)
			if err != nil {
				return err
			}
			defer scrub.Scrub(privPEM)

			encPriv, err := session_lock.EncryptAutoUnlock(storageKey, privPEM)
			if err != nil {
				return err
			}
			if err := session_lock.WriteAutoUnlock(ctx, objStore, sessionID, encPriv); err != nil {
				return err
			}

			// Write linked-cloud cross-reference if this session is linked to a cloud account.
			if t.cloudAccountID != "" {
				_ = kvtx.RunTransaction(ctx, true,
					func(ctx context.Context) (kvtx.Tx, error) {
						return objStore.NewTransaction(ctx, true)
					},
					func(ctx context.Context, tx kvtx.Tx) error {
						return tx.Set(ctx, LinkedCloudKey(sessionID), []byte(t.cloudAccountID))
					},
				)
			}
		}
	}

	// Wrap PQ signing keys with their KEM key and bundle so every consumer
	// (transport, TLS, signatures, grants) derives the same bundle peer ID.
	if sessionBundle != nil {
		sessionPriv = peer.WrapBundlePrivKey(sessionPriv, sessionKemPriv, sessionBundle)
	}

	// Derive the session peer id from the bundle (PQ) or signing key (legacy).
	sessionPeerID, err := peer.IDFromPrivateKey(sessionPriv)
	if err != nil {
		return err
	}

	// Log the loaded session peer.
	le.WithField("sess-peer-id", sessionPeerID.String()).Debug("loaded session peer")

	// Build the state-atom manager and release it when the tracker returns.
	stateAtomMgr := resource_state.NewStateAtomManager(t.a.t.p.b, objectStoreID, volID)
	defer stateAtomMgr.Release()

	// Read the persisted direct-P2P policy from session metadata when a session
	// controller is mounted, defaulting to enabled.
	directP2PEnabled := true
	if sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, t.a.t.p.b, "", true, nil); err == nil && sessionCtrl != nil {
		if meta, err := session.LookupSessionMetadata(ctx, sessionCtrl, sessionRef); err == nil && meta != nil {
			directP2PEnabled = !meta.GetDirectP2PDisabled()
		}
		if sessionCtrlRef != nil {
			sessionCtrlRef.Release()
		}
	}

	// Build the session and its account-transition watcher.
	so := &Session{
		ctx:                 ctx,
		tkr:                 t,
		objStore:            objStore,
		stateAtomMgr:        stateAtomMgr,
		stateAtomStoreIndex: session.NewStateAtomStoreIndex(objStore),
		sessionPriv:         sessionPriv,
		sessionKemPriv:      sessionKemPriv,
		sessionBundle:       sessionBundle,
		sessionPid:          sessionPeerID,
		storageKey:          storageKey,
		lockMode:            lockMode,
		directP2PEnabled:    directP2PEnabled,
	}
	so.transitionWatcher = routine.NewRoutineContainerWithLogger(le.WithField("routine", "account-transition"), routine.WithRetry(providerBackoff))
	so.transitionWatcher.SetRoutine(so.waitAccountTransition)

	// An unlocked credential remains available until locking or account shutdown.
	// Pin before publication so temporary mounts cannot discard PIN authorization.
	selfRef, _, _ := t.a.sessions.AddKeyRef(t.id)
	t.setPinnedRef(selfRef.Release)
	defer t.releasePinnedRef()
	defer t.sessionProm.SetPromise(nil)
	defer t.clearLocked(so)
	t.a.setLinkedCloudAccountID(t.cloudAccountID)

	// Transport and background replication belong to the account. A temporary
	// Session mount ending must not tear down the next consumer's connection.
	// PIN credentials remain authorized only for the unlocked Session lifetime.
	defer func() {
		if so.lockMode == session_lock.SessionLockMode_PIN_ENCRYPTED {
			cleanupCtx, cancel := sessionTransportCleanupContext(ctx)
			defer cancel()
			if err := t.a.stopSessionPeerTransport(cleanupCtx, sessionPeerID); err != nil {
				le.WithError(err).Warn("failed to stop locked session transport")
			}
		}
	}()
	so.transitionWatcher.SetContext(ctx, false)
	defer func() {
		if exited, _ := so.transitionWatcher.SetRoutine(nil); exited != nil {
			<-exited
		}
	}()
	t.sessionProm.SetResult(so, nil)

	// Always start the session transport. Only cloud-linked local accounts
	// need the cloud signaling controller. No-cloud accounts can run direct
	// manual links through the same session bus.
	if err := t.startTransport(ctx, sessionPriv); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// UnlockPINSession unlocks a PIN-locked session before it is mounted.
// Stores the decrypted key on the ProviderAccount for the tracker to consume.
func (a *ProviderAccount) UnlockPINSession(ctx context.Context, ref *session.SessionRef, pin []byte) error {
	// Reject a session reference that does not validate.
	if err := ref.Validate(); err != nil {
		return err
	}

	// Read the provider, account, and session ids from the reference.
	provRef := ref.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Build the object store to read PIN lock files.
	volID := a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerID, providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, a.t.p.b, false, objectStoreID, volID, nil)
	if err != nil {
		return errors.Wrap(err, "mount session object store for unlock")
	}
	defer diRef.Release()

	// Take the object store from the mounted handle.
	objStore := objStoreHandle.GetObjectStore()

	// Read PIN lock files.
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

	// Unblock the tracker waiting on unlockProm, or install the key on the
	// locked Session that other mounts keep running past that wait.
	defer scrub.Scrub(privPEM)
	tkrRef, tkr, _ := a.sessions.AddKeyRef(sessionID)
	defer tkrRef.Release()
	tkr.ref.SetResult(ref, nil)
	if held := tkr.deliverUnlock(privPEM); held != nil {
		if err := held.unlockWithPEM(ctx, privPEM); err != nil {
			return err
		}
	}

	// Retain the unlock until the Session has installed its own lifetime pin.
	_, err = tkr.sessionProm.Await(ctx)
	return err
}

// MountSession tries to mount a Session, returning the session and a release
// function.
//
// It is usually called by the provider controller.
func (a *ProviderAccount) MountSession(ctx context.Context, ref *session.SessionRef, released func()) (session.Session, func(), error) {
	// Reject a session reference that does not validate.
	if err := ref.Validate(); err != nil {
		return nil, nil, err
	}

	// Retain the session tracker until the caller releases the mount.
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

	return ws, tkrRef.Release, nil
}

// GetPINSessionRecoveryState reports whether the local PIN reset path has a
// recovery envelope to unlock with a password or backup key.
func (a *ProviderAccount) GetPINSessionRecoveryState(ctx context.Context, ref *session.SessionRef) (session.SessionRecoveryState, error) {
	// Reject a session reference that does not validate.
	if err := ref.Validate(); err != nil {
		return session.SessionRecoveryState_SESSION_RECOVERY_STATE_UNKNOWN, err
	}

	// Read the provider, account, and session ids from the reference.
	provRef := ref.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Mount the session object store and release it when the check returns.
	volID := a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerID, providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, a.t.p.b, false, objectStoreID, volID, nil)
	if err != nil {
		return session.SessionRecoveryState_SESSION_RECOVERY_STATE_UNKNOWN, errors.Wrap(err, "mount session object store for recovery status")
	}
	defer diRef.Release()

	// Report envelope recovery when a session envelope is present.
	hasEnvelope, err := HasSessionEnvelope(ctx, objStoreHandle.GetObjectStore(), sessionID)
	if err != nil {
		return session.SessionRecoveryState_SESSION_RECOVERY_STATE_UNKNOWN, err
	}
	if hasEnvelope {
		return session.SessionRecoveryState_SESSION_RECOVERY_STATE_AVAILABLE, nil
	}
	return session.SessionRecoveryState_SESSION_RECOVERY_STATE_UNAVAILABLE, nil
}

// ResetPINSession resets a PIN-locked session via envelope recovery.
// Derives the entity key from the credential, recovers the session
// private key from the envelope, re-encrypts it in auto-unlock mode,
// and restarts the session tracker.
func (a *ProviderAccount) ResetPINSession(ctx context.Context, ref *session.SessionRef, cred *session.EntityCredential) error {
	// Require a valid session reference and an entity credential.
	if err := ref.Validate(); err != nil {
		return err
	}
	if cred == nil {
		return errors.New("credential is required for local session reset")
	}

	// Read the provider, account, and session ids from the reference.
	provRef := ref.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Mount the session object store and release it when the reset returns.
	volID := a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerID, providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(ctx, a.t.p.b, false, objectStoreID, volID, nil)
	if err != nil {
		return errors.Wrap(err, "mount session object store for reset")
	}
	defer diRef.Release()

	// Take the object store from the mounted handle.
	objStore := objStoreHandle.GetObjectStore()

	// Derive entity private key from credential.
	entityPrivKeys, err := resolveEntityPrivKeys(providerAccountID, cred)
	if err != nil {
		return err
	}

	// Recover session private key from envelope.
	recoveredKey, err := UnlockSessionFromEnvelope(ctx, objStore, sessionID, entityPrivKeys)
	if err != nil {
		return errors.Wrap(err, "envelope recovery")
	}

	// Re-encrypt recovered key (with optional PQ KEM key and bundle) in auto-unlock mode.
	var (
		recoveredKem    crypto.KemPrivKey
		recoveredBundle *peer.PeerKeyBundle
	)
	if bpk, ok := recoveredKey.(peer.BundlePrivKey); ok {
		recoveredKem = bpk.GetKemPrivKey()
		recoveredBundle = bpk.GetKeyBundle()
	}
	pemData, err := keypem.MarshalIdentityPem(recoveredKey, recoveredKem, recoveredBundle)
	if err != nil {
		return errors.Wrap(err, "marshal recovered key")
	}
	defer scrub.Scrub(pemData)

	// Derive storage key from volume for auto-unlock encryption.
	volPeer, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get volume peer")
	}
	volPrivKey, err := volPeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get volume private key")
	}
	storageKey, err := session_lock.DeriveStorageKey(volPrivKey)
	if err != nil {
		return errors.Wrap(err, "derive storage key")
	}

	// Encrypt the recovered key for auto-unlock.
	encPriv, err := session_lock.EncryptAutoUnlock(storageKey, pemData)
	if err != nil {
		return errors.Wrap(err, "encrypt recovered key")
	}

	// Replace the PIN lock with the auto-unlock ciphertext.
	if err := session_lock.WriteAutoUnlock(ctx, objStore, sessionID, encPriv); err != nil {
		return errors.Wrap(err, "write auto-unlock key")
	}

	// Restart the tracker to pick up the recovered key.
	a.sessions.RemoveKey(sessionID)

	return nil
}

// _ is a type assertion.
var (
	_ session.SessionProvider = (*ProviderAccount)(nil)
	_ session.Session         = (*Session)(nil)
)
