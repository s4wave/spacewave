package sobject

import (
	"bytes"
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// errLineageRead is the error a test host's config lineage read returns.
var errLineageRead = errors.New("config lineage read failed")

// newRotationHost hosts state in an SOHost whose writes replace the state it
// serves, and returns the container holding the state.
func newRotationHost(t *testing.T, state *SOState) (*SOHost, *ccontainer.CContainer[*SOState]) {
	// Serve the state from a container the lock writes back to.
	t.Helper()
	states := ccontainer.NewCContainer(state)
	watch := func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return states, func() {}, nil
	}
	lock := func(context.Context, string) (SOStateLock, error) {
		return NewSOStateLock(states.GetValue(), func(_ context.Context, next *SOState, _ ...*SOConfigChange) error {
			states.SetValue(next)
			return nil
		}, func() {}), nil
	}
	return NewSOHost(t.Context(), watch, lock, mockSharedObjectID), states
}

// TestRotateSOHostKeyEpoch checks that an owner's rotation of a Space whose
// reader holds a legacy grant issues the next epoch with a current grant for
// every reader and keeps the prior epoch readable.
func TestRotateSOHostKeyEpoch(t *testing.T) {
	// Host a state whose second peer holds a legacy grant.
	state, privs, prior := newLegacyGrantState(t)
	host, states := newRotationHost(t, state)

	// The owner rotates to epoch 1.
	epoch, err := RotateSOHostKeyEpoch(t.Context(), host, privs[0])
	if err != nil {
		t.Fatal(err)
	}
	if epoch.GetEpoch() != 1 {
		t.Fatalf("rotated to epoch %d, want 1", epoch.GetEpoch())
	}

	// Every peer opens the stored epoch 1 to one new key without the fallback.
	held := states.GetValue()
	if held.CurrentKeyEpoch().GetEpoch() != 1 || len(held.GetKeyEpochs()) != 2 {
		t.Fatalf("held epochs: current %d of %d", held.CurrentKeyEpoch().GetEpoch(), len(held.GetKeyEpochs()))
	}
	var key *SOGrantInner
	for _, priv := range privs {
		checks := CheckLocalGrants(nil, mockSharedObjectID, held, priv, mustPeerID(t, priv).String())
		if len(checks) != 2 || !checks[1].Held || checks[1].Legacy || checks[1].Err != nil {
			t.Fatalf("checks of %s: %+v", mustPeerID(t, priv), checks)
		}
		inner, _, err := held.CurrentKeyEpoch().FindGrant(mustPeerID(t, priv).String()).OpenInnerData(priv, nil, mockSharedObjectID)
		if err != nil {
			t.Fatal(err)
		}
		if key != nil && !inner.EqualVT(key) {
			t.Fatal("readers hold different keys of epoch 1")
		}
		key = inner
	}
	if key.EqualVT(prior) {
		t.Fatal("rotation reissued the prior key")
	}

	// The prior epoch keeps its grants and opens to the prior key.
	for _, priv := range privs {
		inner, _, err := held.GetKeyEpoch(0).FindGrant(mustPeerID(t, priv).String()).OpenInnerData(priv, nil, mockSharedObjectID)
		if err != nil || !inner.EqualVT(prior) {
			t.Fatalf("prior epoch of %s: err=%v", mustPeerID(t, priv), err)
		}
	}
	if CheckLocalGrants(nil, mockSharedObjectID, held, privs[1], mustPeerID(t, privs[1]).String())[0].Legacy != true {
		t.Fatal("prior legacy grant changed")
	}
}

// TestRotateSOHostKeyEpochRefusals checks that a non-owner, a Space another
// owner could rotate, and a state that moved during planning are refused
// without writing.
func TestRotateSOHostKeyEpochRefusals(t *testing.T) {
	// A non-owner is refused before anything is sealed or written.
	state, privs, _ := newLegacyGrantState(t)
	host, states := newRotationHost(t, state)
	if _, err := RotateSOHostKeyEpoch(t.Context(), host, privs[1]); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("non-owner rotation: %v", err)
	}
	if _, _, err := PlanOwnerKeyRotation(privs[1], nil, mockSharedObjectID, state.GetConfig(), 0); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("non-owner plan: %v", err)
	}
	if states.GetValue() != state {
		t.Fatal("refused rotation wrote the state")
	}

	// A local Space with a second owner is refused.
	peers := createMockPeers(t, 2)
	owners := mustPrivKeys(t, peers)
	shared, _ := newTestSOState(t, peers, SOParticipantRole_SOParticipantRole_OWNER, SOParticipantRole_SOParticipantRole_OWNER)
	sharedHost, _ := newRotationHost(t, shared)
	if _, err := RotateSOHostKeyEpoch(t.Context(), sharedHost, owners[0]); !errors.Is(err, ErrKeyRotationShared) {
		t.Fatalf("shared rotation: %v", err)
	}

	// A state that gained an epoch after planning is refused.
	moved := state.CloneVT()
	_, next, err := RotateTransformKey(privs[0], mockSharedObjectID, moved.GetConfig().GetParticipants(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := moved.MergeKeyEpochs(mockSharedObjectID, []*SOKeyEpoch{next}); err != nil {
		t.Fatal(err)
	}
	racedHost := NewSOHost(t.Context(), func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return ccontainer.NewCContainer(state), func() {}, nil
	}, func(context.Context, string) (SOStateLock, error) {
		return NewSOStateLock(moved, func(context.Context, *SOState, ...*SOConfigChange) error {
			t.Error("raced rotation wrote the state")
			return nil
		}, func() {}), nil
	}, mockSharedObjectID)
	if _, err := RotateSOHostKeyEpoch(t.Context(), racedHost, privs[0]); !errors.Is(err, ErrKeyRotationRaced) {
		t.Fatalf("raced rotation: %v", err)
	}
}

// TestPlanOwnerKeyRotationKemAndFailClosed checks that the plan seals a KEM
// grant for a reader with a KEM key, and seals nothing when a reader's key
// cannot be sealed.
func TestPlanOwnerKeyRotationKemAndFailClosed(t *testing.T) {
	// Generate a classic owner key and a post-quantum reader's keys.
	ownerPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pqSigPriv, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pqKemPriv, pqKemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Register the reader's KEM bundle as its config chain would.
	bundle, err := peer.NewPeerKeyBundle(pqSigPriv, pqKemPub)
	if err != nil {
		t.Fatal(err)
	}
	pqID, err := peer.IDFromBundle(bundle)
	if err != nil {
		t.Fatal(err)
	}
	resolver := peer.NewMemoryKeyResolver()
	if err := RegisterConfigChainBundles(resolver, []*SOConfigChange{{ConfigSeqno: 1, KeyBundles: []*peer.PeerKeyBundle{bundle}}}); err != nil {
		t.Fatal(err)
	}

	// The plan grants the post-quantum reader through its KEM key.
	cfg := &SharedObjectConfig{Participants: []*SOParticipantConfig{
		{PeerId: mustPeerID(t, ownerPriv).String(), Role: SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: pqID.String(), Role: SOParticipantRole_SOParticipantRole_READER},
	}}
	conf, epoch, err := PlanOwnerKeyRotation(ownerPriv, resolver, mockSharedObjectID, cfg, 4)
	if err != nil {
		t.Fatal(err)
	}
	if epoch.GetEpoch() != 5 || len(epoch.GetGrants()) != 2 {
		t.Fatalf("planned epoch %d with %d grants", epoch.GetEpoch(), len(epoch.GetGrants()))
	}
	pqGrant := epoch.FindGrant(pqID.String())
	if !peer.IsSealedKem(pqGrant.GetInnerData()) {
		t.Fatal("post-quantum reader grant is not KEM sealed")
	}
	inner, legacy, err := pqGrant.OpenInnerData(pqSigPriv, pqKemPriv, mockSharedObjectID)
	if err != nil || legacy || !inner.GetTransformConf().EqualVT(conf) {
		t.Fatalf("post-quantum grant: legacy=%v, err=%v", legacy, err)
	}

	// A reader whose key cannot be sealed fails the whole plan.
	cfg.Participants = append(cfg.Participants, &SOParticipantConfig{PeerId: "not-a-peer-id", Role: SOParticipantRole_SOParticipantRole_READER})
	if _, epoch, err := PlanOwnerKeyRotation(ownerPriv, resolver, mockSharedObjectID, cfg, 4); err == nil || epoch != nil {
		t.Fatalf("plan with an unsealable reader: epoch=%v, err=%v", epoch, err)
	}
}

// TestRotateSOHostKeyEpochOwnSession checks that an owner's own Session, which
// hosting enrolls as a second owner, does not stop a rotation and receives the
// new key, while the storage identity or the Session of another Device does.
func TestRotateSOHostKeyEpochOwnSession(t *testing.T) {
	// Host a Space owned by a storage identity and its Session.
	owner := SOParticipantRole_SOParticipantRole_OWNER
	peers := createMockPeers(t, 2)
	privs := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers, owner, owner)
	host, states := newRotationHost(t, state)
	own := mustPeerID(t, privs[1])

	// The rotation grants both the new key.
	epoch, err := RotateSOHostKeyEpoch(t.Context(), host, privs[0], own)
	if err != nil {
		t.Fatal(err)
	}
	for _, priv := range privs {
		grant := states.GetValue().GetKeyEpoch(epoch.GetEpoch()).FindGrant(mustPeerID(t, priv).String())
		if _, _, err := grant.OpenInnerData(priv, nil, mockSharedObjectID); err != nil {
			t.Fatalf("grant of %s: %v", mustPeerID(t, priv), err)
		}
	}

	// A third owner is refused, and the refusal names it.
	peers = createMockPeers(t, 3)
	privs = mustPrivKeys(t, peers)
	state, _ = newTestSOState(t, peers, owner, owner, owner)
	host, states = newRotationHost(t, state)
	_, err = RotateSOHostKeyEpoch(t.Context(), host, privs[0], mustPeerID(t, privs[1]))
	if !errors.Is(err, ErrKeyRotationShared) || !strings.Contains(err.Error(), mustPeerID(t, privs[2]).String()) {
		t.Fatalf("rotation beside another Device: %v", err)
	}
	if states.GetValue() != state {
		t.Fatal("refused rotation wrote the state")
	}
}

// TestRotateSOHostKeyEpochVoterRefused checks that a local Space whose
// non-owner participant votes under group control is refused without a
// write, since that voter could also issue key epochs.
func TestRotateSOHostKeyEpochVoterRefused(t *testing.T) {
	// Host an owner and a writer that votes under group control.
	peers := createMockPeers(t, 2)
	privs := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	state.Config.Control = SOControl_SO_CONTROL_GROUP
	state.Config.Participants[1].VotingWeight = 1
	host, states := newRotationHost(t, state)

	// The owner's rotation is refused and nothing is written.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host, privs[0]); !errors.Is(err, ErrKeyRotationShared) {
		t.Fatalf("voter rotation: %v", err)
	}
	if states.GetValue() != state {
		t.Fatal("refused rotation wrote the state")
	}
}

// TestRotateSOHostKeyEpochFirstEpochRaced checks that a rotation planned on
// a state with no key epoch is refused when another writer added epoch 0
// before the commit, although both read as epoch number 0.
func TestRotateSOHostKeyEpochFirstEpochRaced(t *testing.T) {
	// Plan from a state without key epochs and commit onto one holding epoch 0.
	peers := createMockPeers(t, 1)
	privs := mustPrivKeys(t, peers)
	moved, _ := newTestSOState(t, peers)
	planned := moved.CloneVT()
	planned.KeyEpochs = nil
	host := NewSOHost(t.Context(), func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return ccontainer.NewCContainer(planned), func() {}, nil
	}, func(context.Context, string) (SOStateLock, error) {
		return NewSOStateLock(moved, func(context.Context, *SOState, ...*SOConfigChange) error {
			t.Error("raced rotation wrote the state")
			return nil
		}, func() {}), nil
	}, mockSharedObjectID)

	// The commit sees the new epoch and refuses.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host, privs[0]); !errors.Is(err, ErrKeyRotationRaced) {
		t.Fatalf("first epoch raced rotation: %v", err)
	}
}

// TestRotateSOHostKeyEpochLineageReadFails checks that a rotation whose
// config lineage cannot be read fails with that error, sealing nothing,
// rather than sealing without the lineage's KEM keys.
func TestRotateSOHostKeyEpochLineageReadFails(t *testing.T) {
	// Host a Space whose config history read fails.
	peers := createMockPeers(t, 1)
	privs := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	host := NewSOHost(t.Context(), func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return ccontainer.NewCContainer(state), func() {}, nil
	}, func(context.Context, string) (SOStateLock, error) {
		return NewSOStateLock(state, func(context.Context, *SOState, ...*SOConfigChange) error {
			t.Error("rotation without its lineage wrote the state")
			return nil
		}, func() {}), nil
	}, mockSharedObjectID, &SOHostSyncFuncs{
		Entry: func(context.Context, string, []byte) (*SOConfigChange, error) {
			return nil, errLineageRead
		},
	})

	// The rotation returns the read error.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host, privs[0]); !errors.Is(err, errLineageRead) {
		t.Fatalf("rotation with a failed lineage read: %v", err)
	}
}

// TestRotateSOHostKeyEpochPostQuantumOwner checks that a post-quantum owner,
// whose identity is its key bundle, rotates a local Space whose lineage
// carries that bundle, and opens its own KEM sealed grant of the new epoch.
func TestRotateSOHostKeyEpochPostQuantumOwner(t *testing.T) {
	// Build an ML-DSA owner key that carries its X-Wing bundle.
	sigPriv, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kemPriv, kemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := peer.NewPeerKeyBundle(sigPriv, kemPub)
	if err != nil {
		t.Fatal(err)
	}
	owner := peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle)
	ownerID := mustPeerID(t, owner)

	// Sign a genesis config whose entry carries the bundle.
	cfg := &SharedObjectConfig{Participants: []*SOParticipantConfig{
		{PeerId: ownerID.String(), Role: SOParticipantRole_SOParticipantRole_OWNER},
	}}
	genesis, err := BuildSOConfigChange(mockSharedObjectID, &SharedObjectConfig{}, cfg, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	genesis.KeyBundles = []*peer.PeerKeyBundle{bundle}
	head, err := HashSOConfigChange(genesis)
	if err != nil {
		t.Fatal(err)
	}

	// Hold the config at that head in a host that serves the genesis entry.
	held := cfg.CloneVT()
	held.ConfigChainHash = head
	held.ConfigChainSeqno = genesis.GetConfigSeqno()
	states := ccontainer.NewCContainer(&SOState{Config: held})
	host := NewSOHost(t.Context(), func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return states, func() {}, nil
	}, func(context.Context, string) (SOStateLock, error) {
		return NewSOStateLock(states.GetValue(), func(_ context.Context, next *SOState, _ ...*SOConfigChange) error {
			states.SetValue(next)
			return nil
		}, func() {}), nil
	}, mockSharedObjectID, &SOHostSyncFuncs{
		Entry: func(_ context.Context, _ string, hash []byte) (*SOConfigChange, error) {
			if bytes.Equal(hash, head) {
				return genesis, nil
			}
			return nil, nil
		},
	})

	// The owner rotates to its first epoch with a KEM sealed grant.
	epoch, err := RotateSOHostKeyEpoch(t.Context(), host, owner)
	if err != nil {
		t.Fatal(err)
	}
	grant := states.GetValue().CurrentKeyEpoch().FindGrant(ownerID.String())
	if grant == nil || !peer.IsSealedKem(grant.GetInnerData()) {
		t.Fatalf("rotated epoch %d lacks a KEM sealed owner grant", epoch.GetEpoch())
	}
	checks := CheckLocalGrants(nil, mockSharedObjectID, states.GetValue(), owner, ownerID.String())
	if len(checks) != 1 || !checks[0].Held || !checks[0].Kem || checks[0].Legacy || checks[0].Err != nil {
		t.Fatalf("owner checks: %+v", checks)
	}
}
