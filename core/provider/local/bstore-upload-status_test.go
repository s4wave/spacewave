package provider_local

import (
	"context"
	"testing"
	"time"
)

// TestUploadStatusAfterFailedOpen opens a placed store's backend three times
// with nothing queued for upload. A cancelled open reports no error, a failed
// one does, and the open that then succeeds clears it, so a caller waiting for
// a store without errors is not left waiting for an upload that never comes.
func TestUploadStatusAfterFailedOpen(t *testing.T) {
	// Mount a placed store with every block uploaded.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p := setupPlacedStore(ctx, t)
	bs, err := p.tkr.bstoreCtr.WaitValue(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wb, backend := bs.placement.wb, bs.placement.backend.Load()
	if status, _ := wb.GetStatus(); backend == nil || status.Pending != 0 || status.Err != nil {
		t.Fatalf("store on %v is not settled: %+v", backend, status)
	}

	// Fail an open that a changed placement has cancelled.
	p.tkr.swapRemote(nil)
	broken := backend.CloneVT()
	broken.GetCredential().Kind = "not a storage credential"
	openCtx, cancelOpen := context.WithCancel(ctx)
	cancelOpen()
	if err := p.tkr.runUpload(openCtx, wb, nil, broken, true, nil); err == nil {
		t.Fatal("opened a backend without its credential")
	}
	if status, _ := wb.GetStatus(); status.Err != nil {
		t.Fatalf("cancelled open reported %v", status.Err)
	}

	// Fail an open of the current placement.
	if err := p.tkr.runUpload(ctx, wb, nil, broken, true, nil); err == nil {
		t.Fatal("opened a backend without its credential")
	}
	if status, _ := wb.GetStatus(); status.Err == nil {
		t.Fatal("failed open reported no error")
	}

	// Open the backend for reads alone, and require the error to clear.
	done := make(chan error, 1)
	go func() { done <- p.tkr.runUpload(ctx, wb, nil, backend, true, nil) }()
	for {
		status, changed := wb.GetStatus()
		if status.Err == nil {
			return
		}
		select {
		case <-changed:
		case err := <-done:
			t.Fatalf("open ended: %v", err)
		case <-ctx.Done():
			t.Fatalf("open backend still reports %v", status.Err)
		}
	}
}
