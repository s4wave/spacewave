package s4wave_flowgraph

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// RunOfPredicate links a run to the Flowgraph it executes. The edge points
// from the run so a Space copy, which orders objects by their references,
// sees the same direction as the run body's flowgraph_key. Its label is the
// run's start time as zero-padded Unix nanoseconds, so sorting labels orders
// runs by start without reading their bodies.
const RunOfPredicate = "<flowgraph/run-of>"

// runStartLabelDigits is the width of a start label: the digits of the
// largest int64.
const runStartLabelDigits = 19

// RunIndexQuad constructs the edge that lists runKey among the runs of
// flowgraphKey, labelled with its start time.
func RunIndexQuad(runKey, flowgraphKey string, startedAt *timestamp.Timestamp) world.GraphQuad {
	label := fmt.Sprintf("%0*d", runStartLabelDigits, startedAt.AsTime().UnixNano())
	return world.NewGraphQuadWithKeys(runKey, RunOfPredicate, flowgraphKey, strconv.Quote(label))
}

// IndexedRun is one run a Flowgraph's index lists.
type IndexedRun struct {
	// RunKey is the run's object key.
	RunKey string
	// StartLabel is the run's start label; a larger label started later.
	StartLabel string
}

// ReadRunIndex lists the runs indexed under flowgraphKey, newest first. It
// reads one edge per run and no run body. Runs started before the index
// existed are not listed: Flowgraph runs are an alpha primitive.
func ReadRunIndex(ctx context.Context, ws world.WorldState, flowgraphKey string) ([]IndexedRun, error) {
	// Read every edge into the graph. The lookup takes no limit, since the
	// batch lookup requires one only over a remote World.
	edges, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", RunOfPredicate, flowgraphKey, ""), 0)
	if err != nil {
		return nil, err
	}

	// Decode each edge's run and start label.
	runs := make([]IndexedRun, 0, len(edges))
	for _, edge := range edges {
		runKey, err := world.GraphValueToKey(edge.GetSubject())
		if err != nil {
			return nil, errors.Wrap(err, "run index edge subject")
		}
		label, err := strconv.Unquote(edge.GetLabel())
		if err != nil {
			return nil, errors.Wrapf(err, "run index label of %q", runKey)
		}
		runs = append(runs, IndexedRun{RunKey: runKey, StartLabel: label})
	}

	// Order newest first, by key within one start time.
	slices.SortFunc(runs, func(a, b IndexedRun) int {
		if c := strings.Compare(b.StartLabel, a.StartLabel); c != 0 {
			return c
		}
		return strings.Compare(a.RunKey, b.RunKey)
	})
	return runs, nil
}

// SummarizeRun builds a run's list row from its stored state.
func SummarizeRun(runKey string, run *FlowgraphRun) *FlowgraphRunSummary {
	// Copy run metadata and count currently running activations.
	summary := &FlowgraphRunSummary{
		RunKey:                     runKey,
		State:                      run.GetState(),
		Standing:                   run.GetStanding(),
		FlowgraphRevision:          run.GetFlowgraphRevision(),
		StartedAt:                  run.GetStartedAt(),
		SettledAt:                  run.GetSettledAt(),
		Activations:                countOf(len(run.GetActivations())),
		PausedBranches:             countOf(len(run.GetPausedBranches())),
		PauseReason:                run.GetPauseReason(),
		ParentRunKey:               run.GetParentCallback().GetParentRunKey(),
		Pause:                      run.GetPause().CloneVT(),
		SelectedPreparedRevisionId: run.GetSelectedPreparedRevisionId(),
	}
	for _, activation := range run.GetActivations() {
		if !activation.GetDone() {
			summary.Running++
		}
	}

	// Fall back to the owner pause safe point or first paused branch reason.
	if summary.PauseReason == "" && run.GetPause().IsActive() {
		if reason := run.GetPause().GetReason(); reason != "" {
			summary.PauseReason = reason
		} else {
			summary.PauseReason = run.GetPause().GetSafePoint()
		}
	}
	if summary.PauseReason == "" && len(run.GetPausedBranches()) != 0 {
		summary.PauseReason = run.GetPausedBranches()[0].GetReason()
	}
	return summary
}

// countOf converts a length to a uint32 count, saturating at MaxUint32.
func countOf(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if uint64(n) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n) //nolint:gosec // the MaxUint32 check bounds the length.
}
