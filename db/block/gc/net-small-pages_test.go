package block_gc

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestNetSmallPagesShareSlices checks that netting packs small log pages into
// one transaction up to the slice's key budget, rather than one page each.
func TestNetSmallPagesShareSlices(t *testing.T) {
	// Log many small up pages, then as many aged down pages of the same keys.
	const pages, pageKeys = 1024, 8
	ctx, st := t.Context(), newHeldTestStore()
	at := time.Now()
	keys := make([][]byte, pages*pageKeys)
	for i := range keys {
		sum := sha256.Sum256(binary.BigEndian.AppendUint64(nil, uint64(i)))
		keys[i] = BlockKey(block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, sum[:])))
	}
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		for i := range pages {
			page := keys[i*pageKeys : (i+1)*pageKeys]
			if err := rec.appendLogs(ctx, state, at, page, page); err != nil {
				return err
			}
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Net at a paced share of 1024 keys a slice, on a clock that never moves
	// the pace.
	const shift = 2
	col := NewCollector(st, CollectorOptions{
		Grace: time.Minute,
		Now:   func() time.Time { return at.Add(time.Hour) },
	})
	col.pace.shift = shift
	var slices, netted int
	for full := true; full; slices++ {
		res := &CollectResult{}
		err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			var err error
			full, err = col.net(ctx, rec, res)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		netted += int(res.Netted) //nolint:gosec // small test count.
		if res.Netted*pageKeys > slicePairs>>shift {
			t.Fatalf("one slice netted %d keys past its budget", res.Netted*pageKeys)
		}
	}
	if netted != 2*pages {
		t.Fatalf("netted %d of %d pages", netted, 2*pages)
	}
	if want := 2*pages*pageKeys/(slicePairs>>shift) + 1; slices > want {
		t.Fatalf("netted %d small pages in %d slices, want at most %d", netted, slices, want)
	}

	// Every up met its down, so no count moved.
	err = st.View(ctx, func(rec *Records) error {
		for _, key := range keys {
			holders, _, err := rec.holders(ctx, key)
			if err != nil {
				return err
			}
			if holders != 1 {
				t.Fatalf("a netted block has %d holders, want its implied 1", holders)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
