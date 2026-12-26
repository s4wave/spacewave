package sobject

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// BuildGenesisSOStateWithRecovery builds the genesis state older builds made:
// it holds a recovery envelope whose shares those builds showed to nobody. The
// test receives the shares.
func BuildGenesisSOStateWithRecovery(
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	sharedObjectID string,
	privKey crypto.PrivKey,
	stateData []byte,
) (*SOState, *SOConfigChange, []string, error) {
	env, shares, err := BuildSOQuorumRecoveryEnvelope(sharedObjectID, DefaultQuorumRecoveryThreshold, DefaultQuorumRecoveryTotalShares)
	if err != nil {
		return nil, nil, nil, err
	}
	state, genesis, err := buildGenesisSOState(le, sfs, sharedObjectID, privKey, stateData, env)
	return state, genesis, shares, err
}

// TestNewSpaceHoldsNoRecoveryEnvelope checks that a new Space has no recovery
// envelope, whose shares nobody would have seen.
func TestNewSpaceHoldsNoRecoveryEnvelope(t *testing.T) {
	// Create a Space.
	keys := mustPrivKeys(t, createMockPeers(t, 1))
	state, genesis, err := BuildGenesisSOState(nil, testStepFactorySet(), mockSharedObjectID, keys[0], []byte("initial"))
	if err != nil {
		t.Fatal(err)
	}

	// Neither its config nor its health mentions an envelope.
	if state.GetConfig().GetQuorumRecovery().GetRecoveryPeerId() != "" || genesis.GetConfig().GetQuorumRecovery().GetRecoveryPeerId() != "" {
		t.Fatal("a new Space holds a recovery envelope nobody has shares of")
	}
	if snap := EvaluateQuorumHealth(state, nil, ""); snap.HasRecoveryEnvelope || snap.SharesHandedOut {
		t.Fatalf("a new Space claims recovery: %+v", snap)
	}
}

// TestRecoverySharesHandout replaces, step by step, the envelope an older build
// made at genesis, and checks that the config claims a handout only once the
// owner proved they hold the shares.
func TestRecoverySharesHandout(t *testing.T) {
	// Host a Space an older build created. Its envelope reads as unissued.
	ctx := t.Context()
	keys := mustPrivKeys(t, createMockPeers(t, 2))
	owner, stranger := keys[0], keys[1]
	state, genesis, lostShares, err := BuildGenesisSOStateWithRecovery(nil, testStepFactorySet(), mockSharedObjectID, owner, []byte("initial"))
	if err != nil {
		t.Fatal(err)
	}
	g := newGroupHost(ctx, state)
	g.changes = []*SOConfigChange{genesis}
	if snap := EvaluateQuorumHealth(state, nil, ""); !snap.HasRecoveryEnvelope || snap.SharesHandedOut {
		t.Fatalf("an older Space's envelope reads as handed out: %+v", snap)
	}
	before := state.CloneVT()
	wantUnchanged := func(step string) {
		t.Helper()
		if !g.ctr.GetValue().EqualVT(before) || len(g.changes) != 1 {
			t.Fatalf("%s changed the Space", step)
		}
	}

	// Creating shares stores nothing, and a stranger gets none.
	if _, codes, err := CreateSORecoveryShares(ctx, g.host, stranger); err == nil || codes != nil {
		t.Fatalf("a stranger received %d shares: %v", len(codes), err)
	}
	env, codes, err := CreateSORecoveryShares(ctx, g.host, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 3 || env.GetSharesHandedOut() {
		t.Fatalf("got %d shares, handed out %v", len(codes), env.GetSharesHandedOut())
	}
	wantUnchanged("creating shares")

	// Codes that do not open the envelope are not accepted.
	for name, typed := range map[string][]string{
		"no codes":                    nil,
		"one code":                    codes[:1],
		"one code twice":              {codes[0], codes[0]},
		"one code and a typo":         {codes[0], codes[1][:len(codes[1])-4]},
		"codes of the older envelope": lostShares,
	} {
		accepted, err := ConfirmSORecoveryShares(ctx, g.host, env, typed, owner)
		if err != nil || accepted {
			t.Fatalf("%s: accepted %v, %v", name, accepted, err)
		}
		wantUnchanged(name)
	}

	// Nor is an envelope that misstates its shares or belongs elsewhere, or a
	// stranger's confirmation.
	foreign, foreignCodes, err := BuildSOQuorumRecoveryEnvelope("another-space", DefaultQuorumRecoveryThreshold, DefaultQuorumRecoveryTotalShares)
	if err != nil {
		t.Fatal(err)
	}
	single, singleCodes, err := BuildSOQuorumRecoveryEnvelope(mockSharedObjectID, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	relabeled := single.CloneVT()
	relabeled.Threshold = DefaultQuorumRecoveryThreshold
	renamed := env.CloneVT()
	renamed.RecoveryPeerId = foreign.GetRecoveryPeerId()
	for name, c := range map[string]struct {
		env    *SOQuorumRecoveryEnvelope
		codes  []string
		signer crypto.PrivKey
	}{
		"no envelope":              {nil, codes, owner},
		"another Space's envelope": {foreign, foreignCodes, owner},
		"one share is enough":      {single, singleCodes, owner},
		"hides one share enough":   {relabeled, singleCodes, owner},
		"another recovery key":     {renamed, codes, owner},
		"a stranger":               {env, codes, stranger},
	} {
		if accepted, err := ConfirmSORecoveryShares(ctx, g.host, c.env, c.codes, c.signer); err == nil || accepted {
			t.Fatalf("%s: accepted %v, %v", name, accepted, err)
		}
		wantUnchanged(name)
	}

	// Two codes typed back put the envelope in use, with one record that every
	// replica verifies. Confirming again adds none.
	typed := []string{"  " + codes[2] + "\n", codes[0]}
	for range 2 {
		accepted, err := ConfirmSORecoveryShares(ctx, g.host, env, typed, owner)
		if err != nil || !accepted {
			t.Fatalf("confirm: accepted %v, %v", accepted, err)
		}
	}
	if len(g.changes) != 2 {
		t.Fatalf("got %d config records, want genesis and one handout", len(g.changes))
	}
	if err := VerifyConfigChain(mockSharedObjectID, g.changes); err != nil {
		t.Fatal(err)
	}
	snap := EvaluateQuorumHealth(g.ctr.GetValue(), nil, "")
	if !snap.SharesHandedOut || snap.RecoveryEnvelopeID != env.GetEnvelopeId() || snap.SharesNeeded != 2 || snap.TotalShares != 3 {
		t.Fatalf("health after the handout: %+v", snap)
	}

	// The older codes no longer recover. The new ones do, and stay good.
	res, err := RecoverSOQuorum(ctx, g.host, lostShares, nil, SOControl_SO_CONTROL_OWNER)
	if err != nil || res.Recovered || res.SharesAvailable != 0 {
		t.Fatalf("replaced shares: %+v, %v", res, err)
	}
	for _, pair := range [][]string{{codes[0], codes[1]}, {codes[1], codes[2]}} {
		res, err := RecoverSOQuorum(ctx, g.host, pair, nil, SOControl_SO_CONTROL_OWNER)
		if err != nil || !res.Recovered {
			t.Fatalf("recovery: %+v, %v", res, err)
		}
		if !EvaluateQuorumHealth(g.ctr.GetValue(), nil, "").SharesHandedOut {
			t.Fatal("recovery forgot that the shares were handed out")
		}
	}

	// No code or key it opens appears in the stored state or its records.
	stored, err := g.ctr.GetValue().MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range g.changes {
		data, err := change.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, data...)
	}
	for i, code := range codes {
		raw, err := base64.RawURLEncoding.DecodeString(code[len(quorumRecoverySharePrefix):])
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range [][]byte{[]byte(code), raw, raw[:32]} {
			if bytes.Contains(stored, secret) {
				t.Fatalf("the Space stores share %d", i)
			}
		}
	}
}

// TestConfirmRefusesCodeWithTwoShares checks that ConfirmSORecoveryShares
// refuses an envelope that one code opens while its fields ask for two.
func TestConfirmRefusesCodeWithTwoShares(t *testing.T) {
	// Host a Space with no envelope.
	ctx := t.Context()
	owner := mustPrivKeys(t, createMockPeers(t, 1))[0]
	state, genesis, err := BuildGenesisSOState(nil, testStepFactorySet(), mockSharedObjectID, owner, []byte("initial"))
	if err != nil {
		t.Fatal(err)
	}
	g := newGroupHost(ctx, state)
	g.changes = []*SOConfigChange{genesis}

	// Seal the material with each layout of shares and keys.
	grant := func(shares uint32, keys ...uint32) *envelope.EnvelopeGrantConfig {
		return &envelope.EnvelopeGrantConfig{ShareCount: shares, KeypairIndexes: keys}
	}
	for name, tc := range map[string]struct {
		grants []*envelope.EnvelopeGrantConfig
		typed  int
		want   string
	}{
		"two grants for three codes":       {[]*envelope.EnvelopeGrantConfig{grant(1, 0), grant(1, 1, 2)}, 2, "fields differ"},
		"two shares in the only grant":     {[]*envelope.EnvelopeGrantConfig{grant(2, 0), grant(1, 1), grant(1, 2)}, 1, "fewer grants"},
		"two shares in one of two grants":  {[]*envelope.EnvelopeGrantConfig{grant(2, 0), grant(1, 1), grant(1, 2)}, 2, "more than one share"},
		"one code opens two grants":        {[]*envelope.EnvelopeGrantConfig{grant(1, 0), grant(1, 0, 1), grant(1, 2)}, 1, "more than one share"},
		"one share for each code is valid": {[]*envelope.EnvelopeGrantConfig{grant(1, 0), grant(1, 1), grant(1, 2)}, 2, ""},
	} {
		t.Run(name, func(t *testing.T) {
			// The valid layout shows that nothing else is wrong with the others.
			env, codes := sealRecoveryLayout(t, tc.grants)
			accepted, err := ConfirmSORecoveryShares(ctx, g.host, env, codes[:tc.typed], owner)
			if tc.want == "" {
				if err != nil || !accepted {
					t.Fatalf("accepted %v, %v", accepted, err)
				}
				return
			}
			if err == nil || accepted || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("accepted %v, %v, want %q", accepted, err, tc.want)
			}
			if g.ctr.GetValue().GetConfig().GetQuorumRecovery().GetEnvelopeId() == env.GetEnvelopeId() {
				t.Fatal("the Space uses the refused envelope")
			}
		})
	}
}

// sealRecoveryLayout seals recovery material for three codes with the shares
// laid out as grants, behind fields that claim the default sharing.
func sealRecoveryLayout(t *testing.T, grants []*envelope.EnvelopeGrantConfig) (*SOQuorumRecoveryEnvelope, []string) {
	// Make the recovery key.
	t.Helper()
	recovery := mustPrivKeys(t, createMockPeers(t, 1))[0]
	recoveryID, err := peer.IDFromPrivateKey(recovery)
	if err != nil {
		t.Fatal(err)
	}
	recoveryPem, err := keypem.MarshalPrivKeyPem(recovery)
	if err != nil {
		t.Fatal(err)
	}
	material, err := (&SOQuorumRecoveryMaterial{SharedObjectId: mockSharedObjectID, RecoveryPrivKeyPem: recoveryPem}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// Make the codes.
	var pubs []crypto.PubKey
	var codes []string
	for _, key := range mustPrivKeys(t, createMockPeers(t, 3)) {
		raw, err := crypto.MarshalPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		pubs = append(pubs, key.GetPublic())
		codes = append(codes, quorumRecoverySharePrefix+base64.RawURLEncoding.EncodeToString(raw))
	}

	// Seal the material.
	sealed, err := envelope.BuildEnvelope(rand.Reader, soQuorumRecoveryEnvelopeContext, material, pubs, &envelope.EnvelopeConfig{
		Threshold: DefaultQuorumRecoveryThreshold, GrantConfigs: grants,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := sealed.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return &SOQuorumRecoveryEnvelope{
		RecoveryPeerId: recoveryID.String(), EnvelopeId: sealed.GetEnvelopeId(), EnvelopeData: data,
		Threshold: DefaultQuorumRecoveryThreshold, TotalShares: DefaultQuorumRecoveryTotalShares,
	}, codes
}

// TestRecoverySharesAwaitGroup checks that under group control confirmed shares
// are not in use, and not reported as such, until the group agrees.
func TestRecoverySharesAwaitGroup(t *testing.T) {
	// Two voters and a reader share a Space.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	state := newGroupState(t, peers, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	hosts := []*groupHost{newGroupHost(ctx, state), newGroupHost(ctx, state)}
	net := &groupNet{hosts: hosts}
	net.start(ctx, t)
	voters := []*groupVoter{{host: hosts[0], priv: keys[0]}, {host: hosts[1], priv: keys[1]}}
	t.Cleanup(func() {
		cancel()
		for _, v := range voters {
			v.stop()
		}
		net.wg.Wait()
	})
	for _, v := range voters {
		v.start(ctx, t)
	}

	// The reader gets no shares. The first voter's shares wait for the second.
	if _, _, err := CreateSORecoveryShares(ctx, hosts[0].host, keys[2]); err == nil {
		t.Fatal("a member without a vote received shares")
	}
	env, codes, err := CreateSORecoveryShares(ctx, hosts[0].host, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if accepted, err := ConfirmSORecoveryShares(ctx, hosts[0].host, env, codes[:1], keys[0]); err != nil || accepted {
		t.Fatalf("one share: accepted %v, %v", accepted, err)
	}
	if _, err := ConfirmSORecoveryShares(ctx, hosts[0].host, env, codes[:2], keys[0]); !errors.Is(err, ErrAwaitingGroup) {
		t.Fatalf("confirm: %v, want ErrAwaitingGroup", err)
	}
	waiting, err := hosts[1].waitState(ctx, func(s *SOState) bool { return countAgreements(s) == 1 })
	if err != nil {
		t.Fatal(err)
	}
	if EvaluateQuorumHealth(waiting, nil, "").SharesHandedOut {
		t.Fatal("the Space claims shares the group has not agreed to")
	}
	if res, err := RecoverSOQuorum(ctx, hosts[0].host, codes, nil, SOControl_SO_CONTROL_OWNER); err == nil {
		t.Fatalf("shares recovered before the group agreed: %+v", res)
	}

	// The second voter agrees, and every device holds the shares' envelope.
	agreements, err := waiting.ControlAgreements()
	if err != nil {
		t.Fatal(err)
	}
	if len(agreements) != 1 {
		t.Fatalf("got %d agreements", len(agreements))
	}
	if err := ApproveSOConfigChange(ctx, hosts[1].host, agreements[0].Hash, keys[1]); err != nil {
		t.Fatal(err)
	}
	for i, h := range hosts {
		s, err := h.waitState(ctx, func(s *SOState) bool { return s.GetConfig().GetQuorumRecovery().GetSharesHandedOut() })
		if err != nil {
			t.Fatalf("voter %d: %v", i, err)
		}
		if s.GetConfig().GetQuorumRecovery().GetEnvelopeId() != env.GetEnvelopeId() || !s.GetConfig().IsGroupControl() {
			t.Fatalf("voter %d holds another envelope or lost group control", i)
		}
	}

	// With the second voter gone, the shares take back control.
	voters[1].stop()
	res, err := RecoverSOQuorum(ctx, hosts[0].host, codes[1:], []string{peers[1].GetPeerID().String()}, SOControl_SO_CONTROL_OWNER)
	if err != nil || !res.Recovered {
		t.Fatalf("recovery: %+v, %v", res, err)
	}
}

// TestConfigMergeKeepsRecoveryShares checks that a merge of concurrent branches
// keeps confirmed shares working whichever branch wins.
func TestConfigMergeKeepsRecoveryShares(t *testing.T) {
	for _, handoutWins := range []bool{true, false} {
		// Owner 0 confirms shares while owner 1 adds a reader.
		c := newMergeChain(t)
		env, codes, err := BuildSOQuorumRecoveryEnvelope(mockSharedObjectID, DefaultQuorumRecoveryThreshold, DefaultQuorumRecoveryTotalShares)
		if err != nil {
			t.Fatal(err)
		}
		env.SharesHandedOut = true
		next := c.root.CloneVT()
		next.QuorumRecovery = env
		handout := c.sign(c.root, next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_CONTROL, 0)
		withShares := c.apply(c.root, handout)
		added, withReader := c.addReader(c.root, 1, "reader")

		// Merge one branch onto the other.
		head, branch := withReader, handout
		if handoutWins {
			head, branch = withShares, added
		}
		_, merged := c.merge(head, c.genesis, []*SOConfigChange{branch}, 1)
		if !hasPeer(merged, c.reader("reader")) || !merged.GetQuorumRecovery().EqualVT(env) {
			t.Fatalf("handout wins %v: the merge lost the reader or the envelope", handoutWins)
		}
		if _, res, err := UnlockSOQuorumRecoveryEnvelope(mockSharedObjectID, merged.GetQuorumRecovery(), codes[:2]); err != nil || !res.GetSuccess() {
			t.Fatalf("handout wins %v: the owner's shares no longer open the envelope: %v", handoutWins, err)
		}

		// Two replacements merge to one of them, never a mix.
		other := env.CloneVT()
		other.EnvelopeId = "other"
		otherNext := c.root.CloneVT()
		otherNext.QuorumRecovery = other
		rival := c.sign(c.root, otherNext, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_CONTROL, 1)
		_, both := c.merge(withShares, c.genesis, []*SOConfigChange{rival}, 1)
		if !slices.ContainsFunc([]*SOQuorumRecoveryEnvelope{env, other}, both.GetQuorumRecovery().EqualVT) {
			t.Fatal("the merge mixed two envelopes")
		}
	}
}
