//go:build !js

package flowgraph_llm_test

import (
	"context"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_llm "github.com/s4wave/spacewave/sdk/flowgraph/llm"
)

// TestExecuteTransformRejectsNilResponse verifies that a completer returning a
// nil response without an error fails cleanly instead of panicking, and that a
// valid completion writes both the output port and spend blobs.
func TestExecuteTransformRejectsNilResponse(t *testing.T) {
	// Store one input blob in an isolated World testbed write transaction.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	wtx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("new write transaction: %v", err)
	}
	defer wtx.Discard()
	var inRef *block.BlockRef
	if err := wtx.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		if _, err := blob.BuildBlobWithBytes(ctx, []byte("hello world"), bcs); err != nil {
			return err
		}
		var err error
		inRef, _, err = btx.Write(ctx, true)
		return err
	}); err != nil {
		t.Fatalf("write input blob: %v", err)
	}
	inputs := forge_target.InputMap{
		flowgraph_llm.DefaultInputName: forge_target.NewInputValueInline(
			forge_value.NewValueWithBlockRef(flowgraph_llm.DefaultInputName, inRef),
		),
	}
	conf := &flowgraph_llm.LlmTransformConfig{Prompt: "summarize"}
	handle := &captureExecHandle{
		ExecControllerHandle: forge_target.ExecControllerHandleWithAccess(
			"llm-transform-test",
			"",
			wtx.AccessWorldState,
			nil,
		),
	}

	// Refuse a nil CompleteResponse without panicking or publishing outputs.
	err = flowgraph_llm.ExecuteTransform(
		ctx,
		conf,
		flowgraph_llm.CompleterFunc(func(context.Context, *flowgraph_llm.CompleteRequest) (*flowgraph_llm.CompleteResponse, error) {
			return nil, nil
		}),
		handle,
		inputs,
	)
	if err == nil || !strings.Contains(err.Error(), "nil response") {
		t.Fatalf("ExecuteTransform(nil response) err = %v, want nil response error", err)
	}
	if len(handle.outputs) != 0 {
		t.Fatalf("ExecuteTransform(nil response) published %d outputs, want 0", len(handle.outputs))
	}

	// Publish both the output port blob and spend blob for a valid response.
	err = flowgraph_llm.ExecuteTransform(
		ctx,
		conf,
		flowgraph_llm.CompleterFunc(func(_ context.Context, req *flowgraph_llm.CompleteRequest) (*flowgraph_llm.CompleteResponse, error) {
			if string(req.Inputs[flowgraph_llm.DefaultInputName]) != "hello world" {
				t.Fatalf("unexpected input bytes %q", string(req.Inputs[flowgraph_llm.DefaultInputName]))
			}
			return &flowgraph_llm.CompleteResponse{Output: []byte("summary"), Spend: 42}, nil
		}),
		handle,
		inputs,
	)
	if err != nil {
		t.Fatalf("ExecuteTransform(valid): %v", err)
	}
	if len(handle.outputs) != 2 {
		t.Fatalf("published %d outputs, want 2", len(handle.outputs))
	}
	if handle.outputs[0].GetName() != flowgraph_llm.DefaultOutputPort || handle.outputs[1].GetName() != s4wave_flowgraph.SpendOutputName {
		t.Fatalf("unexpected output names: %q, %q", handle.outputs[0].GetName(), handle.outputs[1].GetName())
	}
}
