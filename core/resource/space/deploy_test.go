package resource_space

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6/memfs"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_deploy "github.com/s4wave/spacewave/sdk/deploy"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

func TestCopyBlockDAGWithTransformCopiesNestedUnixFSDirents(t *testing.T) {
	// Prepare a manifest containing a nested UnixFS entrypoint.
	ctx, entrypoint, src, rootRef := createTestManifestStore(t)

	// Copy the manifest DAG into an empty destination store.
	dest := block_mock.NewMockStore(0)
	if err := copyBlockDAGWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, src, dest, nil); err != nil {
		t.Fatal(err)
	}

	// Verify the copied manifest retains its nested entrypoint.
	assertManifestEntrypointExists(t, ctx, dest, rootRef, entrypoint)
}

func TestCopyBlockDAGWithTransformTraversesExistingBlocks(t *testing.T) {
	// Prepare a manifest whose root is already in the destination.
	ctx, entrypoint, src, rootRef := createTestManifestStore(t)

	// Read the manifest root block for the prefilled destination.
	rootData, found, err := src.GetBlock(ctx, rootRef)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("root block not found")
	}

	// Store only the manifest root in the destination.
	dest := block_mock.NewMockStore(0)
	if _, _, err := dest.PutBlock(ctx, rootData, nil); err != nil {
		t.Fatal(err)
	}

	// Copy the manifest children through the existing destination root.
	if err := copyBlockDAGWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, src, dest, nil); err != nil {
		t.Fatal(err)
	}

	// Verify traversal copied the nested manifest entrypoint.
	assertManifestEntrypointExists(t, ctx, dest, rootRef, entrypoint)
}

// TestCopyBlockDAGReadsOnlyMissingBlocks checks that installing a manifest
// into a Space reads from the source only the blocks the Space lacks: a
// repeat install reads none, and a Space holding the root reads only the
// blocks below it.
func TestCopyBlockDAGReadsOnlyMissingBlocks(t *testing.T) {
	// Copy a whole manifest into an empty destination, counting source reads.
	ctx, entrypoint, src, rootRef := createTestManifestStore(t)
	counted := &readCountStore{StoreOps: src}
	dest := block_mock.NewMockStore(0)
	if err := copyBlockDAGWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, counted, dest, nil); err != nil {
		t.Fatal(err)
	}
	total := counted.reads
	if total < 2 {
		t.Fatalf("full copy read %d blocks, want the root and its children", total)
	}
	assertManifestEntrypointExists(t, ctx, dest, rootRef, entrypoint)

	// Copy again into the same destination: every block is present.
	counted.reads = 0
	if err := copyBlockDAGWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, counted, dest, nil); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 0 {
		t.Fatalf("repeat copy read %d source blocks, want 0", counted.reads)
	}

	// Copy into a destination holding only the root: every other block is
	// read once, and the root is not read.
	rootData, found, err := src.GetBlock(ctx, rootRef)
	if err != nil || !found {
		t.Fatalf("root block: found %v, error %v", found, err)
	}
	partial := block_mock.NewMockStore(0)
	if _, _, err := partial.PutBlock(ctx, rootData, nil); err != nil {
		t.Fatal(err)
	}
	counted.reads = 0
	if err := copyBlockDAGWithTransform(ctx, rootRef, bldr_manifest.NewManifestBlock, counted, partial, nil); err != nil {
		t.Fatal(err)
	}
	if counted.reads != total-1 {
		t.Fatalf("copy over a held root read %d source blocks, want %d", counted.reads, total-1)
	}
	assertManifestEntrypointExists(t, ctx, partial, rootRef, entrypoint)
}

// readCountStore counts the blocks read from a source store.
type readCountStore struct {
	block.StoreOps
	// reads counts the GetBlock calls.
	reads int
}

// GetBlock counts the read and reads the block from the wrapped store.
func (s *readCountStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	s.reads++
	return s.StoreOps.GetBlock(ctx, ref)
}

func createTestManifestStore(t *testing.T) (
	context.Context,
	string,
	block.StoreOps,
	*block.BlockRef,
) {
	// Prepare the manifest entrypoint identity and source context.
	t.Helper()
	ctx := context.Background()
	entrypoint := "plugin.js"

	// Create the entrypoint file in an in-memory distribution filesystem.
	distFS := memfs.New()
	f, err := distFS.Create(entrypoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("console.log('ok')\n")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Persist the manifest and its distribution files in the source block store.
	src := block_mock.NewMockStore(0)
	tx, cursor := block.NewTransaction(src, nil, nil, nil)
	meta := bldr_manifest.NewManifestMeta("test-plugin", bldr_manifest.BuildType_DEV, "web/js", 1)
	if err := bldr_manifest.CreateManifestWithBilly(ctx, cursor, bldr_manifest.NewManifest(meta, entrypoint), distFS, nil, timestamppb.Now()); err != nil {
		t.Fatal(err)
	}
	rootRef, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	return ctx, entrypoint, src, rootRef
}

func assertManifestEntrypointExists(
	t *testing.T,
	ctx context.Context,
	dest block.StoreOps,
	rootRef *block.BlockRef,
	entrypoint string,
) {
	// Open the copied manifest through its destination bucket reference.
	t.Helper()
	objRef := &bucket.ObjectRef{BucketId: "dest", RootRef: rootRef}
	bls := bucket_lookup.NewCursor(
		ctx,
		nil,
		logrus.NewEntry(logrus.New()),
		nil,
		dest,
		nil,
		objRef,
		&bucket.BucketOpArgs{BucketId: "dest"},
		nil,
	)
	defer bls.Release()

	// Verify the copied distribution resolves the manifest entrypoint.
	err := bldr_manifest.AccessManifest(ctx, logrus.NewEntry(logrus.New()), bls, func(
		ctx context.Context,
		bls *bucket_lookup.Cursor,
		bcs *block.Cursor,
		manifest *bldr_manifest.Manifest,
		distFS *unixfs.FSHandle,
		assetsFS *unixfs.FSHandle,
	) error {
		_, _, err := distFS.LookupPath(ctx, manifest.GetEntrypoint())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func testDeployManifestRef(id, platform string, rev uint64, hashByte byte) *bldr_manifest.ManifestRef {
	meta := &bldr_manifest.ManifestMeta{ManifestId: id, BuildType: "production", PlatformId: platform, Rev: rev}
	root := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, []byte{hashByte}))
	return bldr_manifest.NewManifestRef(meta, &bucket.ObjectRef{RootRef: root})
}

func TestValidateManifestSetRejectsMixedIDsAndDuplicatePlatforms(t *testing.T) {
	if _, err := validateManifestSet([]*bldr_manifest.ManifestRef{
		testDeployManifestRef("gizmo-core", "js", 1, 1),
		testDeployManifestRef("other", "desktop/darwin/arm64", 1, 2),
	}); err == nil {
		t.Fatal("mixed manifest IDs accepted")
	}
	if _, err := validateManifestSet([]*bldr_manifest.ManifestRef{
		testDeployManifestRef("gizmo-core", "js", 1, 1),
		testDeployManifestRef("gizmo-core", "js", 2, 2),
	}); err == nil {
		t.Fatal("duplicate platform accepted")
	}
}

type deployTestSource struct {
	block.StoreOps
	data []byte
}

func (s *deployTestSource) GetBlock(context.Context, *block.BlockRef) ([]byte, bool, error) {
	return s.data, true, nil
}

func TestValidateBlockResponseRefRejectsMismatch(t *testing.T) {
	want := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, []byte("want")))
	got := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, []byte("got")))
	if err := validateBlockResponseRef(want, got); err == nil {
		t.Fatal("mismatched response ref accepted")
	}
	if err := validateBlockResponseRef(want, want); err != nil {
		t.Fatal(err)
	}
}

func TestCopyBlockRejectsStoredHashMismatch(t *testing.T) {
	// Prepare source bytes whose hash differs from the requested block reference.
	ctx := context.Background()
	data := []byte("content")
	requested := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, []byte("requested")))
	dest := block_mock.NewMockStore(0)
	src := &deployTestSource{StoreOps: block_mock.NewMockStore(0), data: data}

	// Verify manifest block copying rejects the stored hash mismatch.
	if err := copyBlockWithTransform(ctx, requested, nil, src, dest, nil, make(map[string]bool)); err == nil {
		t.Fatal("stored hash mismatch accepted")
	}
}

func TestValidateCopiedManifestRejectsMetadataMismatchAndCancellation(t *testing.T) {
	// Persist a manifest block for metadata and cancellation validation.
	ctx := context.Background()
	meta := &bldr_manifest.ManifestMeta{ManifestId: "gizmo-core", BuildType: "production", PlatformId: "js", Rev: 1}
	data, err := bldr_manifest.NewManifest(meta, "entrypoint").MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	dest := block_mock.NewMockStore(0)
	if _, _, err := dest.PutBlock(ctx, data, &block.PutOpts{ForceBlockRef: ref}); err != nil {
		t.Fatal(err)
	}

	// Verify copied-manifest validation rejects altered metadata.
	wrongMeta := meta.CloneVT()
	wrongMeta.Rev = 2
	if err := validateCopiedManifest(ctx, dest, ref, wrongMeta, nil); err == nil {
		t.Fatal("metadata mismatch accepted")
	}

	// Verify copied-manifest validation respects cancellation.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := validateCopiedManifest(cancelled, dest, ref, meta, nil); err == nil {
		t.Fatal("cancelled copied-manifest validation succeeded")
	}
}

// deployTestStream answers every block request with fixed bytes.
type deployTestStream struct {
	s4wave_space.SRPCSpaceResourceService_DeployManifestsStream
	// data is the bytes each response carries.
	data []byte
	// ref is the last requested ref.
	ref *block.BlockRef
}

func (s *deployTestStream) Send(msg *s4wave_deploy.DeployManifestsMessage) error {
	s.ref = msg.GetBlockRequest().GetRef()
	return nil
}

func (s *deployTestStream) Recv() (*s4wave_deploy.DeployManifestsMessage, error) {
	return &s4wave_deploy.DeployManifestsMessage{
		Body: &s4wave_deploy.DeployManifestsMessage_BlockResponse{
			BlockResponse: &s4wave_deploy.BlockResponse{Ref: s.ref, Data: s.data},
		},
	}, nil
}

func TestStreamStoreRejectsWrongBytes(t *testing.T) {
	// The deploying client answers with bytes that do not hash to the ref.
	ref, err := block.BuildBlockRef([]byte("manifest"), nil)
	if err != nil {
		t.Fatal(err)
	}
	src := &streamStoreOps{strm: &deployTestStream{data: []byte("other")}}
	if _, _, err := src.GetBlock(context.Background(), ref); !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("stream read of wrong bytes: %v, want ErrBlockCorrupt", err)
	}
}
