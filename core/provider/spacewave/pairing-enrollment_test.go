//go:build !goscript

package provider_spacewave

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// TestReservePairingSessionKeepsPQIdentity reuses a stored Session whose key
// carries a post-quantum bundle, and requires the key to keep the peer ID the
// account registered. The signing key alone proves another peer.
func TestReservePairingSessionKeepsPQIdentity(t *testing.T) {
	// Build an account on a real volume.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	le := logrus.New().WithField("test", t.Name())
	prov := NewProvider(le, tb.Bus, &Config{Endpoint: "http://cloud.test"}, NewProviderInfo("spacewave"), nil, nil)
	acc := &ProviderAccount{le: le, p: prov, accountID: "test-account", vol: tb.Volume}

	// Store a Session under a post-quantum identity.
	sigKey, kemKey, bundle, wantPeer, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	entry := &session.SessionListEntry{
		SessionIndex: 1,
		SessionRef: &session.SessionRef{ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "existing",
			ProviderId:        "spacewave",
			ProviderAccountId: "test-account",
		}},
	}
	if err := prov.seedHandoffSession(ctx, acc, entry.GetSessionRef(), peer.WrapBundlePrivKey(sigKey, kemKey, bundle)); err != nil {
		t.Fatal(err)
	}

	// Accept an offer that still lists that Session.
	storagePeer, err := tb.Volume.GetPeer(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	storageKey, err := storagePeer.GetPrivKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	offer := &pairing.AccountOffer{AccountId: "test-account", ActiveSessionPeerIds: []string{wantPeer.String()}}
	ref, key, err := acc.reservePairingSession(ctx, offer, []*session.SessionListEntry{entry}, storageKey)
	if err != nil {
		t.Fatal(err)
	}

	// The stored Session is reused, and its key proves its own peer.
	if !ref.EqualVT(entry.GetSessionRef()) {
		t.Fatalf("reserved %v, want the stored Session", ref)
	}
	gotPeer, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if gotPeer != wantPeer {
		t.Fatalf("receiving key proves %s, want %s", gotPeer, wantPeer)
	}
}
