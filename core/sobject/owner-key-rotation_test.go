package sobject

import (
	"context"
	"crypto/rand"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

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
