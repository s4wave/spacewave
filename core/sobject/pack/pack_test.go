package pack

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// TestAirGappedBidirectionalPackSyncAndTamperRejection verifies two completely
// air-gapped Spacewave instances (zero network transports mounted) across:
//  1. Initial encrypted pack export/import.
//  2. Divergent offline edits on both peers.
//  3. Bidirectional incremental pack transfers (--since) converging to identical
//     blocks and signed operations.
//  4. 1-byte tampered-pack rejection leaving the receiver's accepted head intact.
func TestAirGappedBidirectionalPackSyncAndTamperRejection(t *testing.T) {
	ctx := t.Context()
	soID := "space-airgapped-1"

	// Generate two independent peer identities (no network transports).
	privA, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privB, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerA, err := peer.IDFromPrivateKey(privA)
	if err != nil {
		t.Fatal(err)
	}
	peerB, err := peer.IDFromPrivateKey(privB)
	if err != nil {
		t.Fatal(err)
	}

	// Create two completely separate filesystem stores for Peer A and Peer B.
	storeA, err := OpenFilePackStore(ctx, t.TempDir(), soID, peerA)
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := OpenFilePackStore(ctx, t.TempDir(), soID, peerB)
	if err != nil {
		t.Fatal(err)
	}

	// Peer A creates the Space, adds Peer B as a writer, and both start from that shared base.
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_blockenc.NewStepFactory())
	genesisState, genesisChange, err := sobject.BuildGenesisSOState(nil, sfs, soID, privA, []byte("genesis-world"))
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.SeedState(genesisState, genesisChange); err != nil {
		t.Fatal(err)
	}
	nextCfg := genesisState.GetConfig().CloneVT()
	nextCfg.Participants = append(nextCfg.Participants, &sobject.SOParticipantConfig{
		PeerId: peerB.String(),
		Role:   sobject.SOParticipantRole_SOParticipantRole_WRITER,
	})
	if err := sobject.ChangeSOConfig(ctx, storeA.SOHost(), genesisState, nextCfg, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, privA, nil, nil); err != nil {
		t.Fatal(err)
	}
	baseState, err := storeA.GetSOState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	baseChanges, err := storeA.ReadConfigChanges(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeB.SeedState(baseState.Clone(), baseChanges...); err != nil {
		t.Fatal(err)
	}

	// Helper to stage one encrypted block and commit one signed op on a store.
	stageAndOp := func(st *FilePackStore, signer crypto.PrivKey, nonce uint64, prevOpHash []byte, ulidStr string, payload []byte) (*hash.Hash, []byte) {
		t.Helper()
		h, err := hash.Sum(hash.HashType_HashType_SHA256, payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.StageBlock(ctx, block.NewBlockRef(h), &block.StoredBlock{Data: payload}); err != nil {
			t.Fatal(err)
		}
		cur, err := st.GetSOState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		op, err := sobject.BuildSOOperation(soID, signer, payload, &sobject.SOOperationLink{
			ConfigHash: cur.GetConfig().GetConfigChainHash(),
			Nonce:      nonce,
			PrevOpHash: prevOpHash,
		}, ulidStr)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SOHost().UpdateSOState(ctx, func(s *sobject.SOState) error {
			s.Ops = append(s.Ops, op)
			slices.SortFunc(s.Ops, func(a, b *sobject.SOOperation) int {
				return bytes.Compare(a.Hash(), b.Hash())
			})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return h, op.Hash()
	}

	// Step 1: Peer A authors block B1 + opA1 and exports pack1 to Peer B.
	hashB1, opHashA1 := stageAndOp(storeA, privA, 1, nil, "01arz3ndektsv4rrffq69g5fa1", []byte("encrypted-block-1-from-A"))
	packDir := t.TempDir()
	pack1Path := filepath.Join(packDir, "pack1.swpack")
	res1 := exportToFile(t, storeA, ExportOptions{}, pack1Path)
	if res1.Manifest.GetBlockCount() != 1 {
		t.Fatalf("pack1 blocks = %d, want 1", res1.Manifest.GetBlockCount())
	}
	imp1 := importFromFile(t, storeB, pack1Path, soID)
	if imp1.BlocksImported != 1 || !storeB.HasBlock(hashB1) {
		t.Fatalf("peerB failed to import pack1: %+v", imp1)
	}

	// Step 2: Divergent offline edits on both air-gapped peers.
	hashB2, _ := stageAndOp(storeA, privA, 2, opHashA1, "01arz3ndektsv4rrffq69g5fa2", []byte("encrypted-block-2-from-A"))
	hashB3, _ := stageAndOp(storeB, privB, 1, nil, "01arz3ndektsv4rrffq69g5fb1", []byte("encrypted-block-3-from-B"))

	// Step 3: Incremental export A -> B skipping B1, then incremental export B -> A skipping B1,B2.
	keyB1 := hex.EncodeToString(packfile.BlockKey(hashB1))
	keyB2 := hex.EncodeToString(packfile.BlockKey(hashB2))
	pack2Path := filepath.Join(packDir, "pack2-a-to-b.swpack")
	res2 := exportToFile(t, storeA, ExportOptions{SinceRef: "blocks:" + keyB1}, pack2Path)
	if res2.Manifest.GetBlockCount() != 1 {
		t.Fatalf("incremental pack2 blocks = %d, want 1 (only B2)", res2.Manifest.GetBlockCount())
	}
	importFromFile(t, storeB, pack2Path, soID)

	pack3Path := filepath.Join(packDir, "pack3-b-to-a.swpack")
	res3 := exportToFile(t, storeB, ExportOptions{SinceRef: "blocks:" + keyB1 + "," + keyB2}, pack3Path)
	if res3.Manifest.GetBlockCount() != 1 {
		t.Fatalf("incremental pack3 blocks = %d, want 1 (only B3)", res3.Manifest.GetBlockCount())
	}
	importFromFile(t, storeA, pack3Path, soID)

	// Confirm deterministic convergence on both peers (all 3 blocks and all 3 ops).
	for _, h := range []*hash.Hash{hashB1, hashB2, hashB3} {
		if !storeA.HasBlock(h) || !storeB.HasBlock(h) {
			t.Fatalf("peers did not converge on block %v", h)
		}
	}
	stateA, _ := storeA.GetSOState(ctx)
	stateB, _ := storeB.GetSOState(ctx)
	if len(stateA.GetOps()) != 3 || len(stateB.GetOps()) != 3 {
		t.Fatalf("op counts A=%d B=%d, want 3 each", len(stateA.GetOps()), len(stateB.GetOps()))
	}
	if !slices.Equal(opLocalIDs(soID, stateA), opLocalIDs(soID, stateB)) {
		t.Fatalf("diverged ops: A=%v B=%v", opLocalIDs(soID, stateA), opLocalIDs(soID, stateB))
	}

	// Step 4: Flip 1 byte in pack3 and verify ImportPack rejects it without moving Peer A's head.
	headBefore := bytes.Clone(stateA.GetConfig().GetConfigChainHash())
	opsBefore := len(stateA.GetOps())
	rawPack, err := os.ReadFile(pack3Path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(rawPack)
	tampered[len(tampered)/4] ^= 0x01
	if _, err := ImportPack(ctx, storeA, bytes.NewReader(tampered), uint64(len(tampered)), ImportOptions{ExpectedSpaceID: soID}); err == nil {
		t.Fatal("expected 1-byte tampered pack to be rejected")
	}
	stateAfter, _ := storeA.GetSOState(ctx)
	if !bytes.Equal(stateAfter.GetConfig().GetConfigChainHash(), headBefore) || len(stateAfter.GetOps()) != opsBefore {
		t.Fatal("tampered pack mutated receiver head or ops")
	}
}

func exportToFile(t *testing.T, src PackSource, opts ExportOptions, path string) *ExportResult {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExportPack(t.Context(), src, opts, f)
	if cerr := f.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatalf("ExportPack(%s): %v", path, err)
	}
	return res
}

func importFromFile(t *testing.T, dst PackTarget, path, spaceID string) *ImportResult {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	res, err := ImportPack(t.Context(), dst, f, uint64(info.Size()), ImportOptions{ExpectedSpaceID: spaceID})
	if err != nil {
		t.Fatalf("ImportPack(%s): %v", path, err)
	}
	return res
}

func opLocalIDs(soID string, state *sobject.SOState) []string {
	ids := make([]string, 0, len(state.GetOps()))
	for _, op := range state.GetOps() {
		inner, err := op.Verify(soID)
		if err == nil {
			ids = append(ids, inner.GetLocalId())
		}
	}
	slices.Sort(ids)
	return ids
}
