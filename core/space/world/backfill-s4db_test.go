//go:build !js && !wasip1

package space_world

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

// TestBackfillWriteWaits measures how long World root moves wait on an s4db
// Volume while the backfill copy walks a World whose every mid block has a
// child no store holds, so no mid gets a completion proof and each pass holds
// every mid's proved leaves again, one write transaction per mid. It logs the
// waits with the walk in the foreground, as it ran before, and as background
// work, as it runs now. It runs only when SPACEWAVE_MEASURE_BACKFILL is set,
// on the build host.
func TestBackfillWriteWaits(t *testing.T) {
	if os.Getenv("SPACEWAVE_MEASURE_BACKFILL") == "" {
		t.Skip("set SPACEWAVE_MEASURE_BACKFILL to measure")
	}
	for _, mode := range []string{"idle", "foreground", "background"} {
		t.Run(mode, func(t *testing.T) {
			measureBackfillWaits(t, mode)
		})
	}
}

// measureBackfillWaits stores a holed World, copies it once so its leaves
// are proved, then walks it again and again as mode selects, or not at all
// for idle, while four writers each move a root every millisecond for five
// seconds, and logs the writers' waits.
func measureBackfillWaits(t *testing.T, mode string) {
	// Keep a World of 200 mids, each over 1000 leaves and one lost block.
	ctx := t.Context()
	a, _ := newVolumeAdapterOn(t, 1<<30, &volume_s4db.Config{Path: filepath.Join(t.TempDir(), "backfill.s4db")}, nil)
	build := func(data []byte, refs ...*block.BlockRef) *block.PutBatchEntry {
		t.Helper()
		for _, ref := range refs {
			data = append(data, ref.MarshalString()...)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
	}
	var mids []*block.BlockRef
	for m := range 200 {
		entries := make([]*block.PutBatchEntry, 0, 1001)
		refs := make([]*block.BlockRef, 0, 1001)
		for l := range 1000 {
			e := build([]byte("leaf " + strconv.Itoa(m) + " " + strconv.Itoa(l)))
			entries, refs = append(entries, e), append(refs, e.Ref)
		}
		lost := build([]byte("lost " + strconv.Itoa(m)))
		mid := build([]byte("mid "+strconv.Itoa(m)), append(refs, lost.Ref)...)
		if _, err := a.pages.PutBlockBatch(ctx, append(entries, mid)); err != nil {
			t.Fatal(err)
		}
		mids = append(mids, mid.Ref)
	}
	root := build([]byte("root"), mids...)
	if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{root}); err != nil {
		t.Fatal(err)
	}

	// Copy it once, proving the leaves.
	var holes int
	walk := func(ctx context.Context) {
		t.Helper()
		holes = 0
		opts := block.GraphCopyOptions{Forget: true, Missing: func(context.Context, *block.BlockRef) error {
			holes++
			return nil
		}}
		if err := a.copyAndHold(ctx, RootBackfill, []*block.BlockRef{root.Ref}, opts, false); err != nil && ctx.Err() == nil {
			t.Fatal(err)
		}
	}
	walk(ctx)
	if holes != len(mids) {
		t.Fatalf("the copy left %d holes, want %d", holes, len(mids))
	}

	// Walk while four writers each move a root every millisecond.
	var mtx sync.Mutex
	var waits []time.Duration
	var wg sync.WaitGroup
	writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	for w := range 4 {
		wg.Go(func() {
			name := "w" + strconv.Itoa(w)
			var prev *block.BlockRef
			for i := 0; writeCtx.Err() == nil; i++ {
				//gostyle:timer backoff
				time.Sleep(time.Millisecond)
				e := build([]byte(name + " " + strconv.Itoa(i)))
				start := time.Now()
				err := a.pages.StoreOps.SetRoots(ctx, []*block.PutBatchEntry{e}, []block.NamedRoot{{Name: name, Ref: e.Ref, Previous: prev}})
				wait := time.Since(start)
				if err != nil {
					t.Error(err)
					return
				}
				prev = e.Ref
				mtx.Lock()
				waits = append(waits, wait)
				mtx.Unlock()
			}
		})
	}
	var passes int
	walkCtx := writeCtx
	if mode == "background" {
		walkCtx = block.WithBackground(writeCtx)
	}
	for mode != "idle" && writeCtx.Err() == nil {
		walk(walkCtx)
		passes++
	}
	wg.Wait()

	// Summarize the waits.
	slices.Sort(waits)
	if len(waits) == 0 {
		t.Fatal("no write landed")
	}
	over, _ := slices.BinarySearch(waits, 10*time.Millisecond)
	t.Logf("%s: %d walk passes; %d writes waited max %v, p99 %v, median %v, %d over 10ms",
		mode, passes, len(waits), waits[len(waits)-1], waits[len(waits)*99/100], waits[len(waits)/2], len(waits)-over)
}
