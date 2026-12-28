package provider_local

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// TestRemoteStorageRefusedDialsNothing remounts a store whose account
// settings place it on a bucket while remote storage is refused. The bucket
// sees no request: the store serves its local blocks, a local miss skips
// the bucket at once, a write stays queued, and the backend check, the
// delete and a storage release all fail before any client exists, the
// release keeping every object.
func TestRemoteStorageRefusedDialsNothing(t *testing.T) {
	// Bound the remount and every refused call.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Place a store on the fake bucket and drop the child's local copy.
	p := setupPlacedStore(ctx, t)
	prev, err := p.tkr.bstoreCtr.WaitValue(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.acc.GetVolume().RmBlock(ctx, p.childRef); err != nil {
		t.Fatal(err)
	}

	// Refuse remote storage and remount the store, counting the bucket's
	// requests from here on.
	requests := p.bucket.requests.Load()
	SetRemoteStorageRefused(true)
	defer SetRemoteStorageRefused(false)
	p.acc.bstores.RestartRoutine(p.tkr.id)
	bs, err := p.tkr.bstoreCtr.WaitValueWithValidator(ctx, func(bs *BlockStore) (bool, error) {
		return bs != nil && bs != prev, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bs.placement.remoteRefused || bs.placement.remoteReads() != nil {
		t.Fatal("store remounted reading its backend")
	}

	// Serve the root from the local volume.
	data, found, err := bs.GetBlock(ctx, p.rootRef)
	if err != nil || !found || !bytes.Equal(data, p.blocks[p.rootRef]) {
		t.Fatalf("local read = %q/%v/%v", data, found, err)
	}

	// Miss the child without waiting for the bucket to open: the read
	// completes under a deadline far inside the open wait.
	missCtx, missCancel := context.WithTimeout(ctx, time.Second)
	defer missCancel()
	data, found, err = bs.GetBlock(missCtx, p.childRef)
	if found || missCtx.Err() != nil {
		t.Fatalf("local miss found=%v data=%q err=%v deadline=%v", found, data, err, missCtx.Err())
	}

	// Queue a new write for upload.
	if _, _, err := bs.PutBlock(ctx, []byte("queued block"), nil); err != nil {
		t.Fatal(err)
	}
	if status, _ := bs.GetUploadStatus(); !status.Enabled || status.Pending == 0 {
		t.Fatalf("write not queued: %+v", status)
	}

	// Fail the saved backend's check and the delete of its objects.
	check, err := p.acc.StorageBackends().CheckStorageBackend(ctx, p.backendID)
	if err != nil || check.GetOutcome() != block_store_s3.CheckOutcome_CHECK_OUTCOME_FAILED {
		t.Fatalf("check = %v/%v", check, err)
	}
	settings, err := p.acc.readAccountSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	location := settings.FindStorageBackend(p.backendID).GetS3()
	creds := &block_store_s3.Credentials{AccessKeyId: "key", SecretAccessKey: "secret"}
	if err := deleteS3BlockStore(ctx, location, p.tkr.id, creds); !errors.Is(err, ErrRemoteStorageRefused) {
		t.Fatalf("delete = %v", err)
	}

	// Hold a storage release pending until its context ends.
	releaseCtx, releaseCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err = p.acc.releaseBlockStore(releaseCtx, storageRelease{blockStoreID: p.tkr.id, backendID: p.backendID})
	releaseCancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("release = %v", err)
	}

	// Leave the upload routine time to dial, then require that nothing did.
	time.Sleep(500 * time.Millisecond)
	if n := p.bucket.requests.Load() - requests; n != 0 {
		t.Fatalf("bucket took %d requests while refused", n)
	}
	if n := p.bucket.count(); n != 2 {
		t.Fatalf("bucket holds %d objects, want 2", n)
	}
}
