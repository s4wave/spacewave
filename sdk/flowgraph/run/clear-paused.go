package flowgraph_run

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// ClearPausedOptions selects which paused branches ClearPausedBranches removes
// from a FlowgraphRun.
type ClearPausedOptions struct {
	// NodeID restricts removal to paused branches on this Step node ID.
	// Empty matches paused branches on any Step.
	NodeID string
	// Key restricts removal to paused branches with this arrival key.
	// Empty matches every key on the selected Steps.
	Key string
	// DropArrivals removes queued Arrivals whose (NodeId, Key) matches a
	// cleared paused branch, preventing stale inputs from re-activating.
	DropArrivals bool
	// IncludeGatePaused allows clearing branches paused on a FlowgraphGate.
	// When false, gate-paused branches stay parked for automatic gate release.
	IncludeGatePaused bool
}

// ClearPausedBranches removes matching entries from a run's PausedBranches and
// optionally drops queued Arrivals belonging to those cleared branches. Active
// activations and event-source cursors are never touched, so an event source
// never replays acknowledged events. When no paused branch matches, the run is
// left unwritten. Call it in a write transaction.
func ClearPausedBranches(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	opts ClearPausedOptions,
) (ClearPausedResult, error) {
	// Read the run and its pinned graph. Only running or paused runs change.
	var res ClearPausedResult
	obj, run, graph, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return res, err
	}
	switch run.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
		s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
	default:
		return res, errors.Errorf("cannot clear paused branches on a run in state %s", run.GetState())
	}

	// Partition PausedBranches into kept and cleared in one pass. A node is
	// drained when none of its paused branches remains.
	next := run.CloneVT()
	cleared := make(map[pausedBranchKey]bool)
	drained := make(map[string]bool)
	pausedNodeCleared := false
	kept := make([]*s4wave_flowgraph.FlowgraphPausedBranch, 0, len(next.GetPausedBranches()))
	for _, branch := range next.GetPausedBranches() {
		if !matchesClearPaused(branch, opts) {
			kept = append(kept, branch)
			drained[branch.GetNodeId()] = false
			continue
		}
		cleared[pausedBranchKey{nodeID: branch.GetNodeId(), key: branch.GetKey()}] = true
		if _, seen := drained[branch.GetNodeId()]; !seen {
			drained[branch.GetNodeId()] = true
		}
		pausedNodeCleared = pausedNodeCleared || branch.GetNodeId() == next.GetPausedNode()
		res.ClearedBranches++
	}
	if res.ClearedBranches == 0 {
		return res, nil
	}
	next.PausedBranches = kept

	// Reset bound counters only for bounded Steps that have no remaining paused
	// branches; keeping Visits on unbounded Steps preserves newTaskName's O(1)
	// starting offset on standing runs with retained Tasks. Reconcile
	// PausedNode, PauseReason and PAUSED state.
	for nodeID, all := range drained {
		if !all {
			continue
		}
		bound := graph.GetNodes()[nodeID].GetStep().GetBound()
		if bound.GetMaxVisits() != 0 || bound.GetMaxSpend() != 0 {
			delete(next.Visits, nodeID)
		}
	}
	if next.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
		if len(kept) != 0 {
			next.PausedNode, next.PauseReason = kept[0].GetNodeId(), kept[0].GetReason()
		} else {
			next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING
			next.PausedNode, next.PauseReason = "", ""
		}
	} else if next.GetPausedNode() != "" {
		if len(kept) == 0 {
			next.PausedNode, next.PauseReason = "", ""
		} else if pausedNodeCleared {
			next.PausedNode, next.PauseReason = kept[0].GetNodeId(), kept[0].GetReason()
		}
	}

	// Optionally drop queued Arrivals that belong to the cleared paused branches.
	// Unkeyed Steps normalize arrival keys to "" the same way ready() does.
	if opts.DropArrivals && len(next.GetArrivals()) != 0 {
		keptArrivals := make([]*s4wave_flowgraph.FlowgraphArrival, 0, len(next.GetArrivals()))
		for _, arrival := range next.GetArrivals() {
			nodeID := arrival.GetNodeId()
			key := ""
			if graph.GetNodes()[nodeID].GetStep().GetKeyed() {
				key = arrival.GetKey()
			}
			if cleared[pausedBranchKey{nodeID: nodeID, key: key}] {
				res.DroppedArrivals++
				continue
			}
			keptArrivals = append(keptArrivals, arrival)
		}
		next.Arrivals = keptArrivals
	}

	// Commit the updated run without altering its pinned graph or placements.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	})
	return res, err
}

// matchesClearPaused reports whether branch matches opts.
func matchesClearPaused(branch *s4wave_flowgraph.FlowgraphPausedBranch, opts ClearPausedOptions) bool {
	if !opts.IncludeGatePaused && strings.TrimSpace(branch.GetGateObjectKey()) != "" {
		return false
	}
	if opts.NodeID != "" && branch.GetNodeId() != opts.NodeID {
		return false
	}
	if opts.Key != "" && branch.GetKey() != opts.Key {
		return false
	}
	return true
}
