package resource_flowgraph_registry

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	stream_srpc_server_lookup "github.com/s4wave/spacewave/net/stream/srpc/server/lookup"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_registry "github.com/s4wave/spacewave/sdk/flowgraph/registry"
)

// compileTimeout bounds one plugin Compile call, because the Device reconciles
// every node on one loop and an unresponsive plugin would stall all of them.
const compileTimeout = 30 * time.Second

// nodeTypeProxy compiles placements through a plugin's retained Resource capability.
type nodeTypeProxy struct {
	// b resolves compiled core controller config constructors on the daemon bus.
	b bus.Bus
	// reg is the registration whose plugin compiles and runs the node.
	reg *nodeTypeRegistration
	// client invokes the registering plugin's compiler.
	client flowgraph_registry.SRPCNodeTypeResourceServiceClient
	// configIDs is the set of declared controller config IDs.
	configIDs map[string]struct{}
	// pluginConfigIDs is the set of config IDs that run inside the plugin.
	pluginConfigIDs map[string]struct{}
}

// newNodeTypeProxy constructs a compiler bound to one registration lifetime.
func newNodeTypeProxy(b bus.Bus, reg *nodeTypeRegistration) *nodeTypeProxy {
	return &nodeTypeProxy{
		b:               b,
		reg:             reg,
		client:          flowgraph_registry.NewSRPCNodeTypeResourceServiceClient(reg.client),
		configIDs:       idSet(reg.metadata.GetConfigIds()),
		pluginConfigIDs: idSet(reg.metadata.GetPluginConfigIds()),
	}
}

// GetDisplayName returns the plugin's display name.
func (p *nodeTypeProxy) GetDisplayName() string {
	return p.reg.metadata.GetDisplayName()
}

// GetPorts returns an independent copy of the declared endpoints.
func (p *nodeTypeProxy) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return p.reg.metadata.CloneVT().GetPorts()
}

// GetConfigIDs returns an independent copy of the allowed controller config IDs.
func (p *nodeTypeProxy) GetConfigIDs() []string {
	return slices.Clone(p.reg.metadata.GetConfigIds())
}

// Compile invokes the plugin and decodes only its declared controller config IDs.
func (p *nodeTypeProxy) Compile(ctx context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	// Cancel the call when the Device or the registration ends, or the plugin stalls.
	ctx, cancel := context.WithTimeout(ctx, compileTimeout)
	defer cancel()
	stop := context.AfterFunc(p.reg.ctx, cancel)
	defer stop()
	if err := p.reg.ctx.Err(); err != nil {
		return nil, err
	}

	// Send the authored node with the Device and remote placement identities.
	resp, err := p.client.Compile(ctx, flowgraph_registry.NewCompileRequest(node))
	if err != nil {
		return nil, err
	}

	// Index this node's stream ports once for the compiled lookup servers.
	ports := make(map[string]struct{}, len(node.Node.GetPorts()))
	for _, port := range node.Node.GetPorts() {
		if port.GetTypeId() == "stream" {
			ports[port.GetName()] = struct{}{}
		}
	}

	// Check declarations, then bind plugin configs to this registration and
	// resolve core configs on the host bus.
	entries := make(map[string]config.Config, len(resp.GetEntries()))
	for name, encoded := range resp.GetEntries() {
		if name == "" || encoded == nil {
			return nil, errors.New("plugin returned an invalid node entry")
		}
		switch p.classifyCompiledEntry(encoded.GetId()) {
		case compiledEntryUndeclared:
			return nil, errors.Errorf("plugin emitted undeclared config ID %q", encoded.GetId())
		case compiledEntryPlugin:
			entries[name] = &pluginConfig{configID: encoded.GetId(), data: bytes.Clone(encoded.GetConfig()), reg: p.reg}
			continue
		case compiledEntryCore:
		}
		resolved, err := encoded.Resolve(ctx, p.b)
		if err != nil {
			return nil, err
		}
		conf := resolved.GetConfig()
		if lookup, ok := conf.(*stream_srpc_server_lookup.Config); ok && len(p.reg.metadata.GetPluginServiceIds()) != 0 {
			if err := p.bindPluginPortLookup(lookup, node, ports); err != nil {
				return nil, err
			}
		}
		entries[name] = conf
	}
	return entries, nil
}

// compiledEntryKind classifies a compiled config ID against the registration.
type compiledEntryKind uint8

const (
	// compiledEntryUndeclared marks a config ID the plugin did not declare.
	compiledEntryUndeclared compiledEntryKind = iota
	// compiledEntryPlugin marks a config ID served by the plugin registration.
	compiledEntryPlugin
	// compiledEntryCore marks a core config ID resolved on the host bus.
	compiledEntryCore
)

// classifyCompiledEntry classifies configID against p's declared config sets.
func (p *nodeTypeProxy) classifyCompiledEntry(configID string) compiledEntryKind {
	if _, ok := p.configIDs[configID]; !ok {
		return compiledEntryUndeclared
	}
	if _, ok := p.pluginConfigIDs[configID]; ok {
		return compiledEntryPlugin
	}
	return compiledEntryCore
}

// bindPluginPortLookup validates and scopes a plugin stream port lookup config.
func (p *nodeTypeProxy) bindPluginPortLookup(
	lookup *stream_srpc_server_lookup.Config,
	node *s4wave_flowgraph.PlacedFlowgraphNode,
	ports map[string]struct{},
) error {
	// Require this node's authored stream port before binding its route.
	port, found := strings.CutPrefix(lookup.GetServerId(), "spacewave/"+node.FlowgraphKey+"/"+node.NodeID+"/")
	expected, portErr := s4wave_flowgraph.NodePortProtocolID(node.FlowgraphKey, node.NodeID, port)
	_, declared := ports[port]
	if !found || portErr != nil || string(expected) != lookup.GetServerId() || !declared {
		return errors.New("plugin lookup must serve this node's stream port")
	}

	// Bind the port route to the registration that compiled it.
	if len(lookup.GetProtocolIds()) != 1 ||
		lookup.GetServerId() != lookup.GetProtocolIds()[0] ||
		!slices.Equal(lookup.GetPeerIds(), []string{node.DevicePeerID}) {
		return errors.New("plugin port lookup must name one protocol, its server ID and the Device peer")
	}
	lookup.ServerId = "flowgraph-plugin/" + strconv.FormatUint(uint64(p.reg.id), 10) + "/" + lookup.ServerId
	return nil
}

// idSet returns the set of ids.
func idSet(ids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

// _ is a type assertion.
var _ s4wave_flowgraph.FlowgraphNodeType = (*nodeTypeProxy)(nil)
