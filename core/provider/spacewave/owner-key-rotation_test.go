package provider_spacewave

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	"github.com/sirupsen/logrus"
)

// ownerRotationScenario serves a signed shared object whose config chain head
// is a self-enroll entry, to an owner host that rotates its key.
type ownerRotationScenario struct {
	// soID identifies the shared object addressed by every route.
	soID string
	// head is the hash of the config chain's head entry.
	head []byte
	// headSeqno is the config seqno of the head entry.
	headSeqno uint64
	// host is the owner's shared-object host.
	host *cloudSOHost

	// mu guards hits and posted across HTTP handlers and assertions.
	mu sync.Mutex
	// hits counts requests by path.
	hits map[string]int
	// posted holds the last request body posted to each path.
	posted map[string][]byte
}

// newOwnerRotationScenario builds the scenario. serverEpochs, when set,
// replaces the key epochs the config-chain route reports.
func newOwnerRotationScenario(t *testing.T, serverEpochs func([]*sobject.SOKeyEpoch) []*sobject.SOKeyEpoch) *ownerRotationScenario {
	// Build a chain of genesis and a self-enrolled second owner at epoch 3.
	t.Helper()
	const (
		soID      = "so-owner-rotate"
		accountID = "test-account"
	)
	entityPriv, _ := generateTestKeypair(t)
	ownerPriv, ownerPID := generateTestKeypair(t)
	enrolledPriv, _ := generateTestKeypair(t)
	state, chainResp, _, keypairResp := buildRejoinFixtures(
		t, soID, accountID, ownerPriv, ownerPID, entityPriv, enrolledPriv, 3,
	)

	// Require a head entry whose config still carries the previous seqno.
	entries := chainResp.GetConfigChanges()
	head, err := sobject.HashSOConfigChange(entries[len(entries)-1])
	if err != nil {
		t.Fatal(err)
	}
	if entries[len(entries)-1].GetConfig().GetConfigChainSeqno() == entries[len(entries)-1].GetConfigSeqno() {
		t.Fatal("fixture head entry config is already stamped with its own seqno")
	}

	// Let the case change the key epochs the server reports.
	if serverEpochs != nil {
		chainResp.KeyEpochs = serverEpochs(chainResp.GetKeyEpochs())
	}

	// Serve each route, counting requests and keeping posted bodies.
	sc := &ownerRotationScenario{
		soID:      soID,
		head:      head,
		headSeqno: entries[len(entries)-1].GetConfigSeqno(),
		hits:      make(map[string]int),
		posted:    make(map[string][]byte),
	}
	prefix := "/api/sobject/" + soID
	responses := map[string][]byte{
		prefix + "/state":                    mustMarshalSOStateMessageSnapshotJSON(t, state),
		prefix + "/config-chain":             mustMarshalVT(t, chainResp),
		prefix + "/recovery-entity-keypairs": mustMarshalVT(t, keypairResp),
		prefix + "/key-epoch":                nil,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Record the request.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s body: %v", r.URL.Path, err)
			return
		}
		sc.mu.Lock()
		sc.hits[r.URL.Path]++
		if len(body) != 0 {
			sc.posted[r.URL.Path] = body
		}
		sc.mu.Unlock()

		// Reply with the route's fixture.
		resp, ok := responses[r.URL.Path]
		if !ok {
			t.Errorf("unexpected path: %s", r.URL.Path)
			return
		}
		_, _ = w.Write(resp)
	}))
	t.Cleanup(srv.Close)

	// Mount the owner's host and hydrate it from the served state.
	le := logrus.New().WithField("test", t.Name())
	acc := NewTestProviderAccount(t, srv.URL)
	acc.objStore = hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())
	acc.ReplaceSessionClient("", ownerPriv, ownerPID)
	sc.host = newCloudSOHost(
		le,
		acc.sessionClient,
		soID,
		accountID,
		newTestWSTracker(le, func() *SessionClient { return acc.sessionClient }),
		ownerPriv,
		ownerPID,
		acc.sfs,
		nil,
		cloudSOHostHooks{},
		nil,
	)
	sc.host.soHost.SetContext(t.Context())
	if err := sc.host.pullState(t.Context(), SeedReasonColdSeed); err != nil {
		t.Fatalf("pull state: %v", err)
	}
	return sc
}

// keyEpochHits returns how many requests reached the key-epoch route.
func (sc *ownerRotationScenario) keyEpochHits() int {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.hits["/api/sobject/"+sc.soID+"/key-epoch"]
}

// TestRotateOwnerKeyEpochBindsChainHead checks that the epoch and every
// recovery envelope a cloud owner rotation posts bind the verified config
// chain head, not the stale config the head entry carries.
func TestRotateOwnerKeyEpochBindsChainHead(t *testing.T) {
	// Rotate as the owner.
	sc := newOwnerRotationScenario(t, nil)
	epoch, err := sc.host.rotateOwnerKeyEpoch(t.Context())
	if err != nil {
		t.Fatalf("rotate owner key epoch: %v", err)
	}
	if epoch.GetEpoch() != 4 {
		t.Fatalf("rotated epoch = %d, want 4", epoch.GetEpoch())
	}

	// The posted epoch binds the head entry's seqno.
	sc.mu.Lock()
	body := sc.posted["/api/sobject/"+sc.soID+"/key-epoch"]
	sc.mu.Unlock()
	posted := &api.PostKeyEpochRequest{}
	if err := posted.UnmarshalVT(body); err != nil {
		t.Fatalf("unmarshal posted key epoch: %v", err)
	}
	if got := posted.GetKeyEpoch().GetConfigChainSeqno(); got != sc.headSeqno {
		t.Fatalf("posted epoch config chain seqno = %d, want %d", got, sc.headSeqno)
	}
	if len(posted.GetKeyEpoch().GetGrants()) != 2 {
		t.Fatalf("posted epoch has %d grants, want 2", len(posted.GetKeyEpoch().GetGrants()))
	}

	// Every posted recovery envelope binds the head hash and seqno.
	envs := posted.GetRecoveryEnvelopes()
	if len(envs) == 0 {
		t.Fatal("expected recovery envelopes in the posted key epoch")
	}
	for _, env := range envs {
		if !bytes.Equal(env.GetConfigChainHash(), sc.head) {
			t.Fatalf("envelope for %s binds hash %x, want head %x", env.GetEntityId(), env.GetConfigChainHash(), sc.head)
		}
		if env.GetConfigChainSeqno() != sc.headSeqno {
			t.Fatalf("envelope for %s binds seqno %d, want %d", env.GetEntityId(), env.GetConfigChainSeqno(), sc.headSeqno)
		}
	}
}

// TestRotateOwnerKeyEpochRefusesStaleHostEpochs checks that an owner rotation
// fails closed when the key epochs this host verified differ from the
// server's newest one.
func TestRotateOwnerKeyEpochRefusesStaleHostEpochs(t *testing.T) {
	// Hold verified epochs older than the server's.
	sc := newOwnerRotationScenario(t, nil)
	sc.host.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		sc.host.keyEpochs = []*sobject.SOKeyEpoch{{Epoch: 2}}
	})

	// The rotation reports the race and never posts an epoch.
	if _, err := sc.host.rotateOwnerKeyEpoch(t.Context()); !errors.Is(err, sobject.ErrKeyRotationRaced) {
		t.Fatalf("expected ErrKeyRotationRaced, got %v", err)
	}
	if n := sc.keyEpochHits(); n != 0 {
		t.Fatalf("key-epoch hits = %d, want 0", n)
	}
}

// TestRotateOwnerKeyEpochRefusesNewerServerEpoch checks that an owner
// rotation fails closed, posting nothing, when the server already holds a key
// epoch newer than the host's accepted state.
func TestRotateOwnerKeyEpochRefusesNewerServerEpoch(t *testing.T) {
	// Serve a config chain whose key epochs moved past the held state.
	sc := newOwnerRotationScenario(t, func(epochs []*sobject.SOKeyEpoch) []*sobject.SOKeyEpoch {
		newer := epochs[len(epochs)-1].CloneVT()
		newer.Epoch++
		return append(epochs, newer)
	})

	// The rotation reports the race and never posts an epoch.
	if _, err := sc.host.rotateOwnerKeyEpoch(t.Context()); !errors.Is(err, sobject.ErrKeyRotationRaced) {
		t.Fatalf("expected ErrKeyRotationRaced, got %v", err)
	}
	if n := sc.keyEpochHits(); n != 0 {
		t.Fatalf("key-epoch hits = %d, want 0", n)
	}
}
