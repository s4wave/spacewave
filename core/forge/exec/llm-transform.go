package space_exec

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	flowgraph_llm "github.com/s4wave/spacewave/sdk/flowgraph/llm"
	"github.com/sirupsen/logrus"
)

// llmTransformHandler adapts a flowgraph_llm.Completer to space_exec.Handler.
type llmTransformHandler struct {
	completer flowgraph_llm.Completer
	handle    forge_target.ExecControllerHandle
	inputs    forge_target.InputMap
	conf      *flowgraph_llm.LlmTransformConfig
}

// Execute runs the stateless LLM transform against the activation's input blobs.
func (h *llmTransformHandler) Execute(ctx context.Context) error {
	return flowgraph_llm.ExecuteTransform(ctx, h.conf, h.completer, h.handle, h.inputs)
}

// NewLlmTransformHandler returns a space_exec.HandlerFactory that executes
// LlmTransformConfig Steps using completer.
func NewLlmTransformHandler(completer flowgraph_llm.Completer) HandlerFactory {
	return func(
		_ context.Context,
		_ *logrus.Entry,
		_ world.WorldState,
		handle forge_target.ExecControllerHandle,
		inputs forge_target.InputMap,
		configData []byte,
	) (Handler, error) {
		conf := &flowgraph_llm.LlmTransformConfig{}
		if err := conf.UnmarshalVT(configData); err != nil {
			return nil, errors.Wrap(err, "unmarshal LlmTransformConfig")
		}
		if err := conf.Validate(); err != nil {
			return nil, err
		}
		return &llmTransformHandler{
			completer: completer,
			handle:    handle,
			inputs:    inputs,
			conf:      conf,
		}, nil
	}
}

// _ is a type assertion confirming llmTransformHandler implements Handler.
var _ Handler = (*llmTransformHandler)(nil)
