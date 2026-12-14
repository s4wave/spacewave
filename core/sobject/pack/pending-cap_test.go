package pack

import (
	"bytes"
	"crypto/rand"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestPackImportReportsCappedPrefix checks a sneakernet pack whose author
// wrote 5 MiB offline, above MaxPeerPendingBytes. The receiver takes the
// author's longest nonce prefix within the cap, and the import result
// reports the operations it took, below the manifest's OpCount, so the
// refusal is not silent. The exporter keeps every write for a later pack.
func TestPackImportReportsCappedPrefix(t *testing.T) {
	// Seed the writer, add the receiver as a participant, and seed it.
	ctx := t.Context()
	const soID = "space-pack-cap"
	privA, privB := mustPackKey(t), mustPackKey(t)
	storeA, err := OpenFilePackStore(ctx, t.TempDir(), soID, mustPackPeer(t, privA))
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := OpenFilePackStore(ctx, t.TempDir(), soID, mustPackPeer(t, privB))
	if err != nil {
		t.Fatal(err)
	}
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_blockenc.NewStepFactory())
	genesis, change, err := sobject.BuildGenesisSOState(nil, sfs, soID, privA, []byte("genesis-world"))
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.SeedState(genesis, change); err != nil {
		t.Fatal(err)
	}
	nextCfg := genesis.GetConfig().CloneVT()
	nextCfg.Participants = append(nextCfg.Participants, &sobject.SOParticipantConfig{
		PeerId: mustPackPeer(t, privB).String(),
		Role:   sobject.SOParticipantRole_SOParticipantRole_WRITER,
	})
	if err := sobject.ChangeSOConfig(ctx, storeA.SOHost(), genesis, nextCfg, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, privA, nil, nil); err != nil {
		t.Fatal(err)
	}
	base, err := storeA.GetSOState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := storeA.ReadConfigChanges(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeB.SeedState(base.Clone(), changes...); err != nil {
		t.Fatal(err)
	}

	// The writer keeps 5 MiB of unordered writes.
	const writes, size = 640, 8 << 10
	if err := storeA.SOHost().UpdateSOState(ctx, func(state *sobject.SOState) error {
		set, err := state.OperationSet(soID)
		if err != nil {
			return err
		}
		link := state.NextOperationLink(set, mustPackPeer(t, privA).String())
		for i := range writes {
			op, err := sobject.BuildSOOperation(soID, privA, bytes.Repeat([]byte{byte(i)}, size), link, sobject.NewSOOperationLocalID())
			if err != nil {
				return err
			}
			if _, err := state.AddAcceptedOperation(soID, op); err != nil {
				return err
			}
			link = &sobject.SOOperationLink{
				Nonce: link.Nonce + 1, PrevOpHash: op.Hash(),
				ConfigHash: link.ConfigHash, KeyEpoch: link.KeyEpoch,
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Carry a pack to the receiver.
	path := filepath.Join(t.TempDir(), "a.swpack")
	exported := exportToFile(t, storeA, ExportOptions{}, path)
	if got := exported.Manifest.GetOpCount(); got != writes {
		t.Fatalf("pack carries %d operations, want %d", got, writes)
	}
	res := importFromFile(t, storeB, path, soID)

	// The result reports the capped prefix the receiver holds.
	held, err := storeB.GetSOState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var heldBytes int
	for _, op := range held.GetOps() {
		heldBytes += op.SizeVT()
	}
	if res.OpsInState == 0 || res.OpsInState >= writes || res.OpsInState != uint64(len(held.GetOps())) {
		t.Fatalf("import reports %d operations, receiver holds %d of %d", res.OpsInState, len(held.GetOps()), writes)
	}
	if heldBytes > sobject.MaxPeerPendingBytes {
		t.Fatalf("receiver holds %d pending bytes of the writer, over %d", heldBytes, sobject.MaxPeerPendingBytes)
	}
	writer, err := storeA.GetSOState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(writer.GetOps()); n != writes {
		t.Fatalf("writer holds %d operations after export, want %d", n, writes)
	}
}

// mustPackKey generates an Ed25519 participant key.
func mustPackKey(t *testing.T) crypto.PrivKey {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// mustPackPeer returns the peer ID of priv.
func mustPackPeer(t *testing.T, priv crypto.PrivKey) peer.ID {
	t.Helper()
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
