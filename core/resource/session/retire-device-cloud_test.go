package resource_session

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

type stubCloudSpaceRevoker struct {
	state       *sobject.SOState
	pulledState *sobject.SOState
	lineage     []*sobject.SOConfigChange
	pullCalls   int
	removed     []string
}

func (s *stubCloudSpaceRevoker) PullLatestState(context.Context) error {
	s.pullCalls++
	if s.pulledState != nil {
		s.state = s.pulledState
	}
	return nil
}

func (s *stubCloudSpaceRevoker) GetHostState(context.Context) (*sobject.SOState, error) {
	return s.state, nil
}

func (s *stubCloudSpaceRevoker) ReadConfigLineage(context.Context, []byte) ([]*sobject.SOConfigChange, error) {
	return s.lineage, nil
}

func (s *stubCloudSpaceRevoker) RemoveParticipant(_ context.Context, targetPeerIDStr string) (bool, error) {
	s.removed = append(s.removed, targetPeerIDStr)
	return true, nil
}

func newTestPeerID(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return priv, id
}

func newMockSessionClient(t *testing.T, sessions []*api.AccountSessionInfo) *provider_spacewave.SessionClient {
	t.Helper()
	priv, pid := newTestPeerID(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/account/sessions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := (&api.ListAccountSessionsResponse{Sessions: sessions}).MarshalVT()
		if err != nil {
			t.Errorf("marshal sessions: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return provider_spacewave.NewSessionClient(http.DefaultClient, srv.URL, "retire-test", priv, pid.String())
}

func TestRevokeCloudSpaceDeviceRefusesSignedIn(t *testing.T) {
	_, devicePeer := newTestPeerID(t)
	cli := newMockSessionClient(t, []*api.AccountSessionInfo{{PeerId: devicePeer.String()}})
	so := &stubCloudSpaceRevoker{
		state: &sobject.SOState{
			Config: &sobject.SharedObjectConfig{
				Participants: []*sobject.SOParticipantConfig{{PeerId: devicePeer.String(), EntityId: "acc-1"}},
			},
		},
	}

	_, err := revokeCloudSpaceDevice(t.Context(), so, "acc-1", cli.ListSessions, devicePeer)
	if err == nil || !strings.Contains(err.Error(), "still signed in to this account") {
		t.Fatalf("expected signed-in refusal, got %v", err)
	}
	if so.pullCalls != 0 || len(so.removed) != 0 {
		t.Fatalf("signed-in refusal must not touch Space state: pulls=%d removed=%v", so.pullCalls, so.removed)
	}
}

func TestRevokeCloudSpaceDeviceRefusesNonAccountParticipant(t *testing.T) {
	_, devicePeer := newTestPeerID(t)
	cli := newMockSessionClient(t, nil)
	so := &stubCloudSpaceRevoker{
		state: &sobject.SOState{Config: &sobject.SharedObjectConfig{}},
		pulledState: &sobject.SOState{
			Config: &sobject.SharedObjectConfig{
				Participants: []*sobject.SOParticipantConfig{{PeerId: devicePeer.String(), EntityId: "other-acc"}},
			},
		},
	}

	_, err := revokeCloudSpaceDevice(t.Context(), so, "acc-1", cli.ListSessions, devicePeer)
	if err == nil || !strings.Contains(err.Error(), "not a session of this account") {
		t.Fatalf("expected non-account refusal, got %v", err)
	}
	if so.pullCalls != 1 || len(so.removed) != 0 {
		t.Fatalf("expected pull without removal: pulls=%d removed=%v", so.pullCalls, so.removed)
	}
}

func TestRevokeCloudSpaceDeviceRemovesSignedOutParticipant(t *testing.T) {
	_, ownerPeer := newTestPeerID(t)
	_, devicePeer := newTestPeerID(t)
	cli := newMockSessionClient(t, []*api.AccountSessionInfo{{PeerId: ownerPeer.String()}})
	so := &stubCloudSpaceRevoker{
		state: &sobject.SOState{Config: &sobject.SharedObjectConfig{}},
		pulledState: &sobject.SOState{
			Config: &sobject.SharedObjectConfig{
				Participants: []*sobject.SOParticipantConfig{
					{PeerId: ownerPeer.String(), EntityId: "acc-1"},
					{PeerId: devicePeer.String(), EntityId: "acc-1"},
				},
			},
		},
	}

	revoked, err := revokeCloudSpaceDevice(t.Context(), so, "acc-1", cli.ListSessions, devicePeer)
	if err != nil {
		t.Fatalf("revokeCloudSpaceDevice: %v", err)
	}
	if !revoked.Approved || len(revoked.PeerIDs) != 1 || revoked.PeerIDs[0] != devicePeer.String() {
		t.Fatalf("unexpected revoked result: %+v", revoked)
	}
	if so.pullCalls != 1 || len(so.removed) != 1 || so.removed[0] != devicePeer.String() {
		t.Fatalf("expected pull and removal of %s: pulls=%d removed=%v", devicePeer, so.pullCalls, so.removed)
	}
}

func TestRevokeCloudSpaceDeviceLineageCheck(t *testing.T) {
	_, devicePeer := newTestPeerID(t)
	cli := newMockSessionClient(t, nil)

	t.Run("previously owned in lineage", func(t *testing.T) {
		so := &stubCloudSpaceRevoker{
			state: &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainHash: []byte("head")}},
			lineage: []*sobject.SOConfigChange{
				{
					Config: &sobject.SharedObjectConfig{
						Participants: []*sobject.SOParticipantConfig{{PeerId: devicePeer.String(), EntityId: "acc-1"}},
					},
				},
			},
		}
		revoked, err := revokeCloudSpaceDevice(t.Context(), so, "acc-1", cli.ListSessions, devicePeer)
		if err != nil {
			t.Fatalf("revokeCloudSpaceDevice: %v", err)
		}
		if !revoked.Approved || len(revoked.PeerIDs) != 1 || revoked.PeerIDs[0] != devicePeer.String() {
			t.Fatalf("expected Approved=true from lineage, got %+v", revoked)
		}
		if len(so.removed) != 0 {
			t.Fatalf("already-removed peer must not call RemoveParticipant: %v", so.removed)
		}
	})

	t.Run("never owned in lineage", func(t *testing.T) {
		so := &stubCloudSpaceRevoker{
			state: &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainHash: []byte("head")}},
			lineage: []*sobject.SOConfigChange{
				{
					Config: &sobject.SharedObjectConfig{
						Participants: []*sobject.SOParticipantConfig{{PeerId: devicePeer.String(), EntityId: "other-acc"}},
					},
				},
			},
		}
		revoked, err := revokeCloudSpaceDevice(t.Context(), so, "acc-1", cli.ListSessions, devicePeer)
		if err != nil {
			t.Fatalf("revokeCloudSpaceDevice: %v", err)
		}
		if revoked.Approved || len(revoked.PeerIDs) != 1 || revoked.PeerIDs[0] != devicePeer.String() {
			t.Fatalf("expected Approved=false when lineage only shows other account, got %+v", revoked)
		}
		if len(so.removed) != 0 {
			t.Fatalf("expected no RemoveParticipant calls: %v", so.removed)
		}
	})
}
