package lookup_concurrent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/sirupsen/logrus"
)

// TestLookupBlockTimeout checks that a lookup over several buckets that runs
// out of time reports its deadline, or not found when asked to, and never the
// cancellation of a caller that did not cancel.
func TestLookupBlockTimeout(t *testing.T) {
	// Serve a bucket from two stores that never answer.
	ctx := t.Context()
	conf := &bucket.Config{Id: "timeout-lookup"}
	controller := NewLookupController(logrus.NewEntry(logrus.New()), nil, &Config{BucketConf: conf})
	var handles []bucket.BucketHandle
	for range 2 {
		store := &silentReadBucket{release: ctx.Done()}
		handles = append(handles, bucket.NewBucketHandle(conf.Id, &readScopeBucket{StoreOps: store, conf: conf}))
	}
	controller.PushBucketHandles(ctx, handles)
	ref, err := block.BuildBlockRef([]byte("missing"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// The deadline is the error, or not found.
	_, _, err = controller.LookupBlock(ctx, ref, lookup.WithTimeout(time.Millisecond, false))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lookup = %v, want DeadlineExceeded", err)
	}
	_, found, err := controller.LookupBlock(ctx, ref, lookup.WithTimeout(time.Millisecond, true))
	if err != nil || found {
		t.Fatalf("lookup = %v, %v; want not found", found, err)
	}
}

// silentReadBucket answers no read before release closes, not even when the
// read is canceled.
type silentReadBucket struct {
	block.NopStoreOps
	release <-chan struct{}
}

// GetBlock waits for release.
func (b *silentReadBucket) GetBlock(ctx context.Context, _ *block.BlockRef) ([]byte, bool, error) {
	<-b.release
	return nil, false, ctx.Err()
}

// TestPutBlockWithoutBucket checks that a write no bucket took fails, rather
// than report the block as one that already existed.
func TestPutBlockWithoutBucket(t *testing.T) {
	// Push no handle, then one whose bucket is gone.
	ctx := t.Context()
	conf := &bucket.Config{Id: "put-nowhere"}
	controller := NewLookupController(logrus.NewEntry(logrus.New()), nil, &Config{
		BucketConf:       conf,
		PutBlockBehavior: PutBlockBehavior_PutBlockBehavior_ALL,
	})
	for _, handles := range [][]bucket.BucketHandle{nil, {bucket.NewBucketHandle(conf.Id, nil)}} {
		controller.PushBucketHandles(ctx, handles)
		refs, existed, err := controller.PutBlock(ctx, []byte("data"), nil)
		if !errors.Is(err, bucket.ErrBucketNotFound) || existed || len(refs) != 0 {
			t.Fatalf("put to %d handles = %v, %v, %v; want ErrBucketNotFound", len(handles), refs, existed, err)
		}
	}
}

// TestConfigAcceptsNotFoundBehaviors checks that a config may name every
// behavior the controller implements.
func TestConfigAcceptsNotFoundBehaviors(t *testing.T) {
	for value, name := range NotFoundBehavior_name {
		conf := &Config{BucketConf: &bucket.Config{Id: "bucket", Rev: 1}, NotFoundBehavior: NotFoundBehavior(value)}
		if err := conf.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
