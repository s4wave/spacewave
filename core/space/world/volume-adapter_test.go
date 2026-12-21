package space_world

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
	"github.com/sirupsen/logrus"
)

// newVolumeAdapter returns an adapter whose PendingStore keeps at most
// maxPending bytes over a bucket of an in-memory Volume that frees once a
// record is grace old, and a function that collects the Volume. The
// SharedObject's block store is the same bucket. It queues admission root
// moves when DeferredRootMoveEnv is on.
func newVolumeAdapter(t *testing.T, maxPending int, grace time.Duration) (*Adapter, func()) {
	return newVolumeAdapterOn(t, maxPending, &volume_kvtxinmem.Config{
		VolumeConfig: &volume_controller.Config{GcIntervalDur: "1h"},
		StoreConfig:  &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: grace.String()},
	}, nil)
}

// newVolumeAdapterOn is newVolumeAdapter on the kvtx Volume volConf
// configures, whose adapter reaches the bucket through wrap when it is set.
// The store wrap returns holds roots and proofs.
func newVolumeAdapterOn(t *testing.T, maxPending int, volConf config.Config, wrap func(block.StoreOps) block.StoreOps) (*Adapter, func()) {
	a, vol := openVolumeAdapter(t, maxPending, volConf, wrap)
	collect := func() {
		t.Helper()
		for range 16 {
			res, err := vol.Collect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !res.More {
				return
			}
		}
	}
	return a, collect
}

// openVolumeAdapter returns the adapter newVolumeAdapterOn describes with its
// Volume.
func openVolumeAdapter(t *testing.T, maxPending int, volConf config.Config, wrap func(block.StoreOps) block.StoreOps) (*Adapter, *volume_kvtx.Volume) {
	// Open the bucket.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	tb, err := db_testbed.NewTestbed(ctx, logrus.NewEntry(log), db_testbed.WithVolumeConfig(volConf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	cursor, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cursor.Release)

	// Build the adapter over the bucket.
	vol := tb.Volume.(*volume_kvtx.Volume)
	var bkt block.StoreOps = cursor.GetRawBucket()
	if wrap != nil {
		bkt = wrap(bkt)
	}
	roots, ok := bkt.(block.LeasedRoots)
	proofs, pok := bkt.(block.RootProofs)
	if !ok || !pok {
		t.Fatal("the bucket holds no roots or proofs")
	}
	a := &Adapter{
		rootLedger:  rootLedger{moves: newRootMoveQueue(false), held: make(map[string]*block.BlockRef), checkpointWorlds: rootSet{name: RootCheckpoint}, imported: rootSet{name: RootImport}, cursorWorlds: rootSet{name: RootReplayCursor}, pendingWorlds: rootSet{name: RootPending}, payloads: rootSet{name: RootReplayPayloads}},
		deferMoves:  os.Getenv(DeferredRootMoveEnv) == "on",
		le:          logrus.NewEntry(log),
		so:          &bucketObject{store: &bucketStore{StoreOps: bkt, LeasedRoots: roots, RootProofs: proofs}},
		opened:      openedNow(),
		replayState: newReplayOpening(),
		pages:       block.NewPendingStore(bkt, maxPending),
	}
	return a, vol
}

// bucketObject is a SharedObject whose block store is a bucket. Only
// GetBlockStore is implemented.
type bucketObject struct {
	sobject.SharedObject
	store bstore.BlockStore
}

// GetBlockStore returns the bucket.
func (o *bucketObject) GetBlockStore() bstore.BlockStore { return o.store }

// bucketStore is a SharedObject block store over a bucket, with its roots and
// proofs, and no storage backend.
type bucketStore struct {
	block.StoreOps
	block.LeasedRoots
	block.RootProofs
}

// GetID returns the store's ID.
func (s *bucketStore) GetID() string { return "bucket" }

// GetDecodedBlockCache returns no cache.
func (s *bucketStore) GetDecodedBlockCache() *block.DecodedBlockCache { return nil }

// GetFileSegments returns nil: the store links no files.
func (s *bucketStore) GetFileSegments() *block_store_filesegment.Store { return nil }

// ReclaimStorage reports no storage backend.
func (s *bucketStore) ReclaimStorage(context.Context, bstore.ReclaimFence) (time.Time, error) {
	return time.Time{}, nil
}

// ProbeSequence returns zero: the bucket keeps no pack catalog.
func (s *bucketStore) ProbeSequence() uint64 { return 0 }

// ListLeasedRoots lists none: the bucket keeps no pack catalog.
func (s *bucketStore) ListLeasedRoots(context.Context, func(*block.BlockRef) error) error {
	return nil
}

// HoldReleases returns zero: the bucket lists no leased roots.
func (s *bucketStore) HoldReleases() uint64 { return 0 }
