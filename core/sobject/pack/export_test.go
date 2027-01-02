package pack

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// packSpaceID is the Space of the export tests.
const packSpaceID = "space-export"

// exportFixture is one Space at its genesis and after one config change.
type exportFixture struct {
	// owner is the Space owner's peer.
	owner peer.ID
	// genesis and next are the states before and after the change.
	genesis, next *sobject.SOState
	// lineage is the genesis change followed by the second change.
	lineage []*sobject.SOConfigChange
}

// newExportFixture creates a Space and adds a WRITER to it.
func newExportFixture(t *testing.T) *exportFixture {
	// Create the Space in a store of its own.
	t.Helper()
	ctx := t.Context()
	key, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	steps := block_transform.NewStepFactorySet()
	steps.AddStepFactory(transform_blockenc.NewStepFactory())
	genesis, change, err := sobject.BuildGenesisSOState(nil, steps, packSpaceID, key, []byte("genesis"))
	if err != nil {
		t.Fatal(err)
	}
	store := openStore(t, owner)
	if err := store.SeedState(genesis, change); err != nil {
		t.Fatal(err)
	}

	// Add a WRITER, which appends the second config change.
	writer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	config := genesis.GetConfig().CloneVT()
	config.Participants = append(config.Participants, &sobject.SOParticipantConfig{
		PeerId: writer.GetPeerID().String(),
		Role:   sobject.SOParticipantRole_SOParticipantRole_WRITER,
	})
	err = sobject.ChangeSOConfig(ctx, store.SOHost(), genesis, config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, key, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Read back the changed state and both changes.
	next, err := store.GetSOState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lineage, err := store.ReadConfigChanges(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(lineage) != 2 {
		t.Fatalf("lineage has %d changes, want 2", len(lineage))
	}
	return &exportFixture{owner: owner, genesis: genesis, next: next, lineage: lineage}
}

// openStore opens an empty pack store of packSpaceID for local.
func openStore(t *testing.T, local peer.ID) *FilePackStore {
	t.Helper()
	store, err := OpenFilePackStore(t.Context(), t.TempDir(), packSpaceID, local)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// TestExportPackDropsChangesPastState checks that a store holding a config
// change newer than its state, as a crash between the two writes leaves it,
// still exports a pack a receiver takes.
func TestExportPackDropsChangesPastState(t *testing.T) {
	// Leave the second change on disk beside the genesis state.
	f := newExportFixture(t)
	src := openStore(t, f.owner)
	if err := src.SeedState(f.genesis, f.lineage...); err != nil {
		t.Fatal(err)
	}

	// Export the store into a receiver that holds the genesis.
	dst := openStore(t, f.owner)
	if err := dst.SeedState(f.genesis, f.lineage[0]); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "space.swpack")
	exportToFile(t, src, ExportOptions{}, path)
	importFromFile(t, dst, path, packSpaceID)
}

// TestReadConfigChangesSinceNewest checks that a receiver at the newest config
// is sent no change.
func TestReadConfigChangesSinceNewest(t *testing.T) {
	// Hold both changes and their state.
	f := newExportFixture(t)
	store := openStore(t, f.owner)
	if err := store.SeedState(f.next, f.lineage...); err != nil {
		t.Fatal(err)
	}

	// Count the changes after each config and after an unknown one.
	for _, tc := range []struct {
		name  string
		since []byte
		want  int
	}{
		{"nothing", nil, 2},
		{"genesis", f.genesis.GetConfig().GetConfigChainHash(), 1},
		{"newest", f.next.GetConfig().GetConfigChainHash(), 0},
		{"unknown", bytes.Repeat([]byte{1}, 32), 2},
	} {
		changes, err := store.ReadConfigChanges(t.Context(), tc.since)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) != tc.want {
			t.Errorf("since %s: %d changes, want %d", tc.name, len(changes), tc.want)
		}
	}
}

// TestPackRefusesOverlappingEntries checks that an index naming the same bytes
// many times, which makes a small file cost unbounded reads, is refused.
func TestPackRefusesOverlappingEntries(t *testing.T) {
	// Write one config change and a manifest, then index the change many times.
	f := newExportFixture(t)
	change, err := f.lineage[1].MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := (&sobject.SOSneakernetPackManifest{Version: PackFormatVersion, SharedObjectId: packSpaceID}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	index := []*kvfile.IndexEntry{{Key: []byte(manifestKey), Offset: uint64(len(change)), Size: uint64(len(manifest))}}
	for i := range 4096 {
		index = append(index, &kvfile.IndexEntry{Key: fmt.Appendf(nil, "%s%020d", configChangePrefix, i), Size: uint64(len(change))})
	}
	var file bytes.Buffer
	file.Write(change)
	file.Write(manifest)
	if _, err := kvfile.WriteIndex(&file, index, uint64(file.Len())); err != nil {
		t.Fatal(err)
	}

	// Neither reader accepts it.
	dst := openStore(t, f.owner)
	for name, read := range map[string]func(context.Context) error{
		"inspect": func(ctx context.Context) error {
			_, err := InspectPack(ctx, bytes.NewReader(file.Bytes()), uint64(file.Len()))
			return err
		},
		"import": func(ctx context.Context) error {
			_, err := ImportPack(ctx, dst, bytes.NewReader(file.Bytes()), uint64(file.Len()), ImportOptions{})
			return err
		},
	} {
		if err := read(t.Context()); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Errorf("%s: err = %v, want an overlap refusal", name, err)
		}
	}
}
