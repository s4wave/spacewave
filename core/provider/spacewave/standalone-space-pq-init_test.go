package provider_spacewave

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// TestSessionClientInitPQStandaloneSpaceEnrollsEd25519Owner checks that a
// post-quantum session, whose peer ID embeds no public key, initializes an
// empty standalone Space and then enrolls an Ed25519 peer as an owner, and
// that the resulting config chain verifies and both grants decrypt.
func TestSessionClientInitPQStandaloneSpaceEnrollsEd25519Owner(t *testing.T) {
	// Create a post-quantum owner session and an Ed25519 peer to enroll.
	const (
		soID      = "so-standalone-pq-init"
		accountID = "test-account"
	)
	sigPriv, kemPriv, bundle, ownerPID, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	ownerPriv := peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle)
	targetPriv, targetPID := generateTestKeypair(t)
	entityPriv, _ := generateTestKeypair(t)
	keypairData := mustMarshalVT(t, buildRecoveryKeypairResponse(t, accountID, entityPriv))

	// Hold the Space state the fake cloud serves: an owner config without a
	// checkpoint, as create-space leaves it.
	var (
		mtx   sync.Mutex
		state = &sobject.SOState{
			Config: &sobject.SharedObjectConfig{
				Participants: []*sobject.SOParticipantConfig{{
					PeerId:   ownerPID.String(),
					Role:     sobject.SOParticipantRole_SOParticipantRole_OWNER,
					EntityId: accountID,
				}},
			},
		}
		chain = &sobject.SOConfigChainResponse{}
	)

	// applyConfigState appends a posted config change and key epoch to the
	// served state.
	applyConfigState := func(req *api.PostConfigStateRequest) {
		mtx.Lock()
		defer mtx.Unlock()
		if data := req.GetConfigChange(); len(data) != 0 {
			change := &sobject.SOConfigChange{}
			if err := change.UnmarshalVT(data); err != nil {
				t.Errorf("unmarshal posted config change: %v", err)
				return
			}
			hash, err := sobject.HashSOConfigChange(change)
			if err != nil {
				t.Errorf("hash posted config change: %v", err)
				return
			}
			cfg := change.GetConfig().CloneVT()
			cfg.ConfigChainSeqno = change.GetConfigSeqno()
			cfg.ConfigChainHash = hash
			state.Config = cfg
			chain.ConfigChanges = append(chain.ConfigChanges, change)
		}
		if epoch := req.GetKeyEpoch(); epoch != nil {
			state.KeyEpochs = []*sobject.SOKeyEpoch{epoch.CloneVT()}
			chain.KeyEpochs = []*sobject.SOKeyEpoch{epoch.CloneVT()}
		}
	}

	// Serve the state, chain and recovery keys, and apply each write.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sobject/" + soID + "/state":
			mtx.Lock()
			data := mustMarshalSOStateMessageSnapshotJSON(t, state)
			mtx.Unlock()
			_, _ = w.Write(data)
		case "/api/sobject/" + soID + "/config-chain":
			mtx.Lock()
			data := mustMarshalVT(t, chain)
			mtx.Unlock()
			_, _ = w.Write(data)
		case "/api/sobject/" + soID + "/recovery-entity-keypairs":
			_, _ = w.Write(keypairData)
		case "/api/sobject/" + soID + "/config-state":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read config-state body: %v", err)
				return
			}
			req := &api.PostConfigStateRequest{}
			if err := req.UnmarshalVT(body); err != nil {
				t.Errorf("unmarshal config-state request: %v", err)
				return
			}
			applyConfigState(req)
		case "/api/sobject/" + soID + "/checkpoint":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read checkpoint body: %v", err)
				return
			}
			req := &api.PostCheckpointRequest{}
			if err := req.UnmarshalVT(body); err != nil {
				t.Errorf("unmarshal checkpoint request: %v", err)
				return
			}
			mtx.Lock()
			state.Checkpoint = req.GetCheckpoint()
			mtx.Unlock()
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Initialize the Space with the post-quantum session.
	cli := newStandaloneInitTestClient(srv.URL, ownerPriv, ownerPID)
	changed, err := cli.InitEmptyStandaloneSpace(context.Background(), nil, accountID, "", soID)
	if err != nil {
		t.Fatalf("InitEmptyStandaloneSpace: %v", err)
	}
	if !changed {
		t.Fatal("expected init mutation")
	}

	// Enroll the Ed25519 peer as an owner with the same session.
	changed, err = cli.EnrollSpacePeer(
		context.Background(),
		soID,
		targetPID.String(),
		sobject.SOParticipantRole_SOParticipantRole_OWNER,
	)
	if err != nil {
		t.Fatalf("EnrollSpacePeer: %v", err)
	}
	if !changed {
		t.Fatal("expected enroll mutation")
	}

	// The genesis carries the owner's bundle and the chain verifies.
	mtx.Lock()
	defer mtx.Unlock()
	if len(chain.GetConfigChanges()) != 2 {
		t.Fatalf("config changes = %d, want 2", len(chain.GetConfigChanges()))
	}
	genesis := chain.GetConfigChanges()[0]
	if len(genesis.GetKeyBundles()) != 1 || !genesis.GetKeyBundles()[0].EqualVT(bundle) {
		t.Fatal("expected the owner key bundle on the genesis config change")
	}
	if err := sobject.VerifyConfigChain(soID, chain.GetConfigChanges()); err != nil {
		t.Fatalf("VerifyConfigChain: %v", err)
	}
	if role := state.GetConfig().GetParticipantRole(targetPID.String()); role != sobject.SOParticipantRole_SOParticipantRole_OWNER {
		t.Fatalf("target role = %v", role)
	}

	// Both the owner's and the enrolled peer's grants decrypt.
	epoch := state.GetKeyEpochs()[0]
	ownerGrant := epoch.FindGrant(ownerPID.String())
	if ownerGrant == nil {
		t.Fatal("expected owner grant")
	}
	if !peer.IsSealedKem(ownerGrant.GetInnerData()) {
		t.Fatal("expected the owner grant sealed to its bundle's KEM key")
	}
	if _, err := ownerGrant.DecryptInnerData(ownerPriv, soID); err != nil {
		t.Fatalf("decrypt owner grant: %v", err)
	}
	targetGrant := epoch.FindGrant(targetPID.String())
	if targetGrant == nil {
		t.Fatal("expected target grant")
	}
	if _, err := targetGrant.DecryptInnerData(targetPriv, soID); err != nil {
		t.Fatalf("decrypt target grant: %v", err)
	}

	// Each grant carries a valid signature under the config readers load.
	for _, grant := range []*sobject.SOGrant{ownerGrant, targetGrant} {
		if err := grant.ValidateSignature(soID, state.GetConfig()); err != nil {
			t.Fatalf("grant %s signature: %v", grant.GetPeerId(), err)
		}
	}
}
