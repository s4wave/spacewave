package forge_runtime

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/world"
)

// writerReadEngine counts the object bodies read through its write transactions.
type writerReadEngine struct {
	bodyReadEngine
}

// NewTransaction opens a transaction that counts body reads when it writes.
func (e *writerReadEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if !write {
		return e.Engine.NewTransaction(ctx, false)
	}
	return e.bodyReadEngine.NewTransaction(ctx, true)
}

// newDrainingWorker claims a Worker in a World that holds released other
// Workers' records, and starts draining it through an engine that counts the
// bodies its writers read.
func newDrainingWorker(tb testing.TB, others int) (context.Context, *writerReadEngine, *WorldRuntimeAdmission, *WorkerCapacity) {
	// Claim the Worker.
	tb.Helper()
	ctx, base, _ := newTestbed(tb)
	eng := &writerReadEngine{bodyReadEngine{Engine: base}}
	admission := NewWorldRuntimeAdmission(eng, newTestStopper(), time.Minute, time.Hour)
	claimed, err := admission.ClaimWorkerCapacity(ctx, "worker/a", selfRef)
	if err != nil {
		tb.Fatal(err)
	}

	// Leave the records of another Worker in the World.
	body := []byte(`{"workerObjectKey":"worker/b","state":2}`)
	if err := world.ExecTransaction(ctx, base, true, func(ctx context.Context, ws world.WorldState) error {
		for i := range others {
			key := BuildReservationObjectKey("exec/b" + strconv.Itoa(i))
			if _, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
				bcs.SetBlock(byteslice.NewByteSlice(&body), true)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}

	// Stop the Worker from admitting more work.
	draining, err := admission.BeginDrainCapacity(ctx, "worker/a", selfRef, claimed.OwnerEpoch)
	if err != nil {
		tb.Fatal(err)
	}
	return ctx, eng, admission, draining
}

// TestCompleteDrainCapacityReadsNoSettledBodyInWriter checks that the writer
// that deletes a drained capacity record does not read the body of every
// reservation the World has ever held.
func TestCompleteDrainCapacityReadsNoSettledBodyInWriter(t *testing.T) {
	var reads []int64
	for _, others := range []int{1, 20} {
		ctx, eng, admission, capacity := newDrainingWorker(t, others)
		eng.reads.Store(0)
		if err := admission.CompleteDrainCapacity(ctx, "worker/a", selfRef, capacity.OwnerEpoch); err != nil {
			t.Fatal(err)
		}
		reads = append(reads, eng.reads.Load())
	}
	if reads[0] != reads[1] {
		t.Fatalf("the writer read %d bodies beside one settled reservation and %d beside twenty", reads[0], reads[1])
	}
}

// BenchmarkCompleteDrainCapacity reports the object bodies the deleting writer
// reads for a World of settled reservations.
func BenchmarkCompleteDrainCapacity(b *testing.B) {
	for _, others := range []int{200, 2000} {
		b.Run(strconv.Itoa(others), func(b *testing.B) {
			var reads int64
			for range b.N {
				b.StopTimer()
				ctx, eng, admission, capacity := newDrainingWorker(b, others)
				eng.reads.Store(0)
				b.StartTimer()
				if err := admission.CompleteDrainCapacity(ctx, "worker/a", selfRef, capacity.OwnerEpoch); err != nil {
					b.Fatal(err)
				}
				reads += eng.reads.Load()
			}
			b.ReportMetric(float64(reads)/float64(b.N), "writer-reads/op")
		})
	}
}
