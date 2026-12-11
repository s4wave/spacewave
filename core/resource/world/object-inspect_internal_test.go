//go:build !js

package resource_world

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// createBlobObject creates an object whose root is a blob of size random
// bytes, chunked across several blocks, and returns its root ref.
func createBlobObject(ctx context.Context, t *testing.T, ws world.WorldState, key string, size int) *bucket.ObjectRef {
	// Generate random content so no chunk deduplicates.
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}

	// Write the blob as the object's root.
	obj, ref, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
		return err
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// rootChildRefs returns the child refs the object's root block names.
func rootChildRefs(ctx context.Context, t *testing.T, ws world.WorldState, ref *bucket.ObjectRef) []*block.BlockRef {
	// Read and scan the root block through the object's transform.
	var refs []*block.BlockRef
	err := ws.AccessWorldState(ctx, ref, func(cursor *bucket_lookup.Cursor) error {
		data, found, err := cursor.GetRawBucket().GetBlock(ctx, ref.GetRootRef())
		if err != nil || !found {
			return errors.Join(err, errors.New("root block not found"))
		}
		hits, _, err := refscan.Read(cursor.GetTransformer(), data)
		refs = refscan.HitRefs(hits)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) < 2 {
		t.Fatalf("expected a chunked blob root, got %d child refs", len(refs))
	}
	return refs
}

// TestInspectObjectStorageIntact checks that a fully stored object reports
// every block stored and nothing missing.
func TestInspectObjectStorageIntact(t *testing.T) {
	// Create a chunked blob object.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	createBlobObject(ctx, t, tb.WorldState, "obj/intact", 3*blob.DefChunkingMaxSize)

	// Inspect the object and expect a complete local copy.
	resp, err := inspectObjectStorage(ctx, tb.WorldState, "obj/intact", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetStoredBlocks() < 3 || resp.GetStoredBytes() == 0 {
		t.Fatalf("expected several stored blocks, got %v", resp)
	}
	if resp.GetMissingCount() != 0 || len(resp.GetMissingRefs()) != 0 {
		t.Fatalf("expected no missing blocks, got %v", resp)
	}
	if !resp.GetOfflineComplete() || resp.GetTruncated() {
		t.Fatalf("expected a complete, untruncated walk, got %v", resp)
	}

	// Inspect absent and empty keys and expect errors.
	if _, err := inspectObjectStorage(ctx, tb.WorldState, "obj/absent", 0, false); !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("expected ErrObjectNotFound, got %v", err)
	}
	if _, err := inspectObjectStorage(ctx, tb.WorldState, "", 0, false); !errors.Is(err, world.ErrEmptyObjectKey) {
		t.Fatalf("expected ErrEmptyObjectKey, got %v", err)
	}
}

// TestInspectObjectStorageHoles checks that a block removed from local
// storage is counted and sampled as missing.
func TestInspectObjectStorageHoles(t *testing.T) {
	// Create a chunked blob object and find one of its chunks.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ref := createBlobObject(ctx, t, tb.WorldState, "obj/holes", 3*blob.DefChunkingMaxSize)
	children := rootChildRefs(ctx, t, tb.WorldState, ref)
	hole := children[len(children)-1]

	// Remove the chunk from local storage.
	if err := tb.Volume.RmBlock(ctx, hole); err != nil {
		t.Fatal(err)
	}

	// Inspect the object and expect the removed chunk reported missing.
	resp, err := inspectObjectStorage(ctx, tb.WorldState, "obj/holes", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetMissingCount() != 1 || len(resp.GetMissingRefs()) != 1 {
		t.Fatalf("expected one missing block, got %v", resp)
	}
	if resp.GetMissingRefs()[0] != hole.MarshalString() {
		t.Fatalf("expected missing ref %s, got %s", hole.MarshalString(), resp.GetMissingRefs()[0])
	}
	if resp.GetOfflineComplete() || resp.GetTruncated() {
		t.Fatalf("expected an incomplete, untruncated walk, got %v", resp)
	}
}

// TestInspectObjectStorageTruncated checks that the block cap stops the walk
// and marks the report truncated and incomplete.
func TestInspectObjectStorageTruncated(t *testing.T) {
	// Create a chunked blob object.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	createBlobObject(ctx, t, tb.WorldState, "obj/large", 3*blob.DefChunkingMaxSize)

	// Inspect with a cap below the object's block count.
	resp, err := inspectObjectStorage(ctx, tb.WorldState, "obj/large", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.GetTruncated() || resp.GetOfflineComplete() {
		t.Fatalf("expected a truncated, incomplete walk, got %v", resp)
	}
	if resp.GetStoredBlocks() != 2 || resp.GetMissingCount() != 0 {
		t.Fatalf("expected exactly two stored blocks, got %v", resp)
	}
}
