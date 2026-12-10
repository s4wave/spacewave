package pairing

import (
	"context"
	"crypto/rand"
	"slices"
	"testing"
	"time"

	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// stubNearbyAdapter implements ProviderAccount and AccountAdapter in memory for
// direct nearby Wi-Fi Aware pairing tests without any cloud relay.
type stubNearbyAdapter struct {
	provider.ProviderAccount
	accountID   string
	storagePeer peer.ID
	resultRef   *session.SessionRef
	recvKey     crypto.PrivKey
	storageKey  crypto.PrivKey
	recvTpt     *transport.SessionTransport
}

// OfferPairingAccount returns a minimal local account offer.
func (a *stubNearbyAdapter) OfferPairingAccount(context.Context, crypto.PrivKey) (*AccountOffer, error) {
	return &AccountOffer{
		ProviderId:    "local",
		AccountId:     a.accountID,
		SettingsId:    "settings-nearby-1",
		OperationId:   "op-nearby-1",
		StoragePeerId: a.storagePeer.String(),
		DisplayName:   "Nearby Test Account",
	}, nil
}

// PreparePairingReceiver prepares an in-memory receiver with a valid signed Identity.
func (a *stubNearbyAdapter) PreparePairingReceiver(
	_ context.Context,
	offer *AccountOffer,
	sourcePeer peer.ID,
	localPeer peer.ID,
) (*Receiver, error) {
	ident, err := BuildIdentity(offer, a.resultRef, a.recvKey, a.storageKey, sourcePeer, localPeer)
	if err != nil {
		return nil, err
	}
	tpt := a.recvTpt
	return &Receiver{
		Transport: func(context.Context) (*transport.SessionTransport, error) {
			return tpt, nil
		},
		Identity: ident,
		Receive: func(_ context.Context, sess *stream_packet.Session) error {
			var frame Frame
			return sess.RecvMsg(&frame)
		},
		Release: func() {},
	}, nil
}

// EnrollPairingReceiver sends one Complete frame to conclude enrollment.
func (a *stubNearbyAdapter) EnrollPairingReceiver(
	_ context.Context,
	sess *stream_packet.Session,
	_ *Enrollment,
	_ crypto.PrivKey,
	_ peer.ID,
	_ peer.ID,
) error {
	return sess.SendMsg(&Frame{Body: &Frame_Complete{Complete: true}})
}

// stubNearbyProvider serves stubNearbyAdapter through AccessProviderAccount.
type stubNearbyProvider struct {
	provider.Provider
	account *stubNearbyAdapter
}

// AccessProviderAccount returns the in-memory stubNearbyAdapter account.
func (p *stubNearbyProvider) AccessProviderAccount(context.Context, string, func()) (provider.ProviderAccount, func(), error) {
	return p.account, func() {}, nil
}

// stubNearbySession satisfies session.Session minimally for Engine.StartNearby.
type stubNearbySession struct {
	session.Session
	key    crypto.PrivKey
	peerID peer.ID
}

// GetPrivKey returns the test session's Ed25519 private key.
func (s *stubNearbySession) GetPrivKey() crypto.PrivKey { return s.key }

// GetPeerId returns the test session's peer ID.
func (s *stubNearbySession) GetPeerId() peer.ID { return s.peerID }

// TestEngineStartNearbyDirectPairing verifies that two pairing.Engines discover
// each other via explicit Wi-Fi Aware pairing beacons on SimRadio, hand off
// their PathLocal link into Engine.StartDirect without any cloud relay, derive
// matching six-emoji SAS, complete enrollment, and adopt the PathLocal link.
func TestEngineStartNearbyDirectPairing(t *testing.T) {
	// Build two simulated NAN drivers and keys for offerer, joiner, and storage.
	radio := wifiaware.NewSimRadio()
	drvOffer := radio.NewDriver("offer-dev")
	drvJoin := radio.NewDriver("join-dev")
	t.Cleanup(func() {
		_ = drvOffer.Close()
		_ = drvJoin.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	offerKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	offerPeer, err := peer.IDFromPrivateKey(offerKey)
	if err != nil {
		t.Fatal(err)
	}
	joinKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	joinPeer, err := peer.IDFromPrivateKey(joinKey)
	if err != nil {
		t.Fatal(err)
	}
	storageKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	storagePeer, err := peer.IDFromPrivateKey(storageKey)
	if err != nil {
		t.Fatal(err)
	}

	// Start relay-free SessionTransports (empty signalingURL) for both peers.
	rootBus, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rootBus.Close() })
	allowAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	offerTpt, err := transport.NewSessionTransport(le, rootBus, offerKey, "", "", allowAll)
	if err != nil {
		t.Fatal(err)
	}
	joinTpt, err := transport.NewSessionTransport(le, rootBus, joinKey, "", "", allowAll)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []*transport.SessionTransport{offerTpt, joinTpt} {
		go func() { _ = st.Execute(ctx) }()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Register the in-memory local provider on rootBus for PreparePairingReceiver.
	enrolledRef := &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			ProviderId:        "local",
			ProviderAccountId: "acct-nearby-1",
			Id:                "sess-nearby-joined",
		},
	}
	joinAdapter := &stubNearbyAdapter{
		accountID:   "acct-nearby-1",
		storagePeer: storagePeer,
		resultRef:   enrolledRef,
		recvKey:     joinKey,
		storageKey:  storageKey,
		recvTpt:     joinTpt,
	}
	relProvider, err := rootBus.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(provider.LookupProvider)
		if !ok || dir.LookupProviderID() != "local" {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]provider.Provider{&stubNearbyProvider{account: joinAdapter}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relProvider)

	// Construct both Engines asserting that no cloud relay URL is ever requested.
	offerEngine, err := NewEngine(
		ctx, le, rootBus,
		&stubNearbySession{key: offerKey, peerID: offerPeer},
		&stubNearbyAdapter{accountID: "acct-nearby-1", storagePeer: storagePeer},
		func(_ context.Context, relay Relay) (*transport.SessionTransport, error) {
			if relay.URL != "" {
				t.Fatalf("nearby Wi-Fi Aware pairing unexpectedly requested cloud relay %q", relay.URL)
			}
			return offerTpt, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	joinEngine, err := NewEngine(
		ctx, le, rootBus,
		&stubNearbySession{key: joinKey, peerID: joinPeer},
		joinAdapter,
		func(_ context.Context, relay Relay) (*transport.SessionTransport, error) {
			if relay.URL != "" {
				t.Fatalf("nearby Wi-Fi Aware pairing unexpectedly requested cloud relay %q", relay.URL)
			}
			return joinTpt, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Start explicit nearby pairing beacons concurrently on both engines.
	type startRes struct {
		pl  *wifiaware.PairingLink
		err error
	}
	offerCh := make(chan startRes, 1)
	joinCh := make(chan startRes, 1)
	go func() {
		pl, startErr := offerEngine.StartNearby(ctx, drvOffer, true, true, 5*time.Second)
		offerCh <- startRes{pl: pl, err: startErr}
	}()
	go func() {
		pl, startErr := joinEngine.StartNearby(ctx, drvJoin, false, false, 5*time.Second)
		joinCh <- startRes{pl: pl, err: startErr}
	}()

	// Verify both engines established PathLocal links and entered StartDirect.
	oRes := <-offerCh
	if oRes.err != nil {
		t.Fatalf("offerEngine.StartNearby failed: %v", oRes.err)
	}
	defer oRes.pl.Release()
	jRes := <-joinCh
	if jRes.err != nil {
		t.Fatalf("joinEngine.StartNearby failed: %v", jRes.err)
	}
	defer jRes.pl.Release()
	if link.GetPath(oRes.pl.Link) != link.PathLocal || link.GetPath(jRes.pl.Link) != link.PathLocal {
		t.Fatalf("nearby pairing link paths = (%v, %v), want PathLocal", link.GetPath(oRes.pl.Link), link.GetPath(jRes.pl.Link))
	}

	// Wait for both engines to derive matching six-emoji SAS, then approve both.
	offerEmoji := waitForSAS(ctx, t, offerEngine)
	joinEmoji := waitForSAS(ctx, t, joinEngine)
	if len(offerEmoji) != 6 || !slices.Equal(offerEmoji, joinEmoji) {
		t.Fatalf("SAS mismatch: offer=%v join=%v", offerEmoji, joinEmoji)
	}
	offerEngine.ConfirmSAS(true)
	joinEngine.ConfirmSAS(true)

	// Confirm both sides reach StatusBothConfirmed and the joiner receives its SessionRef.
	waitForStatus(ctx, t, offerEngine, StatusBothConfirmed)
	waitForStatus(ctx, t, joinEngine, StatusBothConfirmed)
	gotRef, err := joinEngine.Result(offerPeer)
	if err != nil {
		t.Fatalf("joinEngine.Result failed: %v", err)
	}
	if !gotRef.EqualVT(enrolledRef) {
		t.Fatalf("joinEngine.Result = %v, want %v", gotRef, enrolledRef)
	}
}

// waitForSAS waits until engine reaches StatusVerifyingEmoji and returns its SAS.
func waitForSAS(ctx context.Context, t *testing.T, engine *Engine) []string {
	t.Helper()
	for {
		snap, wait := engine.Snapshot()
		if snap.Status == StatusVerifyingEmoji {
			return snap.Emoji
		}
		if snap.Status == StatusFailed || snap.Status == StatusPairingRejected {
			t.Fatalf("pairing engine failed before SAS: %+v", snap)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for SAS (last status=%v): %v", snap.Status, ctx.Err())
		case <-wait:
		}
	}
}

// waitForStatus waits until engine publishes wantStatus.
func waitForStatus(ctx context.Context, t *testing.T, engine *Engine, wantStatus Status) {
	t.Helper()
	for {
		snap, wait := engine.Snapshot()
		if snap.Status == wantStatus {
			return
		}
		if snap.Status == StatusFailed || snap.Status == StatusPairingRejected {
			t.Fatalf("pairing engine failed waiting for %v: %+v", wantStatus, snap)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for status %v (last=%v): %v", wantStatus, snap.Status, ctx.Err())
		case <-wait:
		}
	}
}
