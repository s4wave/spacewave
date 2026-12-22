package block_gc

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestCollectReportsBacklog checks that a pass its budget cut short reports the
// generation and the log pages it left, and that a down page inside Grace stays
// counted.
func TestCollectReportsBacklog(t *testing.T) {
	// Log many full up pages and one fresh down page on an adopted Volume.
	const pages = 64
	ctx, st := t.Context(), newHeldTestStore()
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Build one distinct block key per logged up.
		keys := make([][]byte, pages*logPageKeys)
		for i := range keys {
			sum := sha256.Sum256(binary.BigEndian.AppendUint64(nil, uint64(i)))
			keys[i] = BlockKey(block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, sum[:])))
		}

		// Store the state after the append, which may keep the heads in it.
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.appendLogs(ctx, state, time.Now(), keys, keys[:1]); err != nil {
			return err
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Net with a budget one slice passes, until a pass leaves no work.
	col := NewCollector(st, CollectorOptions{Grace: time.Hour, Budget: time.Nanosecond})
	last, sawMore := uint64(pages), false
	for range pages + 1 {
		// Each pass must account for exactly the pages it netted.
		res, err := col.Collect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if res.UpPages != last-res.Netted || res.DownPages != 1 {
			t.Fatalf("left %d up and %d down pages after netting %d of %d", res.UpPages, res.DownPages, res.Netted, last)
		}
		if res.Generation != Generation_GENERATION_OPEN && !res.Flipped {
			t.Fatalf("reported generation %s before a flip", res.Generation)
		}
		last = res.UpPages
		if !res.More {
			break
		}
		sawMore = true
	}
	if last != 0 || !sawMore {
		t.Fatalf("ended with %d up pages, stopped early %v", last, sawMore)
	}
}
