package volume_controller_test

import (
	"bytes"
	"strconv"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
)

// pendingOverlapRounds is how many keeping stages the probe opens, each with
// one pair of overlapping spilled puts.
const pendingOverlapRounds = 32

// TestPendingStageOverlappingSpilledPuts lands, through a keeping
// PendingStore stage over a Volume that holds roots, two spilled puts at once
// over one kept block whose child the Volume stage holds. Each put sends the
// kept block with it, so both batches release the stage's root on the child:
// the second must find it released by the first rather than lose the stage.
func TestPendingStageOverlappingSpilledPuts(t *testing.T) {
	// Build a PendingStore that keeps staged writes over a Volume bucket.
	ctx := t.Context()
	vol, err := volume_kvtx.NewVolume(ctx, "test/pending-overlap", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(),
		&store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	bkt := volume_controller.NewBucketStore(vol, &bucket.Config{Id: "pending", Rev: 1})
	pages := block.NewPendingStore(bkt, 4096)
	pages.SetKeepStaged(true)

	// Run each round on a stage of its own, since a spill latches the stage.
	for i := range pendingOverlapRounds {
		overlapRound(t, pages, strconv.Itoa(i))
	}
}

// overlapRound opens a keeping stage, stores child C under the Volume stage,
// keeps K over C, then puts two parents too large to keep over K at once.
func overlapRound(t *testing.T, pages *block.PendingStore, n string) {
	// Open a keeping stage.
	t.Helper()
	ctx := t.Context()
	stage, release, err := pages.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Store leaf C straight to the Volume stage, which holds it by a root.
	c, _, err := stage.PutBlock(ctx, []byte("child "+n), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Keep K over C in memory.
	kData := []byte("kept " + n + c.MarshalString())
	k, _, err := stage.PutBlock(ctx, kData, &block.PutOpts{Refs: []*block.BlockRef{c}, RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}

	// Spill two parents over K at once: each batch carries K and names C.
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for j := range errs {
		data := append(bytes.Repeat([]byte{byte('a' + j)}, 8192), k.MarshalString()...)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, errs[j] = stage.PutBlock(ctx, data, &block.PutOpts{Refs: []*block.BlockRef{k}, RefsKnown: true})
		}()
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("round %s: overlapping spilled puts refused: %v, %v", n, errs[0], errs[1])
	}

	// The stage stays usable.
	if _, _, err := stage.PutBlock(ctx, []byte("after "+n), nil); err != nil {
		t.Fatalf("round %s: put after the overlap: %v", n, err)
	}
}
