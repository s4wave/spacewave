package s4wave_flowgraph

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
)

// defaultRunListLimit is the run list length when a request sets no limit.
const defaultRunListLimit = 50

// maxRunListLimit bounds the rows one watch reads and holds per pass.
const maxRunListLimit = 500

// RunControl changes a run's lifecycle in a write transaction. The run
// package implements it and the Flowgraph object type sets it, since this
// package cannot import the run package.
type RunControl interface {
	// PauseRun pauses a running or paused run at a safe point.
	PauseRun(ctx context.Context, ws world.WorldState, request *PauseFlowgraphRunRequest) (*PauseFlowgraphRunResponse, error)
	// CancelRun ends a running or paused run.
	CancelRun(ctx context.Context, ws world.WorldState, runKey string) error
	// PreviewResume compares a run's pinned graph with the current graph.
	PreviewResume(ctx context.Context, ws world.WorldState, request *PreviewFlowgraphRunResumeRequest) (*PreviewFlowgraphRunResumeResponse, error)
	// ResumeRun continues a paused run on the graph's current revision, and
	// moves a standing run onto it.
	ResumeRun(ctx context.Context, ws world.WorldState, request *ResumeFlowgraphRunRequest) error
	// ReadValue reads the newest value a run carries on one connection.
	ReadValue(ctx context.Context, ws world.WorldState, runKey, connectionID string) (*WatchFlowgraphValueResponse, error)
	// PreviewRuleOnRecording replays a recording against the live graph and a
	// candidate rule revision without mutating state or sending any output.
	PreviewRuleOnRecording(
		ctx context.Context,
		ws world.WorldState,
		b bus.Bus,
		engineID, flowgraphKey string,
		request *PreviewFlowgraphRuleOnRecordingRequest,
	) (*PreviewFlowgraphRuleOnRecordingResponse, error)
}

// WatchFlowgraphRuns streams the graph's newest runs. The first message
// resets the list; each later one upserts or removes one run. Each pass
// reads the run index edges and the bodies of the listed runs only, and
// waits for a change to any of them.
func (r *FlowgraphResource) WatchFlowgraphRuns(request *WatchFlowgraphRunsRequest, stream SRPCFlowgraphResourceService_WatchFlowgraphRunsStream) error {
	// Default and bound the list length.
	ctx := stream.Context()
	limit := int(request.GetLimit())
	if limit == 0 {
		limit = defaultRunListLimit
	}
	limit = min(limit, maxRunListLimit)

	// Each pass reads the list, sends what changed since the last pass, and
	// waits for a change to anything it read.
	var sent map[string]*FlowgraphRunSummary
	var order []string
	for {
		list, reads, seqno, err := r.readRunsWatched(ctx, limit)
		if err != nil {
			return err
		}
		if err := sendRunDiff(stream, sent, order, list); err != nil {
			return err
		}

		// Remember the rows sent, in list order.
		sent = make(map[string]*FlowgraphRunSummary, len(list.GetRuns()))
		order = order[:0]
		for _, run := range list.GetRuns() {
			sent[run.GetRunKey()] = run
			order = append(order, run.GetRunKey())
		}

		// Wait for a change to an index edge or a listed run.
		if err := waitGraphChange(ctx, r.ws, nil, reads, seqno); err != nil {
			return err
		}
	}
}

// sendRunDiff sends list as a reset when nothing was sent yet or the order
// of the listed runs changed, and otherwise one message per changed row.
func sendRunDiff(stream SRPCFlowgraphResourceService_WatchFlowgraphRunsStream, sent map[string]*FlowgraphRunSummary, order []string, list *FlowgraphRunList) error {
	// Reset when nothing was sent yet or the order moved.
	total := list.GetTotal()
	if sent == nil || !sameRunOrder(order, sent, list) {
		return stream.Send(&WatchFlowgraphRunsResponse{
			Body:  &WatchFlowgraphRunsResponse_Reset_{Reset_: list},
			Total: total,
		})
	}

	// Upsert each changed row.
	listed := make(map[string]bool, len(list.GetRuns()))
	for _, run := range list.GetRuns() {
		listed[run.GetRunKey()] = true
		if run.EqualVT(sent[run.GetRunKey()]) {
			continue
		}
		if err := stream.Send(&WatchFlowgraphRunsResponse{
			Body:  &WatchFlowgraphRunsResponse_Upsert{Upsert: run},
			Total: total,
		}); err != nil {
			return err
		}
	}

	// Remove each sent row the list no longer has.
	for _, key := range order {
		if listed[key] {
			continue
		}
		if err := stream.Send(&WatchFlowgraphRunsResponse{
			Body:  &WatchFlowgraphRunsResponse_Removed{Removed: key},
			Total: total,
		}); err != nil {
			return err
		}
	}
	return nil
}

// sameRunOrder reports whether the runs list keeps the sent order once
// removed runs are dropped and new ones, which sort first, are skipped. A
// new run starts later than every listed run, so it only ever prepends.
func sameRunOrder(order []string, sent map[string]*FlowgraphRunSummary, list *FlowgraphRunList) bool {
	// Keep the listed runs that were sent before.
	var kept []string
	for _, run := range list.GetRuns() {
		if sent[run.GetRunKey()] != nil {
			kept = append(kept, run.GetRunKey())
		}
	}

	// The kept runs must appear in the sent order.
	i := 0
	for _, key := range order {
		if i < len(kept) && kept[i] == key {
			i++
		}
	}
	return i == len(kept)
}

// readRunsWatched reads the newest runs and records the index edges and run
// bodies it read.
func (r *FlowgraphResource) readRunsWatched(ctx context.Context, limit int) (*FlowgraphRunList, *world.ReadSet, uint64, error) {
	// Open the read and note the seqno it observes.
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	defer release()
	seqno, err := ws.GetSeqno(ctx)
	if err != nil {
		return nil, nil, 0, err
	}

	// Read the list through the recorded state.
	reads := world.NewReadSet()
	list, err := ReadRunList(ctx, reads.Track(ws), r.key, limit)
	if err != nil {
		return nil, nil, 0, err
	}
	return list, reads, seqno, nil
}

// ReadRunList reads the newest limit runs of flowgraphKey, newest first. It
// reads every index edge and the bodies of the listed runs in one batch. A
// listed run whose object is gone is skipped.
func ReadRunList(ctx context.Context, ws world.WorldState, flowgraphKey string, limit int) (*FlowgraphRunList, error) {
	// Select the newest runs from the index edges.
	index, err := ReadRunIndex(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, min(limit, len(index)))
	for _, run := range index[:min(limit, len(index))] {
		keys = append(keys, run.RunKey)
	}

	// Read their bodies in one batch and summarize each.
	bodies, err := world.LookupObjectBodies[FlowgraphRun](ctx, ws, keys)
	if err != nil {
		return nil, err
	}
	list := &FlowgraphRunList{Total: countOf(len(index))}
	for _, body := range bodies {
		if !body.Exists || body.Body == nil {
			continue
		}
		list.Runs = append(list.Runs, SummarizeRun(body.ObjectKey, body.Body))
	}
	return list, nil
}

// WatchFlowgraphRun streams one run of this graph after each change to it.
func (r *FlowgraphResource) WatchFlowgraphRun(request *WatchFlowgraphRunRequest, stream SRPCFlowgraphResourceService_WatchFlowgraphRunStream) error {
	ctx := stream.Context()
	var sent *FlowgraphRun
	for {
		// Read the run and note the seqno the read observes.
		ws, release, err := r.readState(ctx)
		if err != nil {
			return err
		}
		seqno, err := ws.GetSeqno(ctx)
		if err != nil {
			release()
			return err
		}
		reads := world.NewReadSet()
		run, err := r.readOwnRun(ctx, reads.Track(ws), request.GetRunKey())
		release()
		if err != nil {
			return err
		}

		// Send the run when it changed, then wait for its next change.
		if !run.EqualVT(sent) {
			if err := stream.Send(&WatchFlowgraphRunResponse{Run: run}); err != nil {
				return err
			}
			sent = run
		}
		if err := waitGraphChange(ctx, r.ws, nil, reads, seqno); err != nil {
			return err
		}
	}
}

// readOwnRun reads a run and requires that it runs this graph, so the
// Resource exposes no run of another graph.
func (r *FlowgraphResource) readOwnRun(ctx context.Context, ws world.WorldState, runKey string) (*FlowgraphRun, error) {
	// Read the run.
	if runKey == "" {
		return nil, errors.New("run key is required")
	}
	run, err := world.LookupObjectBody[FlowgraphRun](ctx, ws, runKey)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, world.ErrObjectNotFound
	}

	// Refuse a run of another graph.
	if run.GetFlowgraphKey() != r.key {
		return nil, errors.Errorf("run %q does not run flowgraph %q", runKey, r.key)
	}
	return run, nil
}

// WatchFlowgraphValue streams the newest value a run of this graph carries on
// one connection. Each pass reads one committed state and holds no write, so
// the run never waits for the stream. While a slow reader blocks a send, the
// values that pass are skipped and the next read takes the newest.
func (r *FlowgraphResource) WatchFlowgraphValue(request *WatchFlowgraphValueRequest, stream SRPCFlowgraphResourceService_WatchFlowgraphValueStream) error {
	if r.runControl == nil {
		return errors.New("run control is not available")
	}
	ctx := stream.Context()
	var sent *WatchFlowgraphValueResponse
	for {
		// Read the value and record what the read depended on.
		value, reads, seqno, err := r.readValueWatched(ctx, request)
		if err != nil {
			return err
		}

		// Send the value when it changed, then wait for its next change.
		if sent == nil || !value.EqualVT(sent) {
			if err := stream.Send(value); err != nil {
				return err
			}
			sent = value
		}
		if err := waitGraphChange(ctx, r.ws, nil, reads, seqno); err != nil {
			return err
		}
	}
}

// readValueWatched reads the newest value on a connection of a run of this
// graph, recording its reads and the seqno they observed.
func (r *FlowgraphResource) readValueWatched(ctx context.Context, request *WatchFlowgraphValueRequest) (*WatchFlowgraphValueResponse, *world.ReadSet, uint64, error) {
	// Open the read and note the seqno it observes.
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	defer release()
	seqno, err := ws.GetSeqno(ctx)
	if err != nil {
		return nil, nil, 0, err
	}

	// Require a run of this graph, then read the value through it.
	reads := world.NewReadSet()
	tracked := reads.Track(ws)
	if _, err := r.readOwnRun(ctx, tracked, request.GetRunKey()); err != nil {
		return nil, nil, 0, err
	}
	value, err := r.runControl.ReadValue(ctx, tracked, request.GetRunKey(), request.GetConnectionId())
	return value, reads, seqno, err
}

// PreviewFlowgraphRuleOnRecording replays a recording through the live graph
// and a proposed candidate rule revision without mutating the graph or sending
// any downstream action to an output.
func (r *FlowgraphResource) PreviewFlowgraphRuleOnRecording(
	ctx context.Context,
	request *PreviewFlowgraphRuleOnRecordingRequest,
) (*PreviewFlowgraphRuleOnRecordingResponse, error) {
	// Require run control and a read-only snapshot of this graph's World.
	if r.runControl == nil {
		return nil, errors.New("run control is not available")
	}
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return r.runControl.PreviewRuleOnRecording(ctx, ws, r.bus, r.engineID, r.key, request)
}

// PreviewFlowgraphRunResume compares a run's pinned revision with the graph's
// current revision without changing the run.
func (r *FlowgraphResource) PreviewFlowgraphRunResume(ctx context.Context, request *PreviewFlowgraphRunResumeRequest) (*PreviewFlowgraphRunResumeResponse, error) {
	// Require run control and a read snapshot of this graph's World.
	if r.runControl == nil {
		return nil, errors.New("run control is not available")
	}
	ws, release, err := r.readState(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Verify the run belongs to this graph before computing the preview.
	if _, err := r.readOwnRun(ctx, ws, request.GetRunKey()); err != nil {
		return nil, err
	}
	return r.runControl.PreviewResume(ctx, ws, request)
}

// PauseFlowgraphRun pauses a running or paused run of this graph at a safe point.
func (r *FlowgraphResource) PauseFlowgraphRun(ctx context.Context, request *PauseFlowgraphRunRequest) (*PauseFlowgraphRunResponse, error) {
	var resp *PauseFlowgraphRunResponse
	err := r.changeRun(ctx, request.GetRunKey(), func(control RunControl, ctx context.Context, ws world.WorldState) error {
		var err error
		resp, err = control.PauseRun(ctx, ws, request)
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// CancelFlowgraphRun ends a running or paused run of this graph.
func (r *FlowgraphResource) CancelFlowgraphRun(ctx context.Context, request *CancelFlowgraphRunRequest) (*CancelFlowgraphRunResponse, error) {
	err := r.changeRun(ctx, request.GetRunKey(), func(control RunControl, ctx context.Context, ws world.WorldState) error {
		return control.CancelRun(ctx, ws, request.GetRunKey())
	})
	if err != nil {
		return nil, err
	}
	return &CancelFlowgraphRunResponse{}, nil
}

// ResumeFlowgraphRun continues a paused run of this graph.
func (r *FlowgraphResource) ResumeFlowgraphRun(ctx context.Context, request *ResumeFlowgraphRunRequest) (*ResumeFlowgraphRunResponse, error) {
	err := r.changeRun(ctx, request.GetRunKey(), func(control RunControl, ctx context.Context, ws world.WorldState) error {
		return control.ResumeRun(ctx, ws, request)
	})
	if err != nil {
		return nil, err
	}
	return &ResumeFlowgraphRunResponse{}, nil
}

// changeRun applies one lifecycle change to a run of this graph in a write
// transaction and waits for the commit.
func (r *FlowgraphResource) changeRun(ctx context.Context, runKey string, change func(RunControl, context.Context, world.WorldState) error) error {
	// Require write authority and a run lifecycle.
	if r.ws.GetReadOnly() || r.engine == nil {
		return tx.ErrNotWrite
	}
	if r.runControl == nil {
		return errors.New("run control is not available")
	}

	// Change a run of this graph and wait for the commit.
	write, err := r.engine.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer write.Discard()
	if _, err := r.readOwnRun(ctx, write, runKey); err != nil {
		return err
	}
	if err := change(r.runControl, ctx, write); err != nil {
		return err
	}
	return write.Commit(ctx)
}
