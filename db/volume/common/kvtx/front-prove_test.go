package kvtx

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TestFrontAbsentRest checks that a finished walk rests only while every absent
// block is one it looked for, whatever their number.
func TestFrontAbsentRest(t *testing.T) {
	// Name twenty blocks.
	refs := make([]*block.BlockRef, 20)
	for i := range refs {
		ref, err := block.BuildBlockRef([]byte(strconv.Itoa(i)), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}

	// An hour's walk looked for the first ten.
	var f frontProvers
	start := time.Unix(1000, 0)
	f.resetPass(1, 1)
	f.noteAbsent(refs[:10])
	if err := f.openWalkPass(context.Background(), nil, start); err != nil {
		t.Fatal(err)
	}
	f.stage2Done, f.stage2ProverRev, f.stage2At = true, 1, start.Add(time.Hour)

	// Compare the wait after each later pass.
	const long = frontAbsentWalkRest * time.Hour
	for _, tc := range []struct {
		name string
		// absent are the slices of the pass, and unproved its stored blocks
		// that no prover takes.
		absent   [][]*block.BlockRef
		unproved uint64
		want     time.Duration
	}{
		{"the same blocks", [][]*block.BlockRef{refs[:10]}, 0, long},
		{"the same blocks in two slices", [][]*block.BlockRef{refs[:4], refs[4:10]}, 0, long},
		{"one of them left", [][]*block.BlockRef{refs[9:10]}, 0, long},
		{"as many others", [][]*block.BlockRef{refs[10:]}, 0, frontProveIdleRecheck},
		{"one replaced by another", [][]*block.BlockRef{refs[:1], refs[10:11]}, 0, frontProveIdleRecheck},
		{"a stored block beside them", [][]*block.BlockRef{refs[:10]}, 1, frontProveIdleRecheck},
	} {
		f.resetPass(2, 1)
		for _, slice := range tc.absent {
			f.noteAbsent(slice)
		}
		f.passUnproved = tc.unproved
		if got := f.stage2Wait(); got != tc.want {
			t.Errorf("%s: waits %v, want %v", tc.name, got, tc.want)
		}
	}
}
