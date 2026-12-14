package provider_spacewave

import (
	"context"
	"crypto/rand"
	"slices"
	"sync"

	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	"github.com/aperturerobotics/util/routine"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	resource_state "github.com/s4wave/spacewave/bldr/resource/state"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

// sessionTracker tracks a Session in the ProviderAccount.
type sessionTracker struct {
	// a is the provider account.
	a *ProviderAccount
	// id is the Session identifier.
	id string
	// ref is the reference to the session, set when instantiating the tracker.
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
	// pinnedRefMtx guards releasePinnedRefFn.
	pinnedRefMtx sync.Mutex
	// releasePinnedRefFn drops the self-ref that keeps the tracker alive.
	releasePinnedRefFn func()
}

// setPinnedRef installs the current self-ref release callback.
func (t *sessionTracker) setPinnedRef(release func()) {
	t.pinnedRefMtx.Lock()
	t.releasePinnedRefFn = release
	t.pinnedRefMtx.Unlock()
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

// releasePinnedRef drops the current self-ref, if any.
func (t *sessionTracker) releasePinnedRef() {
	// Detach the release callback while holding its guard.
	t.pinnedRefMtx.Lock()
	release := t.releasePinnedRefFn
	t.releasePinnedRefFn = nil
	t.pinnedRefMtx.Unlock()

	// Release outside the guard because the refcount may run lifecycle callbacks.
	if release != nil {
		release()
	}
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
	// Clear the prior result and publish any terminal mount failure.
	t.sessionProm.SetPromise(nil)
	defer func() {
		if rerr != nil && rerr != context.Canceled {
			t.sessionProm.SetResult(nil, rerr)
		}
	}()

	// Bind mounted resources and transports to this tracker execution.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()

	// Attach the Session identity to lifecycle logs.
	le := t.a.le.WithField("session-id", t.id)
	le.Debug("mounting session")

	// Wait for the ref.
	sessionRef, err := t.ref.Await(ctx)
	if err != nil {
		return err
	}

	// Bind this tracker to logout before it acquires credentials or starts workers.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, t.a.p.b, "", false, nil)
	if err != nil {
		return errors.Wrap(err, "lookup session lifetime controller")
	}
	defer sessionCtrlRef.Release()
	finished := promise.NewPromise[struct{}]()
	releaseLifetime := sessionCtrl.TrackSession(sessionRef, func(stopCtx context.Context) error {
		t.a.sessions.RemoveKey(t.id)
		_, err := finished.Await(stopCtx)
		t.sessionProm.SetResult(nil, session.ErrSessionNotFound)
		return err
	})
	defer func() {
		finished.SetResult(struct{}{}, nil)
		releaseLifetime()
	}()

	// Resolve the account and Session storage identifiers.
	provRef := sessionRef.GetProviderResourceRef()
	providerAccountID := provRef.GetProviderAccountId()
	sessionID := provRef.GetId()

	// Mount ObjectStore in the account volume for session key storage.
	volID := t.a.vol.GetID()
	objectStoreID := SessionObjectStoreID(providerAccountID)
	objStoreHandle, _, diRef, err := volume.ExBuildObjectStoreAPI(
		ctx, t.a.p.b, false, objectStoreID, volID, ctxCancel,
	)
	if err != nil {
		return errors.Wrap(err, "mounting session object store")
	}
	defer diRef.Release()
	objStore := objStoreHandle.GetObjectStore()

	// Derive the storage key from the volume peer key.
	volPeer, err := t.a.vol.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get volume peer")
	}
	volPrivKey, err := volPeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get volume priv key")
	}
	storageKey, err := session_lock.DeriveStorageKey(volPrivKey)
	if err != nil {
		return errors.Wrap(err, "derive storage key")
	}

	// Check the lock mode.
	lockMode, err := session_lock.ReadLockMode(ctx, objStore, sessionID)
	if err != nil {
		return errors.Wrap(err, "read lock mode")
	}

	// Load or create the private key according to the persisted lock mode.
	sessionPriv, err := t.loadSessionPrivateKey(ctx, objStore, lockMode, storageKey)
	if err != nil {
		return err
	}

	// Derive the transport identity from the unlocked private key.
	sessionPeerID, err := peer.IDFromPrivateKey(sessionPriv)
	if err != nil {
		return err
	}
	le.WithField("sess-peer-id", sessionPeerID.String()).Debug("loaded session peer")

	// Check if this session peer ID is already registered with the cloud.
	regKey := []byte(sessionID + "/registered")
	registered := false
	if err := func() error {
		err := kvtx.RunTransaction(ctx, false,
			func(ctx context.Context) (kvtx.Tx, error) {
				return objStore.NewTransaction(ctx, false)
			},
			func(ctx context.Context, tx kvtx.Tx) error {
				data, found, err := tx.Get(ctx, regKey)
				if err != nil {
					return err
				}
				registered = found && string(data) == sessionPeerID.String()
				return nil
			},
		)
		return err
	}(); err != nil {
		return errors.Wrap(err, "check session registration state")
	}

	// Release the account signer even when registration or later startup fails.
	defer t.a.dropSessionClientForSession(t.id)

	// Register identities that have not yet been accepted for this key.
	var registeredObserved *api.ObservedSessionMetadata
	if !registered {
		observed, err := t.registerSession(ctx, objStore, sessionPeerID)
		if err != nil {
			return err
		}
		registeredObserved = observed
	}

	// Bind every retained transport and account key to this unlocked generation.
	credential := newSessionCredential(ctx, sessionPriv)
	defer credential.revoke()

	// Keep the account signer pinned to the first mounted session unless this
	// tracker already owns the signer slot.
	t.a.maybeSetSessionClient(t.id, credential, sessionPeerID)
	if !registered {
		t.a.bumpSelfRejoinSweepGeneration()
	}

	// Load the persisted direct-transport policy from the metadata owner.
	sessionMeta, err := session.LookupSessionMetadata(ctx, sessionCtrl, sessionRef)
	if err != nil {
		return errors.Wrap(err, "load direct P2P policy")
	}
	directP2PEnabled := directP2PEnabledFromMetadata(sessionMeta)

	// Create the Session once. Lock/unlock mutates its fields in place
	// so existing references (MountSession directive, SessionResource)
	// always see the current state.
	stateAtomMgr := resource_state.NewStateAtomManager(t.a.p.b, objectStoreID, volID)
	defer stateAtomMgr.Release()
	so := &Session{
		tkr:                 t,
		objStore:            objStore,
		stateAtomMgr:        stateAtomMgr,
		stateAtomStoreIndex: session.NewStateAtomStoreIndex(objStore),
		lifecycleCtx:        ctx,
		directP2PEnabled:    directP2PEnabled,
		sessionPriv:         credential,
		sessionPid:          sessionPeerID,
		storageKey:          storageKey,
		lockMode:            lockMode,
	}

	// Prepare the account transition and transport authorization watchers.
	so.transitionWatcher = routine.NewRoutineContainerWithLogger(le.WithField("routine", "account-transition"), routine.WithRetry(providerBackoff))
	so.transitionWatcher.SetRoutine(so.watchAccountTransition)
	so.transportWatcher = routine.NewRoutineContainerWithLogger(le.WithField("routine", "session-transport"), routine.WithRetry(providerBackoff))
	so.transportWatcher.SetRoutine(so.watchSessionTransport)

	// Retain account storage before publishing the Session to callers.
	accountRef, _, _ := t.a.p.accountRc.AddKeyRef(t.a.accountID)
	defer accountRef.Release()

	// Publishing permits account initialization to use this Session signer.
	// Locking must wait until startup has finished installing its workers.
	releaseStartup, err := so.lockTransition.Lock(ctx)
	if err != nil {
		return err
	}
	defer releaseStartup()

	// Take a self-ref to keep the tracker alive even when all external
	// refs are released (e.g., between CLI commands).
	// The self-ref must be taken before publishing sessionProm so callers
	// cannot drop the last external ref in the small window before the
	// tracker pins itself.
	selfRef, _, _ := t.a.sessions.AddKeyRef(t.id)
	t.setPinnedRef(selfRef.Release)
	t.sessionProm.SetResult(so, nil)
	defer t.sessionProm.SetPromise(nil)
	defer t.releasePinnedRef()
	defer t.clearLocked(so)

	// Watch account transitions until the Session stops.
	defer t.a.StopSessionTransportComposition(t.id)
	transitionWatcher := so.transitionWatcher
	transitionWatcher.SetContext(credential.Context(), false)
	defer func() {
		if exited, _ := transitionWatcher.SetRoutine(nil); exited != nil {
			<-exited
		}
	}()

	// Let the composition follow credential changes outside the lock transition.
	transportWatcher := so.transportWatcher
	transportWatcher.SetContext(ctx, false)
	defer func() {
		if exited, _ := transportWatcher.SetRoutine(nil); exited != nil {
			<-exited
		}
	}()
	defer so.closeCredential()

	// Let callers waiting on startup proceed.
	releaseStartup()

	// Presentation writes may wait for account settings replication. Direct
	// transport and lock transitions must already be available while they wait.
	if registeredObserved != nil {
		if err := t.a.UpsertSessionPresentation(ctx, sessionPeerID.String(), registeredObserved); err != nil {
			le.WithError(err).Warn("failed to mirror session presentation metadata")
		}
	}

	// Keep mounted resources alive until the tracker lifecycle ends.
	<-ctx.Done()
	return context.Canceled
}

// loadSessionPrivateKey unlocks the persisted Session key or stores a fresh auto-unlock key.
func (t *sessionTracker) loadSessionPrivateKey(
	ctx context.Context,
	objStore object.ObjectStore,
	mode session_lock.SessionLockMode,
	storageKey [32]byte,
) (crypto.PrivKey, error) {
	// Wait for the PIN unlock operation to supply its decrypted key.
	if mode == session_lock.SessionLockMode_PIN_ENCRYPTED {
		privPEM, err := t.unlockProm.Await(ctx)
		if err != nil {
			return nil, err
		}
		defer scrub.Scrub(privPEM)
		return parseSessionIdentityPem(privPEM)
	}

	// Read the auto-unlock key from the account's Session store.
	data, found, err := session_lock.ReadAutoUnlockKey(ctx, objStore, t.id)
	if err != nil {
		return nil, errors.Wrap(err, "read auto-unlock key")
	}

	// Decrypt an existing auto-unlock key and release its plaintext after parsing.
	if found {
		privPEM, err := session_lock.DecryptAutoUnlock(storageKey, data)
		if err != nil {
			return nil, errors.Wrap(err, "decrypt auto-unlock key")
		}
		defer scrub.Scrub(privPEM)
		return parseSessionIdentityPem(privPEM)
	}

	// Create the first key for this Session and serialize it for encrypted storage.
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	privPEM, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(privPEM)

	// Persist the encrypted key before publishing the Session's signer.
	encPriv, err := session_lock.EncryptAutoUnlock(storageKey, privPEM)
	if err != nil {
		return nil, err
	}
	if err := session_lock.WriteAutoUnlock(ctx, objStore, t.id, encPriv); err != nil {
		return nil, errors.Wrap(err, "write auto-unlock key")
	}
	return priv, nil
}

// parseSessionIdentityPem decodes a legacy single-block PEM or a PQ identity
// PEM and wraps any PeerKeyBundle + KEM key into a peer.BundlePrivKey.
func parseSessionIdentityPem(privPEM []byte) (crypto.PrivKey, error) {
	// Parse the signing key alongside optional PQ KEM key and bundle blocks.
	sigKey, kemKey, bundle, err := keypem.ParseIdentityPem(privPEM)
	if err != nil {
		return nil, err
	}
	if bundle != nil {
		return peer.WrapBundlePrivKey(sigKey, kemKey, bundle), nil
	}
	return sigKey, nil
}
