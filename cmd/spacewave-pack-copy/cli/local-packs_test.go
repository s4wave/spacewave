//go:build !js && !wasip1

package packcopy_cli

import (
	"context"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// failedReads is a source whose every read fails.
type failedReads struct {
	packcopy.BatchSource
	// err is the failure.
	err error
	// whole fails the batch after its first block, in place of each block.
	whole bool
}

// GetStoredBlockBatch reports the failure.
func (f *failedReads) GetStoredBlockBatch(_ context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	for i := range refs {
		if err := fn(i, nil, f.err); err != nil {
			return err
		}
		if f.whole {
			return f.err
		}
	}
	return nil
}

// TestLocalPacksFailures checks that a failed read answers its error for each
// block, so that none is taken for missing, and that only an absent pack is a
// miss, save to a caller with no other source.
func TestLocalPacksFailures(t *testing.T) {
	// Name two blocks.
	refs := make([]*block.BlockRef, 2)
	for i, data := range []string{"one", "two"} {
		var err error
		if refs[i], err = block.BuildBlockRef([]byte(data), nil); err != nil {
			t.Fatal(err)
		}
	}

	// Fail their reads in each way.
	failure := errors.New("input/output error")
	for _, tc := range []struct {
		name          string
		err           error
		whole, strict bool
		// want is the error each block answers.
		want error
	}{
		{name: "failed blocks", err: failure, want: failure},
		{name: "failed batch", err: failure, whole: true, want: failure},
		{name: "absent pack", err: block_store_s3.ErrNotFound},
		{name: "absent pack, no other source", err: block_store_s3.ErrNotFound, strict: true, want: block_store_s3.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			packs := &localPacks{src: &failedReads{err: tc.err, whole: tc.whole}, strict: tc.strict}
			answers := make([]int, len(refs))
			err := packs.GetStoredBlockBatch(t.Context(), refs, func(i int, stored *block.StoredBlock, err error) error {
				answers[i]++
				if stored != nil || !errors.Is(err, tc.want) {
					t.Errorf("block %d answered %v, %v; want %v", i, stored, err, tc.want)
				}
				return nil
			})
			if err != nil || answers[0] != 1 || answers[1] != 1 {
				t.Fatalf("the batch gave %v and answers %v; want one a block", err, answers)
			}
		})
	}
}
