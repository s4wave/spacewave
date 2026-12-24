package s4wave_sandbox_devcache

import (
	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// OutputName is the Step's output: the names of the filled tools.
	OutputName = "filled"
	// outputDir is where the fill writes OutputName in its sandbox.
	outputDir = "/run/cache-fill"
)

// FillNode returns the Flowgraph Step that fills the caches of session, the spec
// of a repository's development sandbox, as a sandbox Task of the Space spaceID.
// It runs again on every activation, since the caches are not an output Forge
// could reuse.
//
// Caches belong to one Worker, so place the run on the Worker that will run the
// session.
func FillNode(session *forge_sandbox.SandboxSpec, spaceID string) (*s4wave_flowgraph.FlowgraphNode, error) {
	// Configure the sandbox Task.
	spec, err := FillSpec(session)
	if err != nil {
		return nil, err
	}
	conf := &forge_lib_sandbox.Config{
		Spec:      spec,
		SpaceId:   spaceID,
		OutputDir: outputDir,
		Outputs:   []string{OutputName},
	}
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	encoded, err := conf.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal cache fill")
	}

	// Carry it in a Step whose output activates whatever waits for the caches.
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
			Target: &forge_target.Target{
				Outputs: []*forge_target.Output{{
					Name:       OutputName,
					OutputType: forge_target.OutputType_OutputType_EXEC,
					ExecOutput: OutputName,
				}},
				Exec: &forge_target.Exec{Controller: &configset.ControllerConfig{
					Id:     forge_lib_sandbox.ConfigID,
					Config: encoded,
				}},
			},
		}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{{
			Name:      OutputName,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    "activation",
		}},
	}, nil
}
