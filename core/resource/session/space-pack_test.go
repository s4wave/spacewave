package resource_session_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/bstore"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_pack "github.com/s4wave/spacewave/core/sobject/pack"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// packExportStream collects the pack a Space exports.
type packExportStream struct {
	srpc.Stream
	// ctx is the call context.
	ctx context.Context
	// pack holds the exported archive.
	pack bytes.Buffer
}

// Context returns the call context.
func (s *packExportStream) Context() context.Context { return s.ctx }

// Send appends one chunk of the archive.
func (s *packExportStream) Send(resp *s4wave_space.ExportSneakernetPackResponse) error {
	_, _ = s.pack.Write(resp.GetChunk())
	return nil
}

// SendAndClose appends the last chunk.
func (s *packExportStream) SendAndClose(resp *s4wave_space.ExportSneakernetPackResponse) error {
	return s.Send(resp)
}

// packImportStream sends one archive to a Space as a single chunk.
type packImportStream struct {
	srpc.Stream
	// ctx is the call context.
	ctx context.Context
	// pack is the archive, or nil once sent.
	pack []byte
}

// Context returns the call context.
func (s *packImportStream) Context() context.Context { return s.ctx }

// Recv returns the archive, then io.EOF.
func (s *packImportStream) Recv() (*s4wave_space.ImportSneakernetPackRequest, error) {
	// Send the archive once.
	if s.pack == nil {
		return nil, io.EOF
	}
	req := &s4wave_space.ImportSneakernetPackRequest{Chunk: s.pack}
	s.pack = nil
	return req, nil
}

// RecvTo reads the next message into req.
func (s *packImportStream) RecvTo(req *s4wave_space.ImportSneakernetPackRequest) error {
	// Copy the message Recv returns.
	next, err := s.Recv()
	if err != nil {
		return err
	}
	req.Chunk = next.GetChunk()
	return nil
}

// extraBlockSource exports a Space's state with extra blocks in place of its
// own, as a pack from a peer that holds them would.
type extraBlockSource struct {
	// host holds the Space's signed state.
	host *sobject.SOHost
	// soID is the Space's shared object ID.
	soID string
	// refs and blocks are the exported blocks.
	refs   []*block.BlockRef
	blocks []*block.StoredBlock
}

// SharedObjectID returns the Space's ID.
func (s *extraBlockSource) SharedObjectID() string { return s.soID }

// GetSOState returns the Space's state.
func (s *extraBlockSource) GetSOState(ctx context.Context) (*sobject.SOState, error) {
	return s.host.GetHostState(ctx)
}

// ReadConfigChanges returns no changes, as the receiver holds them all.
func (s *extraBlockSource) ReadConfigChanges(context.Context, []byte) ([]*sobject.SOConfigChange, error) {
	return nil, nil
}

// StreamBlocks emits the extra blocks.
func (s *extraBlockSource) StreamBlocks(_ context.Context, _ string, emit func(*hash.Hash, *block.StoredBlock) error) error {
	for i, ref := range s.refs {
		if err := emit(ref.GetHash(), s.blocks[i]); err != nil {
			return err
		}
	}
	return nil
}

// mountPackSpace creates a local Space and returns its Resource and the shared
// object under it.
func mountPackSpace(t *testing.T) (*resource_space.SpaceResource, *provider_local.SharedObject) {
	// Create the Space in a new local account.
	t.Helper()
	ctx := t.Context()
	env := setupTestEnv(ctx, t)
	sessRef, _ := env.createSession(ctx, t)
	account := env.accessAccount(ctx, t, sessRef)
	env.createSpaceOnAccount(ctx, t, account, "Pack")

	// Mount it as the CLI does.
	res, release, err := env.buildSessionResource(ctx, t, sessRef).MountSpace(ctx, "pack-id")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Mount the shared object to reach what the Space stored.
	ref := sobject.NewSharedObjectRef("local", account.GetAccountID(), "pack-id", provider_local.SobjectBlockStoreID("pack-id"))
	so, releaseSO, err := account.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSO)
	return res, so.(*provider_local.SharedObject)
}

// writePackObject commits a World object with a leaf body and returns the leaf.
func writePackObject(ctx context.Context, t *testing.T, engine world.Engine, store bstore.BlockStore, key string) *block.BlockRef {
	// Store the leaf, then commit the object that names it.
	t.Helper()
	data, err := (&block_mock.Example{Msg: key}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	leaf, _, err := store.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{RootRef: leaf})
		world.ReleaseObjectState(obj)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// packBlocks returns the refs of the blocks in a pack by their encoded key.
func packBlocks(ctx context.Context, t *testing.T, pack []byte) map[string]struct{} {
	// Index every block key; the pack's metadata keys start with a zero byte.
	t.Helper()
	keys := make(map[string]struct{})
	err := packfile.ScanPack(ctx, bytes.NewReader(pack), uint64(len(pack)), 64<<20, func(key, _ []byte) error {
		if len(key) != 0 && key[0] != 0 {
			keys[string(key)] = struct{}{}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestExportPackHoldsPendingWorldPages checks that a pack exported right after
// a write holds the whole World, whose pages the engine still keeps in memory.
func TestExportPackHoldsPendingWorldPages(t *testing.T) {
	// Write an object and find the World root it produced.
	ctx := t.Context()
	res, so := mountPackSpace(t)
	store := so.GetBlockStore()
	leaf := writePackObject(ctx, t, res.GetWorldEngine(), store, "pack/object")
	var root *block.BlockRef
	err := res.GetWorldEngine().AccessWorldState(ctx, nil, func(cursor *bucket_lookup.Cursor) error {
		root = cursor.GetRef().GetRootRef().CloneVT()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Require the case under test: the store does not hold the root yet. An
	// existence check never asks peers, so P2P sync still starting cannot fail it.
	if found, err := store.GetBlockExists(ctx, root); err != nil || found {
		t.Fatalf("block store holds the World root = %v, %v, want it pending in the engine", found, err)
	}

	// Export before anything flushes the pages.
	strm := &packExportStream{ctx: ctx}
	if err := res.ExportSneakernetPack(&s4wave_space.ExportSneakernetPackRequest{}, strm); err != nil {
		t.Fatal(err)
	}
	keys := packBlocks(ctx, t, strm.pack.Bytes())
	for name, ref := range map[string]*block.BlockRef{"World root": root, "object body": leaf} {
		if _, ok := keys[string(packfile.BlockKey(ref.GetHash()))]; !ok {
			t.Errorf("pack of %d blocks lacks the %s", len(keys), name)
		}
	}

	// The export writes nothing, so the root is still pending.
	if found, err := store.GetBlockExists(ctx, root); err != nil || found {
		t.Fatalf("export stored the pending World root: %v, %v", found, err)
	}
}

// TestImportPackKeepsBlockRefs checks that a block imported from a pack reads
// back with the refs the pack recorded, so an importer can export it again. The
// store may not mark those refs as proven, since a collector would then free a
// child the pack left out. Only the trust-listed-refs switch marks them.
func TestImportPackKeepsBlockRefs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		trust bool
		want  block.RefsSource
	}{
		{"default", false, block.RefsListed},
		{"trust listed refs", true, block.RefsAsserted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Import a leaf and its parent into a new Space.
			previous := block.SetTrustListedRefs(tc.trust)
			t.Cleanup(func() { block.SetTrustListedRefs(previous) })
			ctx := t.Context()
			res, so := mountPackSpace(t)
			src, pack := buildLeafAndParentPack(ctx, t, so)
			if _, err := res.ImportSneakernetPack(&packImportStream{ctx: ctx, pack: pack}); err != nil {
				t.Fatal(err)
			}

			// Read both blocks back with their refs and source.
			store := so.GetBlockStore()
			for i, ref := range src.refs {
				stored, err := store.GetStoredBlock(ctx, ref)
				if err != nil || stored == nil {
					t.Fatalf("read imported block %d: %v, %v", i, stored, err)
				}
				if stored.RefsSource != tc.want || len(stored.Refs) != len(src.blocks[i].Refs) {
					t.Errorf("imported block %d reads %d %s refs, want %d %s", i, len(stored.Refs), stored.RefsSource, len(src.blocks[i].Refs), tc.want)
				}
			}

			// Walk the imported graph from the parent as an export does.
			var walked int
			err := block.WalkGraph(ctx, store, src.refs[1:], 0, func(*block.BlockRef, *block.StoredBlock) error {
				walked++
				return nil
			})
			if err != nil || walked != 2 {
				t.Fatalf("walked %d imported blocks: %v, want 2", walked, err)
			}
		})
	}
}

// buildLeafAndParentPack builds a pack for so with a leaf and a parent that
// names it, as a peer that stores both exports them.
func buildLeafAndParentPack(ctx context.Context, t *testing.T, so *provider_local.SharedObject) (*extraBlockSource, []byte) {
	// Name both blocks by their content.
	t.Helper()
	leaf := &block.StoredBlock{Data: []byte("imported leaf"), RefsSource: block.RefsListed}
	leafRef, err := block.BuildBlockRef(leaf.Data, nil)
	if err != nil {
		t.Fatal(err)
	}
	parent := &block.StoredBlock{Data: []byte("imported parent"), Refs: []*block.BlockRef{leafRef}, RefsSource: block.RefsListed}
	parentRef, err := block.BuildBlockRef(parent.Data, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Export them with the Space's own signed state.
	src := &extraBlockSource{
		host: so.GetSOHost(), soID: so.GetSharedObjectID(),
		refs:   []*block.BlockRef{leafRef, parentRef},
		blocks: []*block.StoredBlock{leaf, parent},
	}
	var pack bytes.Buffer
	if _, err := sobject_pack.ExportPack(ctx, src, sobject_pack.ExportOptions{}, &pack); err != nil {
		t.Fatal(err)
	}
	return src, pack.Bytes()
}
