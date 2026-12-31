package flowgraph_run

import (
	"context"
	"io"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/world"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// valuePreviewLen bounds the bytes of plain data ReadValue returns.
const valuePreviewLen = 4096

// ReadValue reads the newest value a run carries on a connection of the graph
// it executes: one waiting at the input, else one a running activation holds,
// else the last one consumed. A standing run forgets the inputs of an activation
// that ended, so the last value it reports is the output the producing Step last
// sent. ReadValue returns at most valuePreviewLen bytes of data and reads no more
// than that.
func ReadValue(ctx context.Context, ws world.WorldState, runKey, connectionID string) (*s4wave_flowgraph.WatchFlowgraphValueResponse, error) {
	// Find the connection in the graph the run executes.
	obj, run, graph, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	conn := graph.GetConnections()[connectionID]
	if conn == nil {
		return nil, errors.Errorf("run %q executes revision %d, which has no connection %q", runKey, run.GetFlowgraphRevision(), connectionID)
	}

	// Pick the newest arrival on it and describe what it carries.
	arrival, state, err := newestArrival(ctx, ws, run, conn)
	if err != nil {
		return nil, err
	}
	resp := &s4wave_flowgraph.WatchFlowgraphValueResponse{State: state, Key: arrival.GetKey()}
	if arrival == nil {
		return resp, nil
	}
	if event := arrival.GetEvent(); event != nil {
		resp.ObjectKey = event.GetObjectKey()
		return resp, nil
	}
	return resp, readTaskValue(ctx, ws, arrival.GetTaskOutput(), resp)
}

// newestArrival returns the newest arrival that crossed conn, and where it is.
func newestArrival(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	conn *s4wave_flowgraph.FlowgraphConnection,
) (*s4wave_flowgraph.FlowgraphArrival, s4wave_flowgraph.FlowgraphValueState, error) {
	// Several connections may feed one input, so compare both ends.
	crossed := func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return arrival.GetNodeId() == conn.GetInputNode() && arrival.GetPort() == conn.GetInputPort() &&
			arrival.GetFromNode() == conn.GetOutputNode() && arrival.GetFromPort() == conn.GetOutputPort()
	}

	// Look at the waiting arrivals, newest first.
	for _, arrival := range slices.Backward(run.GetArrivals()) {
		if crossed(arrival) {
			return arrival, s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_WAITING, nil
		}
	}

	// Then at what activations took, preferring one still running.
	var consumed *s4wave_flowgraph.FlowgraphArrival
	for _, activation := range slices.Backward(run.GetActivations()) {
		taken := slices.Clone(activation.GetInputs())
		for _, input := range activation.GetInbox() {
			taken = append(taken, input.GetArrival())
		}
		for _, arrival := range slices.Backward(taken) {
			if !crossed(arrival) {
				continue
			}
			if !activation.GetDone() {
				return arrival, s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_IN_USE, nil
			}
			if consumed == nil {
				consumed = arrival
			}
		}
	}

	// Then at what the producer last sent, which a standing run still records.
	last := run.GetSettled()[conn.GetOutputNode()]
	if consumed == nil && last.GetOutput() == conn.GetOutputPort() {
		output, err := activationOutput(ctx, ws, last)
		if err != nil {
			return nil, s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_NONE, err
		}
		if output != nil {
			consumed = &s4wave_flowgraph.FlowgraphArrival{
				Key:    last.GetKey(),
				Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{TaskOutput: output},
			}
		}
	}
	if consumed == nil {
		return nil, s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_NONE, nil
	}
	return consumed, s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_CONSUMED, nil
}

// readTaskValue fills resp from the Task output an arrival refers to.
func readTaskValue(ctx context.Context, ws world.WorldState, source *s4wave_flowgraph.FlowgraphTaskOutput, resp *s4wave_flowgraph.WatchFlowgraphValueResponse) error {
	// Read the output's reference from its Task.
	resp.TaskKey = source.GetTaskKey()
	task, err := forge_task.LookupTaskBody(ctx, ws, source.GetTaskKey())
	if err != nil {
		return err
	}
	value, _ := task.GetValueSet().LookupOutput(source.GetOutputName())
	if value == nil || value.IsEmpty() {
		return nil
	}

	// A snapshot refers to a World object, which the person can open.
	if value.GetValueType() == forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT {
		resp.ObjectKey = value.GetWorldObjectSnapshot().GetKey()
		return nil
	}

	// Preview plain data. Any other block is a structured value, which has no
	// text to show, so a block that is not a whole blob is not an error.
	ref, err := value.ToBucketRef()
	if err != nil {
		return err
	}
	_, err = world.AccessObject(ctx, ws.AccessWorldState, ref, func(cursor *block.Cursor) error {
		// Read the first bytes of a whole blob.
		root, err := blob.UnmarshalBlob(ctx, cursor)
		if err != nil || root == nil || root.Validate() != nil {
			return ctx.Err()
		}
		reader, err := blob.NewReader(ctx, cursor)
		if err != nil {
			return err
		}
		defer reader.Close()
		resp.Preview, err = io.ReadAll(io.LimitReader(reader, valuePreviewLen))
		resp.Data, resp.Size = true, root.GetTotalSize()
		return err
	})
	return err
}
