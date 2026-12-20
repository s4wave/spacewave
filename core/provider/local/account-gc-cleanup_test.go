package provider_local

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	kvtx_volume "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

func TestReleaseBucketRootsRemovesLocalBucketRoots(t *testing.T) {
	// Hold a root in a shared object's bucket.
	ctx := context.Background()
	vol, err := kvtx_volume.NewVolume(ctx, "test/local-gc", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer vol.Close()
	acc := &ProviderAccount{vol: vol, le: logrus.NewEntry(logrus.New())}
	bucketID := "p/local/acc/blk/so-1"
	ref, _, err := vol.PutBlock(ctx, []byte("world"), &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := vol.SetBucketRoots(ctx, bucketID, nil, []block.NamedRoot{{Name: "world", Ref: ref}}); err != nil {
		t.Fatal(err)
	}

	// Deleting the shared object releases the bucket's roots.
	if err := acc.releaseBucketRoots(ctx, bucketID); err != nil {
		t.Fatal(err)
	}
	var roots []block.NamedRoot
	err = vol.ListBucketRoots(ctx, bucketID, "", func(root block.NamedRoot) error {
		roots = append(roots, root)
		return nil
	})
	if err != nil || len(roots) != 0 {
		t.Fatalf("bucket roots after delete = %v err %v, want none", roots, err)
	}
}
