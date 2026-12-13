package flowgraph_llm

import (
	"context"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// ConfigID identifies the standard stateless LLM transform Step controller.
const ConfigID = "space-exec/llm-transform"

// DefaultInputName is the default Forge input port name when InputNames is empty.
const DefaultInputName = "in"

// DefaultOutputPort is the default Flowgraph output port name when OutputPort is empty.
const DefaultOutputPort = "out"

// CompleteRequest carries the Step config and resolved input blobs to a provider.
type CompleteRequest struct {
	// Config holds the authored LlmTransformConfig for this activation.
	Config *LlmTransformConfig
	// Inputs maps each requested input port name to its raw blob bytes.
	Inputs map[string][]byte
}

// CompleteResponse carries the provider's generated output blob and reported spend.
type CompleteResponse struct {
	// Output holds the generated text or HTML bytes written to the output port.
	Output []byte
	// Spend reports the activation's spend units for FlowgraphBound.max_spend.
	Spend uint64
}

// Completer executes one stateless LLM completion call for a provider plugin.
type Completer interface {
	// Complete runs one stateless model call against req and returns its output and spend.
	Complete(ctx context.Context, req *CompleteRequest) (*CompleteResponse, error)
}

// CompleterFunc adapts an ordinary function to the Completer interface.
type CompleterFunc func(ctx context.Context, req *CompleteRequest) (*CompleteResponse, error)

// Complete invokes f(ctx, req).
func (f CompleterFunc) Complete(ctx context.Context, req *CompleteRequest) (*CompleteResponse, error) {
	return f(ctx, req)
}

// GetConfigID identifies this execution configuration.
func (*LlmTransformConfig) GetConfigID() string {
	return ConfigID
}

// Validate checks that Prompt is non-empty.
func (c *LlmTransformConfig) Validate() error {
	if strings.TrimSpace(c.GetPrompt()) == "" {
		return errors.New("llm-transform requires a non-empty prompt")
	}
	return nil
}

// EqualsConfig compares two LlmTransformConfig values for controller equality.
func (c *LlmTransformConfig) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*LlmTransformConfig)
	return ok && c.EqualVT(oc)
}

// EffectiveInputNames returns InputNames or [DefaultInputName] when empty.
func (c *LlmTransformConfig) EffectiveInputNames() []string {
	if len(c.GetInputNames()) > 0 {
		return c.GetInputNames()
	}
	return []string{DefaultInputName}
}

// EffectiveOutputPort returns OutputPort or DefaultOutputPort when empty.
func (c *LlmTransformConfig) EffectiveOutputPort() string {
	if p := strings.TrimSpace(c.GetOutputPort()); p != "" {
		return p
	}
	return DefaultOutputPort
}

// BuildTarget constructs a Forge Target executing conf directly with ConfigID
// and ReuseOutputs enabled by default. Provider plugins that bridge through
// space-exec/plugin can wrap conf.MarshalVT() in PluginExecConfig and reuse the
// same Outputs and ReuseOutputs settings.
func BuildTarget(conf *LlmTransformConfig, reuseOutputs bool) (*forge_target.Target, error) {
	// Validate and serialize the LlmTransformConfig payload.
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	encoded, err := conf.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal LlmTransformConfig")
	}

	// Declare the chosen output port and optional spend output.
	outPort := conf.EffectiveOutputPort()
	return &forge_target.Target{
		Outputs: []*forge_target.Output{
			{Name: outPort, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: outPort},
			{Name: s4wave_flowgraph.SpendOutputName, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: s4wave_flowgraph.SpendOutputName},
		},
		Exec: &forge_target.Exec{
			Controller: &configset.ControllerConfig{
				Id:     ConfigID,
				Config: encoded,
			},
			ReuseOutputs: reuseOutputs,
		},
	}, nil
}

// ExecuteTransform reads the configured input blobs, invokes completer, stores
// the output and spend blobs in the execution's World stage, and publishes them.
func ExecuteTransform(
	ctx context.Context,
	conf *LlmTransformConfig,
	completer Completer,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
) error {
	// Validate the transform config and completer before reading inputs.
	if err := conf.Validate(); err != nil {
		return err
	}
	if completer == nil {
		return errors.New("llm-transform completer is required")
	}

	// Read every configured input blob into memory for the stateless provider call.
	inNames := conf.EffectiveInputNames()
	resolved := make(map[string][]byte, len(inNames))
	for _, name := range inNames {
		data, err := readTransformBlob(ctx, handle, inputs, name)
		if err != nil {
			return err
		}
		resolved[name] = data
	}

	// Invoke the stateless provider completer.
	resp, err := completer.Complete(ctx, &CompleteRequest{
		Config: conf.CloneVT(),
		Inputs: resolved,
	})
	if err != nil {
		return errors.Wrap(err, "llm-transform complete")
	}

	// Write the output blob and optional spend blob into the execution's stage.
	var outRef, spendRef *block.BlockRef
	if err := handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Store the generated output bytes as a standalone blob.
		var werr error
		outRef, werr = writeTransformBlob(ctx, cs, resp.Output)
		if werr != nil {
			return werr
		}

		// Store the decimal spend blob when the provider reported nonzero spend.
		if resp.Spend > 0 {
			spendBytes := []byte(strconv.FormatUint(resp.Spend, 10))
			spendRef, werr = writeTransformBlob(ctx, cs, spendBytes)
			if werr != nil {
				return werr
			}
		}
		return nil
	}); err != nil {
		return err
	}

	// Publish the output port blob and optional spend blob.
	outPort := conf.EffectiveOutputPort()
	outputs := forge_value.ValueSlice{
		forge_value.NewValueWithBlockRef(outPort, outRef),
	}
	if spendRef != nil {
		outputs = append(outputs, forge_value.NewValueWithBlockRef(s4wave_flowgraph.SpendOutputName, spendRef))
	}
	return handle.SetOutputs(ctx, outputs, true)
}

// readTransformBlob reads a single named blob input through handle.
func readTransformBlob(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	inputs forge_target.InputMap,
	name string,
) ([]byte, error) {
	// Resolve the Forge input value.
	raw, ok := inputs[name]
	if !ok {
		return nil, errors.Errorf("missing llm-transform input %q", name)
	}
	val, err := forge_target.InputValueToValue(raw)
	if err != nil {
		return nil, errors.Wrapf(err, "resolve llm-transform input %q", name)
	}
	if val == nil || val.IsEmpty() {
		return nil, errors.Errorf("llm-transform input %q is empty", name)
	}

	// Fetch the blob bytes through the handle's storage access.
	var data []byte
	if _, err := forge_target.AccessValue(ctx, handle, val, func(cursor *block.Cursor) error {
		var ferr error
		data, ferr = blob.FetchToBytes(ctx, cursor)
		return ferr
	}); err != nil {
		return nil, errors.Wrapf(err, "read llm-transform input %q", name)
	}
	return data, nil
}

// writeTransformBlob stores data as a standalone blob block under cs.
func writeTransformBlob(ctx context.Context, cs *bucket_lookup.Cursor, data []byte) (*block.BlockRef, error) {
	btx, bcs := cs.BuildTransactionAtRef(nil, nil)
	if _, err := blob.BuildBlobWithBytes(ctx, data, bcs); err != nil {
		return nil, err
	}
	ref, _, err := btx.Write(ctx, true)
	return ref, err
}

// _ is a type assertion confirming LlmTransformConfig implements config.Config.
var _ config.Config = (*LlmTransformConfig)(nil)
