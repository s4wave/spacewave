package bldr_plugin

import (
	"context"
	"encoding/base64"
	"runtime/pprof"

	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// ComponentID encodes the caller as the PluginRpc component ID the host opens
// on the target plugin. parsePluginCallerComponentID decodes it.
func (c *PluginCaller) ComponentID() string {
	data, _ := c.MarshalVT()
	return base64.RawURLEncoding.EncodeToString(data)
}

// parsePluginCallerComponentID decodes a PluginRpc component ID into the
// caller the host stamped on it. It refuses an ID that does not decode or
// identifies no valid plugin.
func parsePluginCallerComponentID(componentID string) (*PluginCaller, error) {
	// Decode the message and require a valid caller plugin ID.
	data, err := base64.RawURLEncoding.DecodeString(componentID)
	if err != nil {
		return nil, errors.Wrap(err, "decode plugin caller")
	}
	caller := &PluginCaller{}
	if err := caller.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "decode plugin caller")
	}
	if err := ValidatePluginID(caller.GetPluginId(), false); err != nil {
		return nil, errors.Wrap(err, "plugin caller")
	}
	return caller, nil
}

// pluginCallerKey is the context key for the PluginCaller.
type pluginCallerKey struct{}

// sessionGatewayApprovedKey is the context key recording that spacewave-core's
// root plugin filter admitted the caller under Device-local session-gateway
// approval. It is set only inside the core process and never read from the wire.
type sessionGatewayApprovedKey struct{}

// WithPluginCaller returns ctx carrying caller and its matching Resource
// server caller scope.
func WithPluginCaller(ctx context.Context, caller *PluginCaller) context.Context {
	ctx = context.WithValue(ctx, pluginCallerKey{}, caller)
	if caller == nil {
		return resource_server.WithCallerScope(ctx, nil)
	}
	return resource_server.WithCallerScope(ctx, &resource_server.CallerScope{
		CallerID:     caller.GetPluginId(),
		BindingKey:   caller.GetBindingKey(),
		Unrestricted: caller.GetHostSet(),
	})
}

// PluginCallerFromContext returns the plugin that made the call ctx belongs
// to, or nil for a call that did not arrive through PluginRpc.
func PluginCallerFromContext(ctx context.Context) *PluginCaller {
	caller, _ := ctx.Value(pluginCallerKey{}).(*PluginCaller)
	return caller
}

// PluginCallerParamValues returns all values stamped under key in caller's
// cross_space_params. An empty result means no restriction was stamped for key.
func PluginCallerParamValues(caller *PluginCaller, key string) []string {
	// Collect matching values in order without mutating caller.
	if caller == nil || key == "" {
		return nil
	}
	var out []string
	for _, p := range caller.GetCrossSpaceParams() {
		if p.GetKey() == key && p.GetValue() != "" {
			out = append(out, p.GetValue())
		}
	}
	return out
}

// WithSessionGatewayApproved marks ctx as admitted by Device-local
// session-gateway policy for cross-account Session and Space access.
func WithSessionGatewayApproved(ctx context.Context) context.Context {
	return context.WithValue(ctx, sessionGatewayApprovedKey{}, true)
}

// SessionGatewayApprovedFromContext reports whether core's root plugin filter
// marked ctx as holding Device-local session-gateway approval.
func SessionGatewayApprovedFromContext(ctx context.Context) bool {
	approved, _ := ctx.Value(sessionGatewayApprovedKey{}).(bool)
	return approved
}

// ServePluginRpc serves a PluginRpc stream with the invoker for its caller.
// It refuses a stream whose component ID is not a host-stamped caller. Every
// call the invoker serves carries the caller on its stream context, and so
// does every stream nested beneath it, such as a Resource's calls.
func ServePluginRpc(strm rpcstream.RpcStream, invokerFor func(caller *PluginCaller) srpc.Invoker) error {
	return servePluginRpcStream(strm, func(componentID string) (srpc.Invoker, error) {
		caller, err := parsePluginCallerComponentID(componentID)
		if err != nil {
			return nil, err
		}
		return &pluginCallerInvoker{caller: caller, inv: invokerFor(caller)}, nil
	})
}

// pluginCallerInvoker puts its caller on the context of each call it serves.
type pluginCallerInvoker struct {
	caller *PluginCaller
	inv    srpc.Invoker
}

// InvokeMethod serves the call with the caller on its stream context. The
// call runs under the pprof label plugin=<plugin id>, and the label rides on
// the stream context, so a nested pprof.Do such as the Resource server's rpc
// label keeps it and a CPU profile splits each RPC's cost by calling plugin.
func (i *pluginCallerInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (handled bool, err error) {
	ctx := WithPluginCaller(strm.Context(), i.caller)
	pprof.Do(ctx, pprof.Labels("plugin", i.caller.GetPluginId()), func(ctx context.Context) {
		handled, err = i.inv.InvokeMethod(serviceID, methodID, srpc.NewStreamWithContext(strm, ctx))
	})
	return handled, err
}

// _ is a type assertion
var _ srpc.Invoker = (*pluginCallerInvoker)(nil)
