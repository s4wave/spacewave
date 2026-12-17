package block_gc

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// noViewStore is a WalkStore whose views fail, as a Volume that cannot answer.
type noViewStore struct{}

// View fails.
func (noViewStore) View(context.Context, func(*Records) error) error {
	return errors.New("no view")
}

// BlockStored reports no bytes.
func (noViewStore) BlockStored(context.Context, *block.BlockRef) (bool, error) {
	return false, nil
}

// testWalkRef returns the ref of the block holding data.
func testWalkRef(t *testing.T, data string) *block.BlockRef {
	// Hash the data into a ref.
	t.Helper()
	ref, err := block.BuildBlockRef([]byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestWalkBehindResult checks that a walk giving up behind its writers keeps a
// partial result: its counts, the phase it stopped in, and the lagging block
// with the last block finished before it, decoded from the progress record.
func TestWalkBehindResult(t *testing.T) {
	// Stop a walk in the check phase after it checked three blocks, with its
	// view budget spent.
	ctx := context.Background()
	after, lagging := testWalkRef(t, "finished"), testWalkRef(t, "lagging")
	w := &walker{
		store:   noViewStore{},
		scratch: store_kvtx_inmem.NewStore(),
		opts:    WalkOptions{Run: "behind"},
		prog: &WalkProgress{
			Run:              "behind",
			Phase:            WalkPhase_WALK_PHASE_CHECK,
			After:            BlockKey(after),
			StartedUnixMilli: 1234,
			Resumes:          2,
			Counts:           &WalkCounts{Roots: 5, Lists: 7, Edges: 11, Checked: 3},
		},
		res:    &WalkResult{LongestView: make(map[WalkPhase]time.Duration)},
		behind: walkBehindViews,
	}

	// The last view past the budget ends the walk behind, wrapping the error.
	err := w.behindOr(ctx, &tally{behind: true}, BlockKey(lagging), true)
	if !errors.Is(err, ErrWalkBehind) {
		t.Fatalf("behindOr returned %v, want ErrWalkBehind", err)
	}

	// The partial result carries the counts, the phase and the blocks.
	res := w.behindResult(ctx)
	if res.Counts.GetChecked() != 3 || res.Counts.GetEdges() != 11 || res.Counts.GetRoots() != 5 || res.Resumes != 2 {
		t.Fatalf("counts %v resumes %d, want the progress record's", res.Counts, res.Resumes)
	}
	b := res.Behind
	if b == nil || b.Phase != WalkPhase_WALK_PHASE_CHECK || !b.Wide {
		t.Fatalf("behind %+v, want the check phase, wide", b)
	}
	if !b.Block.EqualVT(lagging) || !b.After.EqualVT(after) {
		t.Fatalf("behind block %v after %v, want %v after %v", b.Block, b.After, lagging, after)
	}
}

// TestWalkBehindFirstSlice checks that a walk behind in its first slice names
// no block finished before it.
func TestWalkBehindFirstSlice(t *testing.T) {
	// Give up in the first slice, whose progress holds no After.
	lagging := testWalkRef(t, "first")
	w := &walker{
		prog: &WalkProgress{Phase: WalkPhase_WALK_PHASE_CHECK, Counts: &WalkCounts{}},
		res:  &WalkResult{},
	}
	w.behind = walkBehindViews
	err := w.behindOr(context.Background(), &tally{behind: true}, BlockKey(lagging), false)
	if !errors.Is(err, ErrWalkBehind) {
		t.Fatalf("behindOr returned %v, want ErrWalkBehind", err)
	}

	// The slice is named, and nothing precedes it.
	b := w.res.Behind
	if b == nil || !b.Block.EqualVT(lagging) || b.After != nil || b.Wide {
		t.Fatalf("behind %+v, want the first block alone", b)
	}
}
