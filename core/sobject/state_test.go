package sobject

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	block_transform "github.com/s4wave/spacewave/db/block/transform"
	blockenc_conf "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestBuildGenesisSOState checks that a new shared object's state is valid,
// grants its key to the owner and holds the initial state in its checkpoint.
func TestBuildGenesisSOState(t *testing.T) {
	// Build a genesis holding initial state data.
	peers := createMockPeers(t, 1)
	owner := mustPrivKeys(t, peers)[0]
	state, genesis, err := BuildGenesisSOState(nil, testStepFactorySet(), mockSharedObjectID, owner, []byte("initial"))
	if err != nil {
		t.Fatal(err)
	}

	// The owner is the sole participant of the genesis config.
	if genesis.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS {
		t.Fatalf("change type %v; want GENESIS", genesis.GetChangeType())
	}
	participants := state.GetConfig().GetParticipants()
	if len(participants) != 1 || participants[0].GetPeerId() != peers[0].GetPeerID().String() || !IsOwner(participants[0].GetRole()) {
		t.Fatalf("genesis participants %v; want the owner alone", participants)
	}
	if err := state.ValidateAuthority(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}

	// The owner decodes the initial state from the height 0 checkpoint.
	checkpoint, err := testHandle(t, state, owner).GetCheckpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.GetHeight() != 0 || string(checkpoint.GetStateData()) != "initial" {
		t.Fatalf("checkpoint at height %d holds %q", checkpoint.GetHeight(), checkpoint.GetStateData())
	}
}

// TestSOGrantValidateSignatureAllowsSelfSignedParticipantGrant checks that a
// participant may sign its own grant.
func TestSOGrantValidateSignatureAllowsSelfSignedParticipantGrant(t *testing.T) {
	// A participant encrypts a grant to itself, and the signature validates.
	p := createMockPeers(t, 1)[0]
	priv := mustPrivKeys(t, []peer.Peer{p})[0]
	pub, err := p.GetPeerID().ExtractPublicKey()
	if err != nil {
		t.Fatalf("extract peer pubkey: %v", err)
	}
	grant, err := EncryptSOGrant(
		priv,
		pub,
		mockSharedObjectID,
		&SOGrantInner{
			TransformConf: &block_transform.Config{
				Steps: []*block_transform.StepConfig{{
					Id: blockenc_conf.ConfigID,
					Config: mustMarshalVT(t, &blockenc_conf.Config{
						BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
						Key:      []byte("0123456789abcdef0123456789abcdef"),
					}),
				}},
			},
		},
	)
	if err != nil {
		t.Fatalf("EncryptSOGrant: %v", err)
	}
	err = grant.ValidateSignature(mockSharedObjectID, &SharedObjectConfig{Participants: []*SOParticipantConfig{{
		PeerId: grant.GetPeerId(),
		Role:   SOParticipantRole_SOParticipantRole_READER,
	}}})
	if err != nil {
		t.Fatalf("ValidateSignature: %v", err)
	}
}

func TestBuildSOOperation(t *testing.T) {
	priv := mustPrivKeys(t, createMockPeers(t, 1))[0]
	for _, test := range []struct {
		name  string
		data  []byte
		nonce uint64
		ok    bool
	}{
		{"valid", []byte("test operation"), 1, true},
		{"acknowledgment", nil, 1, true},
		{"zero nonce", []byte("test operation"), 0, false},
		{"oversized data", make([]byte, MaxInnerDataSize+1), 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			op, err := BuildSOOperation(mockSharedObjectID, priv, test.data, linkAt(nil, priv, test.nonce), NewSOOperationLocalID())
			if (err == nil) != test.ok {
				t.Fatalf("BuildSOOperation error %v; want ok %v", err, test.ok)
			}
			if test.ok && (len(op.GetInner()) == 0 || op.GetSignature().SizeVT() == 0) {
				t.Fatal("built an operation without a body or signature")
			}
		})
	}
}

// TestNextOperationLink checks that each author extends its own chain and
// references every other head.
func TestNextOperationLink(t *testing.T) {
	// Start from a fresh state.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	ids := []string{peers[0].GetPeerID().String(), peers[1].GetPeerID().String()}
	set, err := state.OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	link := state.NextOperationLink(set, ids[0])
	if link.Nonce != 1 || len(link.PrevOpHash) != 0 || len(link.Parents) != 0 {
		t.Fatalf("first link %v; want nonce 1 and no heads", link)
	}
	if !bytes.Equal(link.ConfigHash, state.GetConfig().GetConfigChainHash()) {
		t.Fatal("link does not name the current config")
	}

	// After one write each, the owner extends its head and references the
	// writer's head.
	first := writeTestOp(t, state, keys[0], "a")
	other := writeTestOp(t, state, keys[1], "b")
	set, err = state.OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	link = state.NextOperationLink(set, ids[0])
	if link.Nonce != 2 || !bytes.Equal(link.PrevOpHash, first.Hash()) {
		t.Fatalf("second link %v; want nonce 2 after the first", link)
	}
	if len(link.Parents) != 1 || !bytes.Equal(link.Parents[0].GetOpHash(), other.Hash()) {
		t.Fatal("second link does not name the other author's head")
	}
}

// TestAddOperation checks admission into the operation set: authentic
// operations enter once, in hash order, and covered ones stay out.
func TestAddOperation(t *testing.T) {
	// Start a state with two participants.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)

	// A held operation is not added twice.
	op := writeTestOp(t, state, keys[0], "a")
	if added, err := state.AddOperation(mockSharedObjectID, op); err != nil || added {
		t.Fatalf("re-adding a held operation: added %v, err %v", added, err)
	}

	// An operation bound to another object, or signed by someone other than
	// its named author, is rejected.
	other, err := BuildSOOperation("other_object", keys[1], []byte("x"), linkAt(nil, keys[1], 1), NewSOOperationLocalID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.AddOperation(mockSharedObjectID, other); err == nil {
		t.Fatal("added an operation bound to another object")
	}
	forged := mustMarshalVT(t, &SOOperationInner{
		PeerId:          peers[1].GetPeerID().String(),
		LocalId:         NewSOOperationLocalID(),
		Nonce:           1,
		OpData:          []byte("x"),
		SharedObjectId:  mockSharedObjectID,
		ProtocolVersion: SOOperationProtocolVersion,
		ConfigHash:      mockConfigHash,
	})
	sig, err := peer.NewSignature(SOOperationSignatureContext, keys[0], hash.RecommendedHashType, forged, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.AddOperation(mockSharedObjectID, &SOOperation{Inner: forged, Signature: sig}); err == nil {
		t.Fatal("added an operation signed under another author")
	}

	// Concurrent operations are held sorted by hash and validate.
	writeTestOp(t, state, keys[1], "b")
	writeTestOp(t, state, keys[1], "c")
	if !slices.IsSortedFunc(state.GetOps(), func(a, b *SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) }) {
		t.Fatal("operations are not sorted by hash")
	}
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}

	// Once a checkpoint covers the set, its operations are not added again.
	held := slices.Clone(state.GetOps())
	advanceTestCheckpoint(t, state, keys[0])
	for _, op := range held {
		if added, err := state.AddOperation(mockSharedObjectID, op); err != nil || added {
			t.Fatalf("re-adding a covered operation: added %v, err %v", added, err)
		}
	}
}

// TestValidateRejectsMalformedState checks the structural rules Validate
// enforces on held operations and grants.
func TestValidateRejectsMalformedState(t *testing.T) {
	// Start a state holding one operation of each participant.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	base, _ := newTestSOState(t, peers, SOParticipantRole_SOParticipantRole_OWNER, SOParticipantRole_SOParticipantRole_WRITER)
	writeTestOp(t, base, keys[0], "a")
	writeTestOp(t, base, keys[1], "b")

	// Each malformed state fails validation.
	for _, test := range []struct {
		name   string
		mutate func(*SOState)
	}{
		{"unsorted operations", func(s *SOState) { slices.Reverse(s.Ops) }},
		{"duplicate operation", func(s *SOState) { s.Ops = append(s.Ops, s.Ops[0]) }},
		{"grant to a non-participant", func(s *SOState) {
			s.Config.Participants = s.Config.Participants[:1]
		}},
		{"unsorted key epochs", func(s *SOState) {
			s.KeyEpochs = append(s.KeyEpochs, s.KeyEpochs[0].CloneVT())
		}},
		{"checkpoint for another object", func(s *SOState) {
			checkpoint, err := BuildGenesisSOCheckpoint(keys[0], "other_object", s.GetConfig().GetConfigChainHash(), nil)
			if err != nil {
				t.Fatal(err)
			}
			s.Checkpoint = checkpoint
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := base.CloneVT()
			test.mutate(state)
			if err := state.Validate(mockSharedObjectID); err == nil {
				t.Fatal("validated a malformed state")
			}
		})
	}
}

// TestCheckpointSizeBound checks that every checkpoint a writer can build
// loads: one at MaxCheckpointBytes passes Verify, and a byte more of state data
// is refused when it is signed rather than when it is loaded.
func TestCheckpointSizeBound(t *testing.T) {
	// Measure the encoding around the state data near the limit.
	peers := createMockPeers(t, 1)
	owner := mustPrivKeys(t, peers)[0]
	configHash := bytes.Repeat([]byte{1}, 32)
	build := func(n int) (*SOCheckpoint, error) {
		return BuildGenesisSOCheckpoint(owner, mockSharedObjectID, configHash, make([]byte, n))
	}
	probe, err := build(MaxCheckpointBytes - 1024)
	if err != nil {
		t.Fatal(err)
	}
	largest := MaxCheckpointBytes - 1024 + MaxCheckpointBytes - probe.SizeVT()

	// The largest checkpoint fills the limit exactly and loads.
	cp, err := build(largest)
	if err != nil {
		t.Fatal(err)
	}
	if cp.SizeVT() != MaxCheckpointBytes {
		t.Fatalf("largest checkpoint is %d bytes, want %d", cp.SizeVT(), MaxCheckpointBytes)
	}
	if _, _, err := cp.Verify(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}

	// One byte more is refused by the writer.
	if _, err := build(largest + 1); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("one byte over: got %v, want ErrMaxSizeExceeded", err)
	}
}

// TestAdoptCheckpoint checks that a state adopts only an owner-signed
// checkpoint that descends from the held one, and drops what it covers.
func TestAdoptCheckpoint(t *testing.T) {
	// Hold one operation from each of an owner and a writer.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	base, _ := newTestSOState(t, peers)
	writeTestOp(t, base, keys[0], "a")
	writeTestOp(t, base, keys[1], "b")

	// A writer cannot sign a checkpoint.
	next, err := base.BuildNextCheckpoint(mockSharedObjectID, keys[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.CloneVT().AdoptCheckpoint(mockSharedObjectID, next); err == nil {
		t.Fatal("adopted a checkpoint a writer signed")
	}

	// The owner's checkpoint covers both operations. A later operation
	// stays.
	state := base.CloneVT()
	next, err = state.BuildNextCheckpoint(mockSharedObjectID, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	later := writeTestOp(t, state, keys[1], "c")
	if err := state.AdoptCheckpoint(mockSharedObjectID, next); err != nil {
		t.Fatal(err)
	}
	if len(state.GetOps()) != 1 || !bytes.Equal(state.GetOps()[0].Hash(), later.Hash()) {
		t.Fatalf("adoption left %d operations; want only the later one", len(state.GetOps()))
	}
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}

	// The held checkpoint and the genesis below it are ignored.
	if err := state.AdoptCheckpoint(mockSharedObjectID, next); err != nil {
		t.Fatalf("re-adopting the held checkpoint: %v", err)
	}
	if err := state.AdoptCheckpoint(mockSharedObjectID, base.GetCheckpoint()); err != nil || !bytes.Equal(state.GetCheckpoint().Hash(), next.Hash()) {
		t.Fatalf("adopting a lower checkpoint replaced the held one: %v", err)
	}

	// A different checkpoint at the held height conflicts.
	fork := base.CloneVT()
	writeTestOp(t, fork, keys[0], "d")
	conflict, err := fork.BuildNextCheckpoint(mockSharedObjectID, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AdoptCheckpoint(mockSharedObjectID, conflict); err == nil {
		t.Fatal("adopted a conflicting checkpoint at the held height")
	}

	// A checkpoint one height up must follow the held one.
	stray, err := fork.CloneVT().BuildNextCheckpoint(mockSharedObjectID, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fork.AdoptCheckpoint(mockSharedObjectID, stray); err != nil {
		t.Fatal(err)
	}
	stray, err = fork.BuildNextCheckpoint(mockSharedObjectID, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AdoptCheckpoint(mockSharedObjectID, stray); err == nil {
		t.Fatal("adopted a checkpoint that does not follow the held one")
	}
}

// advanceTestCheckpoint signs and adopts, as the owner priv, a checkpoint
// covering every operation state holds.
func advanceTestCheckpoint(t *testing.T, state *SOState, priv crypto.PrivKey) {
	t.Helper()
	next, err := state.BuildNextCheckpoint(mockSharedObjectID, priv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.AdoptCheckpoint(mockSharedObjectID, next); err != nil {
		t.Fatal(err)
	}
}

// TestPendingByteLimitsPerAuthor checks that one author may fill pending
// operations up to MaxPeerPendingBytes exactly, that one byte more is refused
// with ErrPendingOperationsLimit while another author can still write, that
// Validate rejects an over-cap state while ValidateStored accepts it, and that
// adopting a checkpoint resets the author's pending budget.
func TestPendingByteLimitsPerAuthor(t *testing.T) {
	// Fill author 0 to just below MaxPeerPendingBytes.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	const tailRoom = 64 << 10
	nonce0, prev0 := fillAuthorPendingBytes(t, state, keys[0], 0, nil, MaxPeerPendingBytes-tailRoom)

	// One byte past MaxPeerPendingBytes is refused without mutating state.
	over := buildSizedTestOp(t, state, keys[0], nonce0+1, prev0, tailRoom+1)
	beforeOps := len(state.GetOps())
	if added, err := state.AddOperation(mockSharedObjectID, over); !errors.Is(err, ErrPendingOperationsLimit) || added {
		t.Fatalf("one byte over author cap: added %v, err %v; want ErrPendingOperationsLimit", added, err)
	}
	if len(state.GetOps()) != beforeOps {
		t.Fatalf("refused operation mutated Ops: got %d, want %d", len(state.GetOps()), beforeOps)
	}

	// Exact MaxPeerPendingBytes is accepted and validates.
	exact := buildSizedTestOp(t, state, keys[0], nonce0+1, prev0, tailRoom)
	if added, err := state.AddOperation(mockSharedObjectID, exact); err != nil || !added {
		t.Fatalf("exact author cap: added %v, err %v; want added=true, nil", added, err)
	}
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("Validate at exact author cap: %v", err)
	}
	if err := NewSOOperationVerifier(mockSharedObjectID).Validate(state); err != nil {
		t.Fatalf("verifier Validate at exact author cap: %v", err)
	}

	// Re-adding an already-held op stays idempotent even at the cap.
	if added, err := state.AddOperation(mockSharedObjectID, exact); err != nil || added {
		t.Fatalf("re-adding held op at author cap: added %v, err %v; want false, nil", added, err)
	}

	// Any further operation from author 0 is refused, while author 1 can write.
	extra0 := buildSizedTestOp(t, state, keys[0], nonce0+2, exact.Hash(), 1024)
	if _, err := state.AddOperation(mockSharedObjectID, extra0); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("extra op at author cap: err %v; want ErrPendingOperationsLimit", err)
	}
	writeTestOp(t, state, keys[1], "other author still has room")

	// Validate refuses a state whose Ops exceed MaxPeerPendingBytes, while
	// ValidateStored accepts it so pre-existing local Spaces still mount.
	overCap := state.CloneVT()
	overCap.Ops = insertOpSorted(overCap.Ops, extra0)
	if err := overCap.Validate(mockSharedObjectID); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("Validate over author cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if err := NewSOOperationVerifier(mockSharedObjectID).Validate(overCap); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("verifier Validate over author cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if err := overCap.ValidateStored(mockSharedObjectID); err != nil {
		t.Fatalf("ValidateStored over author cap: %v", err)
	}

	// Adopting a checkpoint covering the held ops resets the budget.
	advanceTestCheckpoint(t, state, keys[0])
	if len(state.GetOps()) != 0 {
		t.Fatalf("checkpoint left %d ops; want 0", len(state.GetOps()))
	}
	if added, err := state.AddOperation(mockSharedObjectID, extra0); err != nil || !added {
		t.Fatalf("post-checkpoint op: added %v, err %v; want true, nil", added, err)
	}
}

// TestPendingByteLimitsTotal checks that total pending operations across
// authors are capped at MaxPendingBytes, accepting the exact boundary,
// refusing one byte over even for a fresh author, rejecting oversize states
// during Validate while accepting them in ValidateStored, and resetting after
// a checkpoint.
func TestPendingByteLimitsTotal(t *testing.T) {
	// Fill three authors to MaxPeerPendingBytes and a fourth just shy of it,
	// leaving tailRoom before MaxPendingBytes for a fifth author with 0 bytes.
	peers := createMockPeers(t, 5)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	const tailRoom = 64 << 10
	for i := range 3 {
		fillAuthorPendingBytes(t, state, keys[i], 0, nil, MaxPeerPendingBytes)
	}
	fillAuthorPendingBytes(t, state, keys[3], 0, nil, MaxPeerPendingBytes-tailRoom)

	// Author 4 has zero pending bytes, yet one byte past MaxPendingBytes fails.
	over := buildSizedTestOp(t, state, keys[4], 1, nil, tailRoom+1)
	if added, err := state.AddOperation(mockSharedObjectID, over); !errors.Is(err, ErrPendingOperationsLimit) || added {
		t.Fatalf("one byte over total cap: added %v, err %v; want ErrPendingOperationsLimit", added, err)
	}

	// Reaching MaxPendingBytes exactly succeeds and validates.
	exact := buildSizedTestOp(t, state, keys[4], 1, nil, tailRoom)
	if added, err := state.AddOperation(mockSharedObjectID, exact); err != nil || !added {
		t.Fatalf("exact total cap: added %v, err %v; want added=true, nil", added, err)
	}
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("Validate at exact total cap: %v", err)
	}
	if err := NewSOOperationVerifier(mockSharedObjectID).Validate(state); err != nil {
		t.Fatalf("verifier Validate at exact total cap: %v", err)
	}

	// Any further operation from author 4 is refused by the total cap.
	extra := buildSizedTestOp(t, state, keys[4], 2, exact.Hash(), 1024)
	if _, err := state.AddOperation(mockSharedObjectID, extra); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("extra op at total cap: err %v; want ErrPendingOperationsLimit", err)
	}

	// Validate refuses a state whose total pending bytes exceed the cap, while
	// ValidateStored accepts it.
	overCap := state.CloneVT()
	overCap.Ops = insertOpSorted(overCap.Ops, extra)
	if err := overCap.Validate(mockSharedObjectID); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("Validate over total cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if err := NewSOOperationVerifier(mockSharedObjectID).Validate(overCap); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("verifier Validate over total cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if err := overCap.ValidateStored(mockSharedObjectID); err != nil {
		t.Fatalf("ValidateStored over total cap: %v", err)
	}

	// Adopting a checkpoint resets the total pending budget.
	advanceTestCheckpoint(t, state, keys[0])
	if len(state.GetOps()) != 0 {
		t.Fatalf("checkpoint left %d ops; want 0", len(state.GetOps()))
	}
	if added, err := state.AddOperation(mockSharedObjectID, extra); err != nil || !added {
		t.Fatalf("post-checkpoint op: added %v, err %v; want true, nil", added, err)
	}
}

// TestAddLocalOperationPendingByteLimit checks that SOHost.AddLocalOperation
// refuses a local write that would exceed MaxPeerPendingBytes with
// ErrPendingOperationsLimit without modifying the stored state, and accepts
// writes again after a checkpoint.
func TestAddLocalOperationPendingByteLimit(t *testing.T) {
	// Fill author 0 to MaxPeerPendingBytes and mount the state in a host.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	fillAuthorPendingBytes(t, state, keys[0], 0, nil, MaxPeerPendingBytes)
	host, current := newTestSOHost(t.Context(), state)
	le := logrus.New().WithField("test", t.Name())

	// Author 0's local write is refused with ErrPendingOperationsLimit.
	beforeOps := len((*current).GetOps())
	if _, _, err := host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], []byte("blocked")); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("AddLocalOperation over author cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if len((*current).GetOps()) != beforeOps {
		t.Fatalf("refused local write mutated stored Ops: got %d, want %d", len((*current).GetOps()), beforeOps)
	}

	// After a checkpoint drops the held ops, local writes succeed again.
	advanceTestCheckpoint(t, *current, keys[0])
	if _, _, err := host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], []byte("after checkpoint")); err != nil {
		t.Fatalf("AddLocalOperation after checkpoint: %v", err)
	}
}

// TestImportPeerSnapshotPendingByteLimits checks that peer snapshot merges
// through SOHost.ImportPeerSnapshot refuse incoming operations that would push
// pending bytes over MaxPeerPendingBytes or MaxPendingBytes without mutating
// the held state.
func TestImportPeerSnapshotPendingByteLimits(t *testing.T) {
	// Build a host with author 0 at MaxPeerPendingBytes.
	peers := createMockPeers(t, 5)
	keys := mustPrivKeys(t, peers)
	localPeerID, err := peer.IDFromPrivateKey(keys[0])
	if err != nil {
		t.Fatal(err)
	}
	state, _ := newTestSOState(t, peers)
	nonce0, prev0 := fillAuthorPendingBytes(t, state, keys[0], 0, nil, MaxPeerPendingBytes)
	host, current := newTestSOHost(t.Context(), state)
	beforeOps := len((*current).GetOps())

	// A peer snapshot carrying one more operation from author 0 is refused.
	overAuthor := state.CloneVT()
	extra0 := buildSizedTestOp(t, state, keys[0], nonce0+1, prev0, 1024)
	overAuthor.Ops = insertOpSorted(overAuthor.Ops, extra0)
	if err := host.ImportPeerSnapshot(t.Context(), overAuthor, nil, localPeerID, nil); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("ImportPeerSnapshot over author cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if len((*current).GetOps()) != beforeOps {
		t.Fatalf("refused peer snapshot mutated stored Ops: got %d, want %d", len((*current).GetOps()), beforeOps)
	}

	// Fill authors 1..3 so total pending bytes reach MaxPendingBytes, then
	// verify a peer snapshot carrying a fresh author 4 op is refused.
	for i := 1; i < 4; i++ {
		fillAuthorPendingBytes(t, *current, keys[i], 0, nil, MaxPeerPendingBytes)
	}
	beforeTotalOps := len((*current).GetOps())
	overTotal := (*current).CloneVT()
	extra4 := buildSizedTestOp(t, *current, keys[4], 1, nil, 1024)
	overTotal.Ops = insertOpSorted(overTotal.Ops, extra4)
	if err := host.ImportPeerSnapshot(t.Context(), overTotal, nil, localPeerID, nil); !errors.Is(err, ErrPendingOperationsLimit) {
		t.Fatalf("ImportPeerSnapshot over total cap: err %v; want ErrPendingOperationsLimit", err)
	}
	if len((*current).GetOps()) != beforeTotalOps {
		t.Fatalf("refused total-cap peer snapshot mutated stored Ops: got %d, want %d", len((*current).GetOps()), beforeTotalOps)
	}
}

// fillAuthorPendingBytes appends signed operations by priv to state whose
// encoded SizeVT sums to exact targetBytes, returning the last nonce and hash.
func fillAuthorPendingBytes(t *testing.T, state *SOState, priv crypto.PrivKey, startNonce uint64, prevHash []byte, targetBytes int) (uint64, []byte) {
	// Fill in chunks well below MaxInnerDataSize, leaving room for a final exact op.
	t.Helper()
	const chunkBytes = 512 << 10
	const minOpBytes = 1024
	nonce := startNonce
	prev := prevHash
	remaining := targetBytes
	for remaining > 0 {
		want := remaining
		if remaining > chunkBytes+minOpBytes {
			want = chunkBytes
		} else if remaining > chunkBytes {
			want = remaining - minOpBytes
		}
		nonce++
		op := buildSizedTestOp(t, state, priv, nonce, prev, want)
		if added, err := state.AddOperation(mockSharedObjectID, op); err != nil || !added {
			t.Fatalf("fillAuthorPendingBytes nonce %d (size %d, remaining %d): added %v, err %v", nonce, op.SizeVT(), remaining, added, err)
		}
		prev = op.Hash()
		remaining -= op.SizeVT()
	}
	return nonce, prev
}

// buildSizedTestOp signs an operation by priv at nonce/prevHash whose encoded
// SizeVT equals targetBytes.
func buildSizedTestOp(t *testing.T, state *SOState, priv crypto.PrivKey, nonce uint64, prevHash []byte, targetBytes int) *SOOperation {
	// Adjust the OpData payload length until the encoded SOOperation matches targetBytes.
	t.Helper()
	link := &SOOperationLink{
		Nonce:      nonce,
		PrevOpHash: prevHash,
		ConfigHash: state.GetConfig().GetConfigChainHash(),
		KeyEpoch:   state.CurrentKeyEpoch().GetEpoch(),
	}
	localID := NewSOOperationLocalID()
	dataLen := max(targetBytes-512, 0)
	for range 4 {
		op, err := BuildSOOperation(mockSharedObjectID, priv, make([]byte, dataLen), link, localID)
		if err != nil {
			t.Fatalf("BuildSOOperation(dataLen=%d): %v", dataLen, err)
		}
		diff := targetBytes - op.SizeVT()
		if diff == 0 {
			return op
		}
		dataLen += diff
	}
	t.Fatalf("failed to construct operation of exact size %d bytes", targetBytes)
	return nil
}

// insertOpSorted returns ops with op inserted in strict hash order.
func insertOpSorted(ops []*SOOperation, op *SOOperation) []*SOOperation {
	h := op.Hash()
	i, _ := slices.BinarySearchFunc(ops, h, func(a *SOOperation, b []byte) int {
		return bytes.Compare(a.Hash(), b)
	})
	return slices.Insert(slices.Clone(ops), i, op)
}
