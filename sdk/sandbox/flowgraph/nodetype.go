// Package s4wave_sandbox_flowgraph implements the spacewave/sandbox Flowgraph
// standing node type, emitting FlowgraphRequirements (CPU, memory, runtime
// backend, and GPU cards) for requirement-based placement on Forge Workers.
package s4wave_sandbox_flowgraph

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
)

// NodeTypeID is the Flowgraph standing node type identifier for a kept
// spacewave/sandbox World object.
const NodeTypeID = s4wave_sandbox.SandboxTypeID

// Standing node parameters for a spacewave/sandbox Flowgraph node.
const (
	// ParamMilliCPU overrides the reserved CPU in thousandths of a core.
	ParamMilliCPU = "milli_cpu"
	// ParamMemoryBytes overrides the reserved memory in bytes.
	ParamMemoryBytes = "memory_bytes"
	// ParamBackend selects the Forge sandbox backend ("bwrap", "s4fs-ns",
	// "docker", "kvm-qemu", or "wasm-vm").
	ParamBackend = "backend"
	// ParamCards requests whole graphics cards as a decimal count.
	ParamCards = "cards"
	// ParamCardVendor optionally filters requested graphics cards by vendor.
	ParamCardVendor = "card_vendor"
)

// NodeType is the Flowgraph standing node type for kept spacewave/sandbox
// objects. It validates placement requirements (CPU, memory, backend, and GPU
// cards) and compiles to no local controller entries because the Forge Worker
// executes the sandbox from the bound World object.
type NodeType struct{}

// GetDisplayName returns the human-readable name shown for the standing node.
func (NodeType) GetDisplayName() string {
	return "Sandbox"
}

// GetPorts returns no ports because viewers and callers reach a sandbox
// through its bound spacewave/sandbox World object and attachments.
func (NodeType) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return nil
}

// GetConfigIDs returns no config IDs because Forge Workers reconcile placed
// sandbox standing nodes directly.
func (NodeType) GetConfigIDs() []string {
	return nil
}

// Compile validates the standing sandbox node's binding and placement
// requirements.
func (NodeType) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	if node == nil || node.Node == nil {
		return nil, errors.New("sandbox node is required")
	}
	if err := ValidateNode(node.Node); err != nil {
		return nil, err
	}
	return nil, nil
}

// RequirementsFromSpec derives FlowgraphRequirements (CPU, memory, backend,
// GPU cards, match labels, and replicas) from a SandboxSpec for requirement-
// based placement on Forge Workers.
func RequirementsFromSpec(
	spec *forge_sandbox.SandboxSpec,
	replicas uint32,
	matchLabels map[string]string,
) (*s4wave_flowgraph.FlowgraphRequirements, error) {
	// Validate the spec before deriving placement requirements.
	if spec == nil {
		return nil, forge_sandbox.ErrSpecRequired
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	// Populate CPU, memory, backend, optional GPU cards, and match labels.
	req := &s4wave_flowgraph.FlowgraphRequirements{
		MilliCpu:       spec.GetMilliCpu(),
		MemoryBytes:    spec.GetMemoryBytes(),
		RuntimeBackend: s4wave_sandbox.BackendIDFromSpec(spec),
		Replicas:       replicas,
	}
	if cards := spec.GetCapabilities().GetGpuCards(); cards.GetCount() > 0 {
		req.Cards = cards.CloneVT()
	}
	if len(matchLabels) > 0 {
		req.MatchLabels = make(map[string]string, len(matchLabels))
		maps.Copy(req.MatchLabels, matchLabels)
	}
	return req, nil
}

// BuildNode constructs a Flowgraph standing node bound to objectKey with
// FlowgraphRequirements derived from spec.
func BuildNode(
	objectKey string,
	spec *forge_sandbox.SandboxSpec,
	replicas uint32,
	matchLabels map[string]string,
) (*s4wave_flowgraph.FlowgraphNode, error) {
	// Require a sandbox World object key and valid placement requirements.
	if strings.TrimSpace(objectKey) == "" {
		return nil, errors.New("sandbox object_key is required")
	}
	reqs, err := RequirementsFromSpec(spec, replicas, matchLabels)
	if err != nil {
		return nil, err
	}

	// Mirror key placement hints into parameters for readable node inspection.
	params := make(map[string]string, 4)
	if reqs.GetRuntimeBackend() != "" {
		params[ParamBackend] = reqs.GetRuntimeBackend()
	}
	if reqs.GetMilliCpu() > 0 {
		params[ParamMilliCPU] = strconv.FormatUint(reqs.GetMilliCpu(), 10)
	}
	if reqs.GetMemoryBytes() > 0 {
		params[ParamMemoryBytes] = strconv.FormatUint(reqs.GetMemoryBytes(), 10)
	}
	if count := reqs.GetCards().GetCount(); count > 0 {
		params[ParamCards] = strconv.FormatUint(uint64(count), 10)
	}
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId:     NodeTypeID,
		ObjectKey:  objectKey,
		Parameters: params,
	}
	if reqs != nil {
		node.RequirementsPresence = &s4wave_flowgraph.FlowgraphNode_Requirements{Requirements: reqs}
	}
	return node, nil
}

// ValidateNode validates a spacewave/sandbox FlowgraphNode's object binding,
// parameters, and FlowgraphRequirements.
func ValidateNode(node *s4wave_flowgraph.FlowgraphNode) error {
	// Require a bound spacewave/sandbox object key.
	if node == nil {
		return errors.New("sandbox node is required")
	}
	if strings.TrimSpace(node.GetObjectKey()) == "" {
		return errors.New("sandbox standing node must bind a spacewave/sandbox object_key")
	}

	// Validate backend parameter and requirement consistency.
	params := node.GetParameters()
	if backend := strings.TrimSpace(params[ParamBackend]); backend != "" {
		if !isKnownBackend(backend) {
			return errors.Errorf("unknown sandbox backend %q", backend)
		}
	}
	if backend := strings.TrimSpace(node.GetRequirements().GetRuntimeBackend()); backend != "" && !isKnownBackend(backend) {
		return errors.Errorf("unknown sandbox runtime_backend %q", backend)
	}

	// Validate numeric CPU, memory, and GPU card parameters when present.
	if raw := strings.TrimSpace(params[ParamMilliCPU]); raw != "" {
		if _, err := strconv.ParseUint(raw, 10, 64); err != nil {
			return errors.Wrapf(err, "invalid %s", ParamMilliCPU)
		}
	}
	if raw := strings.TrimSpace(params[ParamMemoryBytes]); raw != "" {
		if _, err := strconv.ParseUint(raw, 10, 64); err != nil {
			return errors.Wrapf(err, "invalid %s", ParamMemoryBytes)
		}
	}
	if raw := strings.TrimSpace(params[ParamCards]); raw != "" {
		if _, err := strconv.ParseUint(raw, 10, 32); err != nil {
			return errors.Wrapf(err, "invalid %s", ParamCards)
		}
	}
	return nil
}

// RequirementsFromParameters constructs FlowgraphRequirements from node
// parameters when requirements are not explicitly populated on the node.
func RequirementsFromParameters(params map[string]string) (*s4wave_flowgraph.FlowgraphRequirements, error) {
	// Parse optional CPU, memory, backend, and GPU card parameters.
	reqs := &s4wave_flowgraph.FlowgraphRequirements{}
	if backend := strings.TrimSpace(params[ParamBackend]); backend != "" {
		if !isKnownBackend(backend) {
			return nil, errors.Errorf("unknown sandbox backend %q", backend)
		}
		reqs.RuntimeBackend = backend
	}
	if raw := strings.TrimSpace(params[ParamMilliCPU]); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, errors.Wrapf(err, "invalid %s", ParamMilliCPU)
		}
		reqs.MilliCpu = v
	}
	if raw := strings.TrimSpace(params[ParamMemoryBytes]); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return nil, errors.Wrapf(err, "invalid %s", ParamMemoryBytes)
		}
		reqs.MemoryBytes = v
	}
	if raw := strings.TrimSpace(params[ParamCards]); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return nil, errors.Wrapf(err, "invalid %s", ParamCards)
		}
		if v > 0 {
			reqs.Cards = &s4wave_device.GraphicsCardRequest{
				Count: uint32(v),
			}
		}
	}
	return reqs, nil
}

// isKnownBackend reports whether backend matches one of the five canonical
// Forge sandbox backends.
func isKnownBackend(backend string) bool {
	switch backend {
	case forge_sandbox.BackendBwrap,
		forge_sandbox.BackendS4fsNs,
		forge_sandbox.BackendDocker,
		forge_sandbox.BackendKvmQemu,
		forge_sandbox.BackendWasmVm:
		return true
	default:
		return false
	}
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = NodeType{}
