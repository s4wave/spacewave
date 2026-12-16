package world_block_test

import (
	"context"
	"io"
	"maps"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// TestReadObjectTypesBatchesLogReads seeds a Cayley KV World of 3000 objects
// in three interleaved types, with one object retyped and one deleted, copies
// it into packs on an S3 test bucket, and lists its types from cold pack
// stores with log read chunks of 256 and 2048 postings, the ratio of the old
// and new default. Each type alone and all types together list the same
// objects at both sizes, and the larger chunk takes fewer range requests.
func TestReadObjectTypesBatchesLogReads(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	head, objects, index := seedListWorld(t, ctx, le, 3000)
	typeIDs := []string{"list/a", "list/b", "list/c"}

	// List each type alone, then every type, at both chunk sizes.
	const small, large = 256, 2048
	var totals [2]int64
	for _, ids := range append([][]string{typeIDs}, [][]string{{"list/a"}, {"list/b"}, {"list/c"}}...) {
		smallObjs, smallReqs := listTypesCold(t, ctx, le, objects, index, head, small, ids)
		largeObjs, largeReqs := listTypesCold(t, ctx, le, objects, index, head, large, ids)
		if !maps.Equal(smallObjs, largeObjs) {
			t.Fatalf("types %v: chunk %d listed %d objects, chunk %d listed %d, or their types differ", ids, small, len(smallObjs), large, len(largeObjs))
		}
		t.Logf("types %v: %d objects, range requests %d at chunk %d, %d at chunk %d", ids, len(smallObjs), smallReqs, small, largeReqs, large)
		if len(ids) == len(typeIDs) {
			checkListedTypes(t, smallObjs)
			totals = [2]int64{smallReqs, largeReqs}
		}
	}
	if totals[1] >= totals[0] {
		t.Fatalf("listing every type took %d range requests at chunk %d, want fewer than %d at chunk %d", totals[1], large, totals[0], small)
	}
}

// listObjectKey returns the key of seeded object i.
func listObjectKey(i int) string {
	return "list/object/" + strconv.Itoa(i)
}

// seedListWorld writes a Cayley KV World of n objects typed list/a, list/b
// and list/c in turn, retypes object 0 to list/c and deletes object 1, then
// copies the World into packs on an S3 test bucket. It returns the World's
// head, the bucket and the packs' index.
func seedListWorld(t *testing.T, ctx context.Context, le *logrus.Entry, n int) (*bucket.ObjectRef, block_store_s3.ObjectStore, *store_kvtx_inmem.Store) {
	t.Helper()

	// Write an empty World root.
	tbed, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tbed.Release)
	ocs, err := tbed.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ocs.Release)
	btx, bcs := ocs.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV, false), true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	ocs.SetRootRef(rootRef)

	// Write the typed objects, then leave a deleted type quad and a deleted
	// object behind.
	eng, err := world_block.NewEngine(ctx, le, ocs, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	types := []string{"list/a", "list/b", "list/c"}
	for start := 0; start < n; start += 1000 {
		err := seedWorldTx(ctx, eng, func(ws world.WorldState) error {
			for i := start; i < min(start+1000, n); i++ {
				obj, err := ws.CreateObject(ctx, listObjectKey(i), nil)
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if err := world_types.SetObjectType(ctx, ws, listObjectKey(i), types[i%len(types)]); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err = seedWorldTx(ctx, eng, func(ws world.WorldState) error {
		if err := world_types.SetObjectType(ctx, ws, listObjectKey(0), "list/c"); err != nil {
			return err
		}
		_, err := ws.DeleteObject(ctx, listObjectKey(1))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	head := eng.GetRootRef()

	// Copy every block the head reaches into packs.
	_, objects := s3test.New(t)
	index := store_kvtx_inmem.NewStore()
	writer := block_store_s3.NewPackStore(le, objects, s3test.BucketName, "world/", &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      index,
		SoleWriter: true,
	})
	defer writer.Close()
	_, err = packcopy.Copy(ctx, &packcopy.Options{
		Roots:   []*block.BlockRef{head.GetRootRef()},
		Target:  writer,
		Sources: []packcopy.Source{tbed.Volume},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes: func(ref *block.BlockRef, reason string) error {
			return errors.Errorf("seed hole %s %s", ref.MarshalString(), reason)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return head, objects, index
}

// listTypesCold lists typeIDs from a new pack store over objects with a log
// read chunk of size postings, and returns the listed objects and the
// requests the listing sent to objects.
func listTypesCold(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	objects block_store_s3.ObjectStore,
	index *store_kvtx_inmem.Store,
	head *bucket.ObjectRef,
	size int,
	typeIDs []string,
) (map[string]string, int64) {
	t.Helper()
	world_block.SetTypeListBatchSize(t, size)

	// Open the World on a cold pack store, as the copy's source reads it.
	counter := &requestCounter{ObjectStore: objects}
	store := block_store_s3.NewPackStore(le, counter, s3test.BucketName, "world/", &block_store_s3.PackStoreOptions{
		KeepPacks:     true,
		Index:         index,
		ReadOnlyIndex: true,
		SoleWriter:    true,
		ExactReads:    true,
	})
	defer store.Close()
	eng, err := world_block.OpenSnapshot(ctx, le, store, head)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	tx, err := eng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Count only the listing's requests.
	reader, ok := tx.(interface {
		ReadObjectTypes(context.Context, []string, func(world_block.ObjectTypeProgress)) (map[string]string, []string, error)
	})
	if !ok {
		t.Fatalf("snapshot tx %T does not list object types", tx)
	}
	opened := counter.requests.Load()
	objs, failed, err := reader.ReadObjectTypes(ctx, typeIDs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 0 {
		t.Fatalf("types %v failed", failed)
	}
	return objs, counter.requests.Load() - opened
}

// checkListedTypes checks the objects listed for every type of a World
// seedListWorld wrote.
func checkListedTypes(t *testing.T, objs map[string]string) {
	t.Helper()
	types := []string{"list/a", "list/b", "list/c"}
	if len(objs) != 2999 {
		t.Fatalf("listed %d objects, want 2999", len(objs))
	}
	if typ, ok := objs[listObjectKey(1)]; ok {
		t.Fatalf("deleted object listed as %q", typ)
	}
	if got := objs[listObjectKey(0)]; got != "list/c" {
		t.Fatalf("retyped object listed as %q, want list/c", got)
	}
	for i := 2; i < 3000; i++ {
		if got, want := objs[listObjectKey(i)], types[i%len(types)]; got != want {
			t.Fatalf("object %d listed as %q, want %q", i, got, want)
		}
	}
}

// requestCounter counts the reads sent to an object store.
type requestCounter struct {
	block_store_s3.ObjectStore
	// requests counts GetObject and GetObjectRange calls.
	requests atomic.Int64
}

// GetObject counts and reads a whole object.
func (c *requestCounter) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	c.requests.Add(1)
	return c.ObjectStore.GetObject(ctx, bucket, key)
}

// GetObjectRange counts and reads a range of an object.
func (c *requestCounter) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	c.requests.Add(1)
	return c.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
}
