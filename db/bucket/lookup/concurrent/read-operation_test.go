package lookup_concurrent

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	"github.com/sirupsen/logrus"
)

// TestReadOperationReleasesLocalTransaction checks the native scope boundary.
func TestReadOperationReleasesLocalTransaction(t *testing.T) {
	// Build a kvtx block store holding one retained block.
	ctx := t.Context()
	blocks := block_store_kvtx.NewKVTxBlock(
		store_kvkey.NewDefaultKVKey(),
		hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]()), 0,
	)
	ref, _, err := blocks.PutBlock(ctx, []byte("retained"), nil)
	if err != nil {
		t.Fatal(err)
	}
	conf := &bucket.Config{Id: "scoped-lookup"}
	controller := NewLookupController(logrus.NewEntry(logrus.New()), nil, &Config{
		BucketConf:       conf,
		PutBlockBehavior: PutBlockBehavior_PutBlockBehavior_ALL,
	})
	controller.PushBucketHandles(ctx, []bucket.BucketHandle{bucket.NewBucketHandle(
		conf.Id, &readScopeBucket{StoreOps: blocks, conf: conf},
	)})

	// A real native transaction serves repeated lookups until the scope closes.
	scoped, release, err := controller.BeginReadOperation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for range 2 {
		data, found, err := scoped.LookupBlock(ctx, ref)
		if err != nil || !found || string(data) != "retained" {
			t.Fatalf("scoped lookup: data=%q found=%t err=%v", data, found, err)
		}
	}
	if _, _, err := scoped.PutBlock(ctx, []byte("blocked"), nil); err != block_store.ErrReadOnly {
		t.Fatalf("scoped write: %v", err)
	}
	release()
	if _, _, err := scoped.LookupBlock(ctx, ref); err != block_store_kvtx.ErrReadOperationClosed {
		t.Fatalf("lookup after scope release: %v", err)
	}

	// Closing the read transaction leaves the original lookup writable.
	refs, _, err := controller.PutBlock(ctx, []byte("after"), nil)
	if err != nil || len(refs) != 1 {
		t.Fatalf("write after scope release: refs=%v err=%v", refs, err)
	}
	data, found, err := controller.LookupBlock(ctx, refs[0].RootRef)
	if err != nil || !found || string(data) != "after" {
		t.Fatalf("original lookup: data=%q found=%t err=%v", data, found, err)
	}
}

// blockingReadBucket blocks GetBlock until ctx is canceled, recording ctx.Err().
type blockingReadBucket struct {
	block.NopStoreOps
	conf     *bucket.Config
	canceled chan error
}

func (b *blockingReadBucket) GetBlock(ctx context.Context, _ *block.BlockRef) ([]byte, bool, error) {
	<-ctx.Done()
	b.canceled <- ctx.Err()
	return nil, false, ctx.Err()
}

func (b *blockingReadBucket) GetStoredBlock(ctx context.Context, _ *block.BlockRef) (*block.StoredBlock, error) {
	<-ctx.Done()
	b.canceled <- ctx.Err()
	return nil, ctx.Err()
}

// TestLookupBlockCancelsLosingReader verifies that a concurrent hit cancels
// slower bucket readers and is not overwritten by their cancellation error.
func TestLookupBlockCancelsLosingReader(t *testing.T) {
	ctx := t.Context()
	fast := block_store_kvtx.NewKVTxBlock(
		store_kvkey.NewDefaultKVKey(),
		hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]()), 0,
	)
	ref, _, err := fast.PutBlock(ctx, []byte("hit"), nil)
	if err != nil {
		t.Fatal(err)
	}

	conf := &bucket.Config{Id: "cancel-lookup"}
	slow := &blockingReadBucket{conf: conf, canceled: make(chan error, 1)}
	controller := NewLookupController(logrus.NewEntry(logrus.New()), nil, &Config{
		BucketConf: conf,
	})
	controller.PushBucketHandles(ctx, []bucket.BucketHandle{
		bucket.NewBucketHandle("fast", &readScopeBucket{StoreOps: fast, conf: conf}),
		bucket.NewBucketHandle("slow", &readScopeBucket{StoreOps: slow, conf: conf}),
	})

	data, found, err := controller.LookupBlock(ctx, ref)
	if err != nil || !found || string(data) != "hit" {
		t.Fatalf("LookupBlock: data=%q found=%t err=%v", data, found, err)
	}
	select {
	case cerr := <-slow.canceled:
		if cerr != context.Canceled {
			t.Fatalf("losing reader err=%v want=%v", cerr, context.Canceled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("losing reader did not observe cancellation")
	}
}
