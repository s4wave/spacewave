package s4wave_flowgraph

import "github.com/pkg/errors"

// Validate checks the node type and unique, directed ports.
func (n *FlowgraphNode) Validate() error {
	// Require a type and Step instructions that agree with that type.
	if n.GetTypeId() == "" {
		return errors.New("node type_id is required")
	}
	if (n.GetTypeId() == StepNodeTypeID) != (n.GetStep() != nil) {
		return errors.New("step instructions are required only for a step node")
	}
	if err := validateStepEffect(n.GetStep().GetEffect()); err != nil {
		return err
	}

	// An object sink writes one typed object, and no Device places it.
	if n.GetTypeId() == ObjectSinkNodeTypeID {
		if n.GetObjectKey() == "" || n.GetParameters()[ObjectSinkTypeParameter] == "" {
			return errors.New("an object sink needs an object key and a type parameter")
		}
		if n.GetRequirements() != nil {
			return errors.New("an object sink takes no requirements")
		}
	}

	// A read binds an object for a standing node to follow. A sink writes
	// its object, so it never reads.
	if n.GetReads() && (n.GetObjectKey() == "" || n.GetTypeId() == StepNodeTypeID || n.GetTypeId() == ObjectSinkNodeTypeID) {
		return errors.New("a read binding needs a standing node with an object key")
	}

	// Requirements reserve standing capacity. Steps use Forge Execution
	// admission.
	if n.GetRequirements() != nil && n.GetTypeId() == StepNodeTypeID {
		return errors.New("requirements are only supported on standing nodes")
	}

	// Require one identity and a data contract for each port.
	seen := make(map[string]struct{}, len(n.GetPorts()))
	for _, port := range n.GetPorts() {
		if !validID(port.GetName()) || port.GetTypeId() == "" {
			return errors.New("port name and type_id are required")
		}
		if _, exists := seen[port.GetName()]; exists {
			return errors.Errorf("duplicate port %q", port.GetName())
		}
		if n.GetTypeId() == StepNodeTypeID && (port.GetName() == SpendOutputName || port.GetName() == KeyOutputName || port.GetName() == ActivationContextInputName) {
			return errors.Errorf("step port name %q is reserved", port.GetName())
		}
		seen[port.GetName()] = struct{}{}
		switch port.GetDirection() {
		case FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT:
			if port.GetCondition() != "" {
				return errors.New("only Step outputs may have conditions")
			}
		case FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT:
			if n.GetTypeId() == ObjectSinkNodeTypeID {
				return errors.New("an object sink has only inputs")
			}
			if n.GetTypeId() != StepNodeTypeID && port.GetCondition() != "" {
				return errors.New("only Step outputs may have conditions")
			}
		default:
			return errors.New("port direction is required")
		}
	}
	return nil
}

// FindPort returns a port by name, or nil when it is absent.
func (n *FlowgraphNode) FindPort(name string) *FlowgraphPort {
	for _, port := range n.GetPorts() {
		if port.GetName() == name {
			return port
		}
	}
	return nil
}

// validateStepEffect checks that every declared FlowgraphEffectKind is known.
func validateStepEffect(effect *FlowgraphEffect) error {
	for _, kind := range effect.GetKinds() {
		switch kind {
		case FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL,
			FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND,
			FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL:
		default:
			return errors.Errorf("unknown step effect kind %v", kind)
		}
	}
	return nil
}
