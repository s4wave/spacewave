package provider_local

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/scrub"
	"github.com/s4wave/spacewave/core/provider"
	core_session "github.com/s4wave/spacewave/core/session"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/core/transport"
	transport_slot "github.com/s4wave/spacewave/core/transport/slot"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
	"github.com/zeebo/blake3"
	"golang.org/x/crypto/scrypt"
)

type observedDoneContext struct {
	context.Context
	observed chan struct{}
	once     sync.Once
}

func (c *observedDoneContext) Done() <-chan struct{} {
	c.once.Do(func() {
		close(c.observed)
	})
	return c.Context.Done()
}

type sessionTransportFollowHook struct {
	observed chan struct{}
	once     sync.Once
}

type sessionMetadataControllerStub struct {
	core_session.SessionController
	listErr error
	updated *core_session.SessionMetadata
}

func (s *sessionMetadataControllerStub) ListSessions(context.Context) ([]*core_session.SessionListEntry, error) {
	return nil, s.listErr
}

func (s *sessionMetadataControllerStub) UpdateSessionMetadata(
	_ context.Context,
	_ *core_session.SessionRef,
	metadata *core_session.SessionMetadata,
) error {
	s.updated = metadata
	return nil
}

func (h *sessionTransportFollowHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

func (h *sessionTransportFollowHook) Fire(entry *logrus.Entry) error {
	if entry.Message == "following the running session transport" {
		h.once.Do(func() {
			close(h.observed)
		})
	}
	return nil
}

func TestSessionLockModeMetadataPreservesAttachmentIdentity(t *testing.T) {
	ref := &core_session.SessionRef{ProviderResourceRef: &provider.ProviderResourceRef{
		Id:                "session",
		ProviderId:        "local",
		ProviderAccountId: "account",
	}}

	t.Run("lookup failure", func(t *testing.T) {
		lookupErr := errors.New("metadata unavailable")
		ctrl := &sessionMetadataControllerStub{listErr: lookupErr}
		err := updateSessionLockModeMetadata(
			t.Context(),
			ctrl,
			ref,
			core_session.SessionLockMode_SESSION_LOCK_MODE_PIN_ENCRYPTED,
		)
		if !errors.Is(err, lookupErr) {
			t.Fatalf("update error = %v, want %v", err, lookupErr)
		}
		if ctrl.updated != nil {
			t.Fatal("metadata update replaced identity after a failed lookup")
		}
	})

	t.Run("missing metadata", func(t *testing.T) {
		ctrl := &sessionMetadataControllerStub{}
		err := updateSessionLockModeMetadata(
			t.Context(),
			ctrl,
			ref,
			core_session.SessionLockMode_SESSION_LOCK_MODE_PIN_ENCRYPTED,
		)
		if err != nil {
			t.Fatal(err)
		}
		if ctrl.updated == nil {
			t.Fatal("metadata was not updated")
		}
		if ctrl.updated.GetProviderId() != "local" || ctrl.updated.GetProviderAccountId() != "account" {
			t.Fatalf("updated identity = %s/%s, want local/account", ctrl.updated.GetProviderId(), ctrl.updated.GetProviderAccountId())
		}
	})
}

func TestMountedPINUnlockRestoresLocalSessionStateLowCost(t *testing.T) {
	ctx := t.Context()
	_, sessRef, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()

	pin := []byte("2468")
	configureLowCostPINLock(ctx, t, sess, pin)
	if err := sess.LockSession(ctx); err != nil {
		t.Fatalf("lock session: %v", err)
	}
	if sess.GetPrivKey() != nil {
		t.Fatal("expected locked session private key to be cleared")
	}

	if err := sess.UnlockSession(ctx, []byte("wrong")); err == nil {
		t.Fatal("expected wrong PIN to fail mounted unlock")
	}
	if sess.GetPrivKey() != nil {
		t.Fatal("wrong PIN restored the session private key")
	}

	if err := sess.UnlockSession(ctx, pin); err != nil {
		t.Fatalf("unlock mounted session: %v", err)
	}
	if sess.GetPrivKey() == nil {
		t.Fatal("expected mounted unlock to restore the session private key")
	}

	mounted, mountedRelease, err := acc.MountSession(ctx, sessRef, nil)
	if err != nil {
		t.Fatalf("mount session after mounted unlock: %v", err)
	}
	defer mountedRelease()
	if mounted.GetPrivKey() == nil {
		t.Fatal("expected future mount to receive unlocked session")
	}
}

func TestEnsureSessionTransportPostUnlockStartDoesNotSupersedeExplicitCallers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	acc, sessionKey, release := newPairingTransportAccount(ctx, t)
	defer release()

	gate := newStartupGate()
	acc.t.p.localNetwork = gate.option()
	defer gate.release()

	firstDone := make(chan error, 1)
	go func() {
		_, err := acc.ensureSessionTransport(ctx, ctx, sessionKey, signalingEndpoint{url: unreachableSignalingURL}, transport_slot.PolicyMatch)
		firstDone <- err
	}()
	select {
	case <-gate.started:
	case <-ctx.Done():
		t.Fatalf("first explicit transport did not begin startup: %v", ctx.Err())
	}

	backgroundObserved := make(chan struct{})
	backgroundCtx := &observedDoneContext{Context: ctx, observed: backgroundObserved}
	backgroundDone := make(chan error, 1)
	go func() {
		_, err := acc.ensureSessionTransport(backgroundCtx, backgroundCtx, sessionKey, signalingEndpoint{}, transport_slot.PolicyFollow)
		backgroundDone <- err
	}()
	select {
	case <-backgroundObserved:
	case <-ctx.Done():
		t.Fatalf("post-unlock transport did not reach its readiness wait: %v", ctx.Err())
	}

	secondObserved := make(chan struct{})
	secondCtx := &observedDoneContext{Context: ctx, observed: secondObserved}
	secondDone := make(chan error, 1)
	go func() {
		_, err := acc.ensureSessionTransport(secondCtx, secondCtx, sessionKey, signalingEndpoint{url: unreachableSignalingURL}, transport_slot.PolicyMatch)
		secondDone <- err
	}()
	select {
	case <-secondObserved:
	case <-ctx.Done():
		t.Fatalf("second explicit transport did not reach its readiness wait: %v", ctx.Err())
	}
	gate.release()

	for name, done := range map[string]<-chan error{
		"first explicit":  firstDone,
		"post-unlock":     backgroundDone,
		"second explicit": secondDone,
	} {
		select {
		case err := <-done:
			if errors.Is(err, transport_slot.ErrSuperseded) {
				t.Fatalf("%s transport was superseded: %v", name, err)
			}
			if err != nil {
				t.Fatalf("%s transport failed: %v", name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s transport did not finish: %v", name, ctx.Err())
		}
	}
}

func TestUnlockSessionDoesNotSupersedeExplicitSessionTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()

	pin := []byte("2468")
	sessionKey := sess.GetPrivKey()
	configureLowCostPINLock(ctx, t, sess, pin)
	if err := sess.LockSession(ctx); err != nil {
		t.Fatalf("lock session: %v", err)
	}
	acc.StopSessionTransport()

	gate := newStartupGate()
	acc.t.p.localNetwork = gate.option()
	defer gate.release()

	firstDone := make(chan error, 1)
	go func() {
		_, err := acc.ensureSessionTransport(ctx, ctx, sessionKey, signalingEndpoint{url: unreachableSignalingURL}, transport_slot.PolicyMatch)
		firstDone <- err
	}()
	select {
	case <-gate.started:
	case <-ctx.Done():
		t.Fatalf("explicit transport did not begin startup: %v", ctx.Err())
	}

	followObserved := make(chan struct{})
	acc.le.Logger.AddHook(&sessionTransportFollowHook{observed: followObserved})
	unlockDone := make(chan error, 1)
	go func() {
		unlockDone <- sess.UnlockSession(ctx, pin)
	}()

	firstPending := true
	select {
	case <-followObserved:
	case err := <-firstDone:
		firstPending = false
		gate.release()
		if errors.Is(err, transport_slot.ErrSuperseded) {
			t.Fatalf("explicit transport was superseded by unlock startup: %v", err)
		}
		if err != nil {
			t.Fatalf("explicit transport failed before unlock followed it: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("unlock startup did not select a transport policy: %v", ctx.Err())
	}
	gate.release()

	if firstPending {
		select {
		case err := <-firstDone:
			if errors.Is(err, transport_slot.ErrSuperseded) {
				t.Fatalf("explicit transport was superseded by unlock startup: %v", err)
			}
			if err != nil {
				t.Fatalf("explicit transport failed: %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("explicit transport did not finish: %v", ctx.Err())
		}
	}
	select {
	case err := <-unlockDone:
		if err != nil {
			t.Fatalf("unlock session: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("unlock session did not finish: %v", ctx.Err())
	}
}

// unreachableSignalingURL refuses connections. Tests use it to give a
// transport a distinct signaling configuration. Signaling retries in the
// background without affecting readiness.
const unreachableSignalingURL = "http://127.0.0.1:1"

// startupGate holds the first session transport that starts through it in
// startup until release. Later transports start without waiting.
type startupGate struct {
	started     chan struct{}
	canceled    chan struct{}
	releaseCh   chan struct{}
	first       atomic.Bool
	releaseOnce sync.Once
}

func newStartupGate() *startupGate {
	return &startupGate{
		started:   make(chan struct{}),
		canceled:  make(chan struct{}, 1),
		releaseCh: make(chan struct{}),
	}
}

// option returns the local transport option that waits on the gate.
func (g *startupGate) option() transport.SessionTransportOption {
	return transport.WithLocalTransport(func(ctx context.Context, _ *logrus.Entry, _ bus.Bus, _ peer.ID) (*transport_controller.Controller, func(), error) {
		if g.first.Swap(true) {
			return nil, func() {}, nil
		}
		close(g.started)
		select {
		case <-g.releaseCh:
			return nil, func() {}, nil
		case <-ctx.Done():
			g.canceled <- struct{}{}
			return nil, nil, ctx.Err()
		}
	})
}

// release lets the held startup continue.
func (g *startupGate) release() {
	g.releaseOnce.Do(func() {
		close(g.releaseCh)
	})
}

func configureLowCostPINLock(ctx context.Context, t *testing.T, sess *Session, pin []byte) {
	t.Helper()

	privPEM, err := keypem.MarshalPrivKeyPem(sess.sessionPriv)
	if err != nil {
		t.Fatal(err)
	}
	defer scrub.Scrub(privPEM)

	encPriv, encSymKey, config, err := createLowCostPINLock(privPEM, pin)
	if err != nil {
		t.Fatal(err)
	}
	if err := session_lock.WritePINLock(ctx, sess.objStore, sess.tkr.id, encPriv, encSymKey, config); err != nil {
		t.Fatal(err)
	}

	sess.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		sess.lockMode = session_lock.SessionLockMode_PIN_ENCRYPTED
		broadcast()
	})
	sess.updateSessionMetadata(ctx, core_session.SessionLockMode_SESSION_LOCK_MODE_PIN_ENCRYPTED)
}

// createLowCostPINLock seals a session key like session_lock.CreatePINLock
// with the minimum scrypt cost so tests unlock it quickly.
func createLowCostPINLock(privPEM, pin []byte) (encPriv, encSymKey []byte, config *session_lock.LockConfig, err error) {
	// Generate the symmetric key that seals the session key.
	var symKey [32]byte
	if _, err := rand.Read(symKey[:]); err != nil {
		return nil, nil, nil, err
	}
	defer scrub.Scrub(symKey[:])

	// Seal the session key with the symmetric key.
	symMethod, err := blockenc.NewAES256GCM(symKey[:])
	if err != nil {
		return nil, nil, nil, err
	}
	encPriv, err = symMethod.Encrypt(blockenc.DefaultAllocFn(), privPEM)
	if err != nil {
		return nil, nil, nil, err
	}

	// Derive the PIN key at the minimum scrypt cost.
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, nil, nil, err
	}
	config = &session_lock.LockConfig{ScryptN: 1, Salt: salt}
	pinKey, err := deriveLowCostPINKey(config, pin)
	if err != nil {
		return nil, nil, nil, err
	}
	defer scrub.Scrub(pinKey)

	// Seal the symmetric key with the PIN key.
	pinMethod, err := blockenc.NewAES256GCM(pinKey)
	if err != nil {
		return nil, nil, nil, err
	}
	encSymKey, err = pinMethod.Encrypt(blockenc.DefaultAllocFn(), symKey[:])
	if err != nil {
		return nil, nil, nil, err
	}

	return encPriv, encSymKey, config, nil
}

func deriveLowCostPINKey(config *session_lock.LockConfig, pin []byte) ([]byte, error) {
	var passKey [32]byte
	blake3.DeriveKey("aperture/alpha 2026-03-16 session-lock pin-kdf v2", pin, passKey[:])
	return scrypt.Key(passKey[:], config.Salt, 1<<config.ScryptN, 8, 1, 32)
}

func setupProviderAndSessionInternal(ctx context.Context, t *testing.T, configure ...func(*Provider)) (
	*testbed.Testbed,
	*core_session.SessionRef,
	*ProviderAccount,
	*Session,
	func(),
) {
	t.Helper()
	return setupProviderAndSessionOn(ctx, t, nil, configure...)
}

// setupProviderAndSessionOn is setupProviderAndSessionInternal on a testbed
// built with tbOpts.
func setupProviderAndSessionOn(ctx context.Context, t *testing.T, tbOpts []testbed.Option, configure ...func(*Provider)) (
	*testbed.Testbed,
	*core_session.SessionRef,
	*ProviderAccount,
	*Session,
	func(),
) {
	// Start the testbed.
	t.Helper()
	tb, err := testbed.Default(ctx, tbOpts...)
	if err != nil {
		t.Fatal(err)
	}

	// Create the provider controller.
	providerID := "local"
	peerID := tb.Volume.GetPeerID()
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&Config{
		ProviderId: providerID,
		PeerId:     peerID.String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}

	// Look up the provider.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}

	// Configure the provider and create a local account and Session.
	localProv := prov.(*Provider)
	for _, apply := range configure {
		apply(localProv)
	}
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}

	// Access the account.
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	acc := accIface.(*ProviderAccount)

	// Mount the Session.
	sess, sessRelease, err := acc.MountSession(ctx, sessRef, nil)
	if err != nil {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	localSess := sess.(*Session)

	// Release everything in reverse order.
	release := func() {
		sessRelease()
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
	}
	return tb, sessRef, acc, localSess, release
}
