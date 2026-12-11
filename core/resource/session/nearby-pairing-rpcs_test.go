package resource_session

import (
	"context"
	"crypto/rand"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/sirupsen/logrus"
)

// unsupportedTestDriver always reports ErrUnsupported to verify honest
// unavailable reporting regardless of host OS.
type unsupportedTestDriver struct{}

func (unsupportedTestDriver) Available(context.Context) error { return wifiaware.ErrUnsupported }
func (unsupportedTestDriver) Start(context.Context) (net.PacketConn, error) {
	return nil, wifiaware.ErrUnsupported
}
func (unsupportedTestDriver) Publish(context.Context, wifiaware.ServiceSpec) (func(), error) {
	return nil, wifiaware.ErrUnsupported
}
func (unsupportedTestDriver) Subscribe(context.Context, string, func(wifiaware.DiscoveredPeer)) (func(), error) {
	return nil, wifiaware.ErrUnsupported
}
func (unsupportedTestDriver) OpenDataPath(context.Context, string) (net.Addr, error) {
	return nil, wifiaware.ErrUnsupported
}
func (unsupportedTestDriver) ResolveAddr(string) (net.Addr, error) {
	return nil, wifiaware.ErrUnsupported
}
func (unsupportedTestDriver) Close() error { return nil }

// nearbyTestAdapter implements provider.ProviderAccount and pairing.AccountAdapter
// in memory so SessionResource nearby pairing RPCs run without cloud relays.
type nearbyTestAdapter struct {
	provider.ProviderAccount
	accountID   string
	storagePeer peer.ID
	resultRef   *session.SessionRef
	recvKey     crypto.PrivKey
	storageKey  crypto.PrivKey
	recvTpt     *transport.SessionTransport
}

// OfferPairingAccount returns an in-memory local account offer.
func (a *nearbyTestAdapter) OfferPairingAccount(context.Context, crypto.PrivKey) (*pairing.AccountOffer, error) {
	return &pairing.AccountOffer{
		ProviderId:    "local",
		AccountId:     a.accountID,
		SettingsId:    "settings-nearby-rpc-1",
		OperationId:   "op-nearby-rpc-1",
		StoragePeerId: a.storagePeer.String(),
		DisplayName:   "Nearby RPC Account",
	}, nil
}

// PreparePairingReceiver prepares an in-memory receiver with a valid Identity.
func (a *nearbyTestAdapter) PreparePairingReceiver(
	_ context.Context,
	offer *pairing.AccountOffer,
	sourcePeer peer.ID,
	localPeer peer.ID,
) (*pairing.Receiver, error) {
	// Build a signed receiver identity and return an in-memory Receiver.
	ident, err := pairing.BuildIdentity(offer, a.resultRef, a.recvKey, a.storageKey, sourcePeer, localPeer)
	if err != nil {
		return nil, err
	}
	tpt := a.recvTpt
	return &pairing.Receiver{
		Transport: func(context.Context) (*transport.SessionTransport, error) { return tpt, nil },
		Identity:  ident,
		Receive: func(_ context.Context, sess *stream_packet.Session) error {
			var frame pairing.Frame
			return sess.RecvMsg(&frame)
		},
		Release: func() {},
	}, nil
}

// EnrollPairingReceiver sends one Complete frame to conclude enrollment.
func (a *nearbyTestAdapter) EnrollPairingReceiver(
	_ context.Context,
	sess *stream_packet.Session,
	_ *pairing.Enrollment,
	_ crypto.PrivKey,
	_ peer.ID,
	_ peer.ID,
) error {
	return sess.SendMsg(&pairing.Frame{Body: &pairing.Frame_Complete{Complete: true}})
}

// nearbyTestProvider serves nearbyTestAdapter through AccessProviderAccount.
type nearbyTestProvider struct {
	provider.Provider
	account *nearbyTestAdapter
}

// AccessProviderAccount returns the in-memory nearbyTestAdapter.
func (p *nearbyTestProvider) AccessProviderAccount(context.Context, string, func()) (provider.ProviderAccount, func(), error) {
	return p.account, func() {}, nil
}

// nearbyTestSession satisfies session.Session and pairing.Session for RPC tests.
type nearbyTestSession struct {
	testSyncStatusSession
	key    crypto.PrivKey
	peerID peer.ID
	engine *pairing.Engine
}

func (s *nearbyTestSession) GetPrivKey() crypto.PrivKey                 { return s.key }
func (s *nearbyTestSession) GetPeerId() peer.ID                         { return s.peerID }
func (s *nearbyTestSession) GetPairingEngine() (*pairing.Engine, error) { return s.engine, nil }
func (s *nearbyTestSession) GetPairingTransport(context.Context, pairing.Relay) (*transport.SessionTransport, error) {
	return nil, nil
}

// _ is a type assertion.
var _ pairing.Session = (*nearbyTestSession)(nil)

// TestGetSessionInfoNearbyTransportCapability verifies GetSessionInfo reports
// honest unavailable state on unsupported drivers and available state when a
// simulated Wi-Fi Aware driver is attached.
func TestGetSessionInfoNearbyTransportCapability(t *testing.T) {
	// Create a SessionResource backed by a minimal unlocked Session.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	// Mount the SessionResource over the minimal unlocked Session.
	sess := &nearbyTestSession{key: key, peerID: peerID}
	res := NewSessionResource(le, b, sess)
	defer res.Close()

	// Verify an unsupported driver reports Available=false with honest reason and message.
	res.SetWiFiAwareDriver(unsupportedTestDriver{})
	info, err := res.GetSessionInfo(ctx, &s4wave_session.GetSessionInfoRequest{})
	if err != nil {
		t.Fatalf("GetSessionInfo failed: %v", err)
	}
	cap := info.GetNearbyTransport()
	if cap == nil {
		t.Fatal("GetSessionInfo returned nil NearbyTransport")
	}
	if cap.GetAvailable() {
		t.Fatal("NearbyTransport.Available = true for unsupported driver, want false")
	}
	if cap.GetUnavailableReason() == s4wave_session.NearbyTransportUnavailableReason_NEARBY_TRANSPORT_UNAVAILABLE_REASON_UNKNOWN {
		t.Fatal("NearbyTransport.UnavailableReason = UNKNOWN, want specific platform reason")
	}
	if cap.GetUnavailableMessage() == "" {
		t.Fatal("NearbyTransport.UnavailableMessage is empty, want honest explanation")
	}

	// Verify a simulated Wi-Fi Aware driver attached to SessionTransport reports Available=true.
	res.SetWiFiAwareDriver(nil)
	radio := wifiaware.NewSimRadio()
	simDrv := radio.NewDriver("sim-cap")
	t.Cleanup(func() { _ = simDrv.Close() })
	st, err := transport.NewSessionTransport(le, b, key, "", "", transport.WithWiFiAwareDriver(simDrv))
	if err != nil {
		t.Fatal(err)
	}
	// Execute SessionTransport and wait for it to publish on the bus.
	stCtx, stopST := context.WithCancel(ctx)
	stDone := make(chan error, 1)
	go func() { stDone <- st.Execute(stCtx) }()
	t.Cleanup(func() { stopST(); <-stDone })
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	info, err = res.GetSessionInfo(ctx, &s4wave_session.GetSessionInfoRequest{})
	if err != nil {
		t.Fatalf("GetSessionInfo with simulated driver failed: %v", err)
	}
	if !info.GetNearbyTransport().GetAvailable() {
		t.Fatalf("NearbyTransport.Available = false with SimDriver, want true (reason=%v msg=%q)",
			info.GetNearbyTransport().GetUnavailableReason(),
			info.GetNearbyTransport().GetUnavailableMessage())
	}
	if info.GetNearbyTransport().GetUnavailableMessage() != "" {
		t.Fatalf("NearbyTransport.UnavailableMessage = %q, want empty", info.GetNearbyTransport().GetUnavailableMessage())
	}
}

// TestStartNearbyPairingRejectsUnavailableAndBounds verifies StartNearbyPairing
// fails fast when locked, when timeout exceeds 10 minutes, or when Wi-Fi Aware
// is unavailable, leaving WatchPairingStatus at IDLE.
func TestStartNearbyPairingRejectsUnavailableAndBounds(t *testing.T) {
	// Set up a SessionResource with an unsupported driver and pairing engine.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	// Attach the pairing engine and unsupported Wi-Fi Aware driver to SessionResource.
	engine, err := pairing.NewEngine(ctx, le, b, &nearbyTestSession{key: key, peerID: peerID}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sess := &nearbyTestSession{key: key, peerID: peerID, engine: engine}
	res := NewSessionResource(le, b, sess)
	defer res.Close()
	res.SetWiFiAwareDriver(unsupportedTestDriver{})

	// Reject requests whose timeout exceeds the 10-minute beacon cap.
	if _, err := res.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering:       true,
		TimeoutSeconds: 601,
	}); err == nil {
		t.Fatal("StartNearbyPairing accepted timeout_seconds=601, want error")
	}

	// Reject requests when Wi-Fi Aware is unavailable and keep engine IDLE.
	if _, err := res.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering: true,
	}); err == nil {
		t.Fatal("StartNearbyPairing succeeded on unsupported driver, want error")
	}
	if snap, _ := engine.Snapshot(); snap.Status != pairing.StatusIdle {
		t.Fatalf("engine status = %v, want StatusIdle", snap.Status)
	}

	// Reject requests when the Session is locked.
	sess.key = nil
	if _, err := res.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering: true,
	}); err == nil {
		t.Fatal("StartNearbyPairing succeeded while locked, want error")
	}
}

// TestStartAndCancelNearbyPairingWithSimDriver exercises StartNearbyPairing,
// CancelNearbyPairing, and full two-peer SAS approval over SimRadio via
// SessionResource RPCs and WatchPairingStatus.
func TestStartAndCancelNearbyPairingWithSimDriver(t *testing.T) {
	// Create two simulated NAN drivers on one radio fabric and peer keys.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	radio := wifiaware.NewSimRadio()
	drvOffer := radio.NewDriver("rpc-offer")
	drvJoin := radio.NewDriver("rpc-join")
	t.Cleanup(func() {
		_ = drvOffer.Close()
		_ = drvJoin.Close()
	})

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

	// Build buses and a minimal receiving transport for enrollment adoption.
	bOffer, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	bJoin, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	// Start offerer and joiner SessionTransports for post-SAS direct-link adoption.
	offerTpt, err := transport.NewSessionTransport(le, bOffer, offerKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	recvTpt, err := transport.NewSessionTransport(le, bJoin, joinKey, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []*transport.SessionTransport{offerTpt, recvTpt} {
		go func() { _ = st.Execute(ctx) }()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &nearbyTestAdapter{
		accountID:   "acct-nearby-rpc-1",
		storagePeer: storagePeer,
		resultRef: &session.SessionRef{
			ProviderResourceRef: &provider.ProviderResourceRef{
				ProviderId:        "local",
				ProviderAccountId: "acct-nearby-rpc-1",
				Id:                "sess-nearby-rpc-1",
			},
		},
		recvKey:    joinKey,
		storageKey: storageKey,
		recvTpt:    recvTpt,
	}
	prov := &nearbyTestProvider{account: adapter}
	for _, b := range []bus.Bus{bOffer, bJoin} {
		rel, err := b.AddHandler(directive.NewFuncHandler(func(_ context.Context, inst directive.Instance) ([]directive.Resolver, error) {
			if _, ok := inst.GetDirective().(provider.LookupProvider); ok {
				return directive.R(directive.NewValueResolver([]provider.Provider{prov}), nil)
			}
			return nil, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rel)
	}

	// Wire both SessionResources with pairing engines and simulated Wi-Fi Aware drivers.
	offerSess := &nearbyTestSession{testSyncStatusSession: testSyncStatusSession{acc: adapter}, key: offerKey, peerID: offerPeer}
	offerSess.engine, err = pairing.NewEngine(ctx, le, bOffer, offerSess, adapter, func(context.Context, pairing.Relay) (*transport.SessionTransport, error) {
		return offerTpt, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	joinSess := &nearbyTestSession{key: joinKey, peerID: joinPeer}
	joinSess.engine, err = pairing.NewEngine(ctx, le, bJoin, joinSess, adapter, func(context.Context, pairing.Relay) (*transport.SessionTransport, error) {
		return recvTpt, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	resOffer := NewSessionResource(le, bOffer, offerSess)
	resJoin := NewSessionResource(le, bJoin, joinSess)
	defer resOffer.Close()
	defer resJoin.Close()
	resOffer.SetWiFiAwareDriver(drvOffer)
	resJoin.SetWiFiAwareDriver(drvJoin)

	// Start nearby pairing on offerer, verify WAITING_FOR_PEER, then cancel back to IDLE.
	if _, err := resOffer.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering:       true,
		TimeoutSeconds: 30,
	}); err != nil {
		t.Fatalf("StartNearbyPairing (cancel check): %v", err)
	}
	if snap, _ := offerSess.engine.Snapshot(); snap.Status != pairing.StatusWaitingForPeer {
		t.Fatalf("status after StartNearbyPairing = %v, want StatusWaitingForPeer", snap.Status)
	}
	if _, err := resOffer.CancelNearbyPairing(ctx, &s4wave_session.CancelNearbyPairingRequest{}); err != nil {
		t.Fatalf("CancelNearbyPairing: %v", err)
	}
	if snap, _ := offerSess.engine.Snapshot(); snap.Status != pairing.StatusIdle {
		t.Fatalf("status after CancelNearbyPairing = %v, want StatusIdle", snap.Status)
	}
	if _, err := resOffer.CancelNearbyPairing(ctx, &s4wave_session.CancelNearbyPairingRequest{}); err != nil {
		t.Fatalf("idempotent CancelNearbyPairing: %v", err)
	}

	// Start both offerer and joiner via RPC and watch until both reach VERIFYING_EMOJI.
	if _, err := resOffer.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering:            true,
		OfferCurrentAccount: true,
		Label:               "Host A",
		TimeoutSeconds:      30,
	}); err != nil {
		t.Fatalf("StartNearbyPairing offer: %v", err)
	}
	if _, err := resJoin.StartNearbyPairing(ctx, &s4wave_session.StartNearbyPairingRequest{
		Offering:       false,
		Label:          "Device B",
		TimeoutSeconds: 30,
	}); err != nil {
		t.Fatalf("StartNearbyPairing join: %v", err)
	}
	offerSnap := waitPairingStatus(ctx, t, offerSess.engine, pairing.StatusVerifyingEmoji)
	joinSnap := waitPairingStatus(ctx, t, joinSess.engine, pairing.StatusVerifyingEmoji)
	if len(offerSnap.Emoji) != 6 || !slices.Equal(offerSnap.Emoji, joinSnap.Emoji) {
		t.Fatalf("SAS emoji mismatch: offer=%v join=%v", offerSnap.Emoji, joinSnap.Emoji)
	}

	// Confirm SAS on both SessionResources and wait for BOTH_CONFIRMED.
	if _, err := resOffer.ConfirmSASMatch(ctx, &s4wave_session.ConfirmSASMatchRequest{Confirmed: true}); err != nil {
		t.Fatalf("offer ConfirmSASMatch: %v", err)
	}
	if _, err := resJoin.ConfirmSASMatch(ctx, &s4wave_session.ConfirmSASMatchRequest{Confirmed: true}); err != nil {
		t.Fatalf("join ConfirmSASMatch: %v", err)
	}
	waitPairingStatus(ctx, t, offerSess.engine, pairing.StatusBothConfirmed)
	waitPairingStatus(ctx, t, joinSess.engine, pairing.StatusBothConfirmed)
}

// waitPairingStatus waits until engine publishes want or fails the test on failure/timeout.
func waitPairingStatus(ctx context.Context, t *testing.T, engine *pairing.Engine, want pairing.Status) pairing.Snapshot {
	// Subscribe to engine snapshots until want is observed.
	t.Helper()
	var matched pairing.Snapshot
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	err := engine.Watch(watchCtx, func(s pairing.Snapshot) error {
		if s.Status == want {
			matched = s
			stop()
			return nil
		}
		if s.Status == pairing.StatusFailed || s.Status == pairing.StatusConnectionTimeout {
			t.Fatalf("pairing engine failed before %v: status=%v err=%q", want, s.Status, s.ErrMsg)
		}
		return nil
	})
	if err != nil && watchCtx.Err() == nil {
		t.Fatalf("watch pairing status: %v", err)
	}
	if matched.Status != want {
		t.Fatalf("timed out waiting for pairing status %v", want)
	}
	return matched
}
