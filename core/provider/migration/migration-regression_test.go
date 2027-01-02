package provider_migration

import (
	"context"
	"crypto/rand"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// stubMigrationObject implements sobject.SharedObject and sobject.InviteHost
// with an in-memory SOHost backed by a counting watchFn.
type stubMigrationObject struct {
	sobject.SharedObject
	sobject.InviteMutator
	// host is the SOHost serving the stub state.
	host *sobject.SOHost
	// priv is the owner's signing key.
	priv crypto.PrivKey
	// peerID is the owner's peer ID.
	peerID peer.ID
	// soID is the shared object identifier.
	soID string
}

// GetSOHost returns the stub SOHost.
func (s *stubMigrationObject) GetSOHost() *sobject.SOHost { return s.host }

// GetPrivKey returns the owner's signing key.
func (s *stubMigrationObject) GetPrivKey() crypto.PrivKey { return s.priv }

// GetProviderID returns the test provider ID.
func (s *stubMigrationObject) GetProviderID() string { return "local" }

// GetPeerID returns the owner's peer ID.
func (s *stubMigrationObject) GetPeerID() peer.ID { return s.peerID }

// GetSharedObjectID returns the test shared object ID.
func (s *stubMigrationObject) GetSharedObjectID() string { return s.soID }

// newStubMigrationObject creates a stubMigrationObject whose participant roster
// already contains peerCount distinct peers.
func newStubMigrationObject(tb testing.TB, peerCount int) (*stubMigrationObject, []string, *atomic.Int64) {
	// Generate peerCount Ed25519 peers and list them in the roster.
	tb.Helper()
	var ownerPriv crypto.PrivKey
	var ownerID peer.ID
	peers := make([]string, peerCount)
	participants := make([]*sobject.SOParticipantConfig, peerCount)
	for i := range peerCount {
		priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			tb.Fatal(err)
		}
		pid, err := peer.IDFromPrivateKey(priv)
		if err != nil {
			tb.Fatal(err)
		}
		if i == 0 {
			ownerPriv, ownerID = priv, pid
		}
		peers[i] = pid.String()
		participants[i] = &sobject.SOParticipantConfig{
			PeerId: pid.String(),
			Role:   sobject.SOParticipantRole_SOParticipantRole_OWNER,
		}
	}

	// Wire a counting SOHost whose watchFn returns the roster state.
	state := &sobject.SOState{
		Config: &sobject.SharedObjectConfig{Participants: participants},
	}
	var reads atomic.Int64
	host := sobject.NewSOHost(
		tb.Context(),
		func(_ context.Context, _ string, _ func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
			reads.Add(1)
			return ccontainer.NewCContainer(state), func() {}, nil
		},
		nil,
		"so-mig-test",
	)
	return &stubMigrationObject{
		host:   host,
		priv:   ownerPriv,
		peerID: ownerID,
		soID:   "so-mig-test",
	}, peers, &reads
}

// TestAuthorizeObjectReadsHostStateBounded verifies AuthorizeObjectWithBundles
// reads host state O(1) times instead of once per peer (O(n) reads + O(n^2) scan).
func TestAuthorizeObjectReadsHostStateBounded(t *testing.T) {
	// Build a roster with 50 peers already present.
	obj, peers, reads := newStubMigrationObject(t, 50)
	if _, err := AuthorizeObjectWithBundles(t.Context(), obj, peers, nil, "", ""); err != nil {
		t.Fatalf("AuthorizeObjectWithBundles: %v", err)
	}

	// Expect at most 2 host-state reads (CheckObject + single roster snapshot), not 52.
	if got := reads.Load(); got > 2 {
		t.Fatalf("host state reads = %d, want <= 2", got)
	}
}

// BenchmarkAuthorizeObjectAlreadyPresent compares AuthorizeObjectWithBundles at
// n=50 and 10n=500 existing participants.
func BenchmarkAuthorizeObjectAlreadyPresent(b *testing.B) {
	for _, n := range []int{50, 500} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			// Prepare the stub object and n already-admitted peer IDs.
			ctx := context.Background()
			obj, peers, _ := newStubMigrationObject(b, n)

			// Measure authorization check latency across all n peers.
			b.ResetTimer()
			for b.Loop() {
				if _, err := AuthorizeObjectWithBundles(ctx, obj, peers, nil, "", ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
