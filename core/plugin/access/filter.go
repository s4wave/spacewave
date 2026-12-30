package plugin_access

import (
	"strings"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/core/space"
	resource "github.com/s4wave/spacewave/resource"
	resource_server "github.com/s4wave/spacewave/resource/server"
	"github.com/sirupsen/logrus"
)

// FilterOption customizes a plugin access InvokerFilter.
type FilterOption func(*filterConfig)

// filterConfig holds optional overrides for constructing a callerInvoker.
type filterConfig struct {
	// modeFn supplies the unlisted-service enforcement mode when set.
	modeFn func() Mode
}

// WithMode pins the filter's unlisted-service mode instead of reading
// UnlistedServiceModeEnv.
func WithMode(mode Mode) FilterOption {
	return func(cfg *filterConfig) {
		cfg.modeFn = func() Mode { return mode }
	}
}

// NewFilter returns the InvokerFilter that enforces the closed plugin access
// table on calls carrying a stamped PluginCaller outside the host set.
//
// Calls with no PluginCaller or with HostSet true pass through unchanged. A nil
// grant permits no Secret or session-gateway methods.
//
// The filter decides which methods a plugin may call, not which handles. The
// Resource server decides that: it lets a plugin outside the host set use only
// the resources of a client generation that the same plugin opened under the
// same binding key.
func NewFilter(le *logrus.Entry, grant PluginSecretGrant, opts ...FilterOption) resource_server.InvokerFilter {
	return NewBoundFilter(le, nil, grant, opts...)
}

// NewBoundFilter returns an InvokerFilter that enforces the closed plugin access
// table for a resource tree dedicated to fixedCaller, such as a Space-bound host
// service or an owner-lent World engine attached to a plugin. Its binding key
// must be the installation the plugin was admitted under, empty for a global
// one, because the filter compares it with PluginServedInvoker. When a stream
// already carries a PluginCaller on its context, that caller is evaluated;
// otherwise fixedCaller is evaluated.
func NewBoundFilter(
	le *logrus.Entry,
	fixedCaller *bldr_plugin.PluginCaller,
	grant PluginSecretGrant,
	opts ...FilterOption,
) resource_server.InvokerFilter {
	// Resolve optional filter overrides and the session-gateway grant view once.
	cfg := filterConfig{modeFn: DefaultMode}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	gwGrant, _ := grant.(PluginSessionGatewayGrant)
	return func(inv srpc.Invoker) srpc.Invoker {
		served, _ := inv.(PluginServedInvoker)
		return &callerInvoker{
			le:          le,
			fixedCaller: fixedCaller,
			grant:       grant,
			gateway:     gwGrant,
			modeFn:      cfg.modeFn,
			inv:         inv,
			served:      served,
		}
	}
}

// callerInvoker enforces the closed plugin access table for plugins outside the
// host set.
type callerInvoker struct {
	// le logs refused calls and log-only would-be refusals.
	le *logrus.Entry
	// fixedCaller supplies the plugin identity on bound resource trees whose
	// streams do not arrive through PluginRpc.
	fixedCaller *bldr_plugin.PluginCaller
	// grant decides whether a Space plugin may call Secret methods.
	grant PluginSecretGrant
	// gateway decides whether a Space plugin may call session-gateway methods.
	gateway PluginSessionGatewayGrant
	// modeFn returns the active enforcement mode for unlisted services.
	modeFn func() Mode
	// inv dispatches admitted calls to the underlying Resource.
	inv srpc.Invoker
	// served names the plugin serving inv, or is nil when the host serves it.
	served PluginServedInvoker
}

// InvokeMethod evaluates non-host plugin callers against the closed table,
// enforces fail-closed refusal (or structured would-be-refusal logging in
// ModeLogOnly) for unlisted services a plugin does not serve itself, and marks
// session-gateway approved callers on the stream context. It evaluates the
// calls nested in a ResourceRpc stream by the same rules.
func (i *callerInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Resolve the stamped plugin caller or fall back to the bound tree caller.
	caller := bldr_plugin.PluginCallerFromContext(strm.Context())
	if caller == nil {
		caller = i.fixedCaller
	}

	// Enforce the closed table for any caller outside the host set.
	var nested *nestedCallStream
	if caller != nil && !caller.GetHostSet() {
		key := Method(serviceID, methodID)
		if !i.admit(key, caller) {
			return true, errors.Wrap(ErrPluginCallerDenied, key.String())
		}
		if i.isSessionGateway(caller) {
			strm = srpc.NewStreamWithContext(strm, bldr_plugin.WithSessionGatewayApproved(strm.Context()))
		}
		if serviceID == resource.SRPCResourceServiceServiceID {
			nested = &nestedCallStream{Stream: strm, invoker: i, caller: caller, methodID: methodID}
			strm = nested
		}
	}

	// Dispatch admitted calls to the wrapped Resource invoker. A refused nested
	// call ends the stream, so report the refusal rather than the closed stream.
	handled, err := i.inv.InvokeMethod(serviceID, methodID, strm)
	if nested != nil {
		if refused := nested.refused.Load(); refused != nil {
			return true, *refused
		}
	}
	return handled, err
}

// admit evaluates key against the closed table for caller and emits structured
// logs on refusals and log-only would-be refusals.
func (i *callerInvoker) admit(key MethodKey, caller *bldr_plugin.PluginCaller) bool {
	// Check the closed table first on the zero-allocation hot path.
	policy, listed := methodPolicies[key]
	if listed {
		if i.policyAdmits(policy, caller) {
			return true
		}
		i.logDecision(logrus.InfoLevel, key, caller, policy.String(), "refuse", "refused method to plugin")
		return false
	}

	// Refuse blank identifiers and identifiers with control bytes in every mode,
	// whoever serves the Resource. StarPC muxes and generated handlers treat an
	// empty service ID as a wildcard across every registered service, which
	// would bypass the table. No table entry has such an identifier, so the
	// check waits for a table miss.
	if !validIdentifier(key.ServiceID) || !validIdentifier(key.MethodID) {
		i.logDecision(logrus.InfoLevel, key, caller, "invalid-method", "refuse", "refused invalid service or method id to plugin")
		return false
	}

	// Unlisted methods on an already-known service always fail closed.
	if _, known := knownServices[key.ServiceID]; known {
		i.logDecision(logrus.InfoLevel, key, caller, "unlisted-method", "refuse", "refused unlisted method on known service to plugin")
		return false
	}

	// A plugin may call an unlisted service on a Resource it serves itself. Of
	// the Resource service only the methods whose nested calls this filter
	// evaluates pass: ResourceAttach would carry calls it cannot see.
	if i.servedByCaller(caller) {
		if key.ServiceID != resource.SRPCResourceServiceServiceID || key.MethodID == "ResourceClient" || key.MethodID == resourceRPCMethodID {
			return true
		}
		i.logDecision(logrus.InfoLevel, key, caller, "nested-resource", "refuse", "refused uninspected nested resource method to plugin")
		return false
	}

	// Unlisted services fail closed by default, or log and pass in ModeLogOnly.
	mode := i.modeFn()
	if mode == ModeLogOnly {
		i.logDecision(logrus.WarnLevel, key, caller, "unlisted-service", "would-refuse", "would refuse unlisted service to plugin")
		return true
	}
	i.logDecision(logrus.InfoLevel, key, caller, "unlisted-service", "refuse", "refused unlisted service to plugin")
	return false
}

// servedByCaller reports whether caller itself serves the wrapped Resource:
// the same plugin in the same installation. A caller or a registration without
// an installation never matches, since nothing proves which plugin made it.
func (i *callerInvoker) servedByCaller(caller *bldr_plugin.PluginCaller) bool {
	if i.served == nil || caller.GetPluginId() == "" || caller.GetBindingKey() == "" {
		return false
	}
	pluginID, instanceKey := i.served.ServingPlugin()
	return pluginID == caller.GetPluginId() && instanceKey == caller.GetBindingKey()
}

// validIdentifier reports whether a service or method ID is non-blank and free
// of ASCII control bytes.
func validIdentifier(id string) bool {
	if strings.ContainsFunc(id, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) {
		return false
	}
	return strings.TrimSpace(id) != ""
}

// policyAdmits reports whether an explicitly classified policy admits caller.
func (i *callerInvoker) policyAdmits(policy Policy, caller *bldr_plugin.PluginCaller) bool {
	switch policy {
	case PolicyAnyPlugin:
		return true
	case PolicySecretGrant:
		return i.grantedSecret(caller)
	case PolicyGatewayGrant:
		return i.isSessionGateway(caller)
	default:
		return false
	}
}

// grantedSecret reports whether the Space Secret grant admits caller.
func (i *callerInvoker) grantedSecret(caller *bldr_plugin.PluginCaller) bool {
	if i.grant == nil {
		return false
	}
	spaceID, ok := space.SpaceIdFromEngineId(caller.GetBindingKey())
	return ok && i.grant.PermitsSecretPlugin(spaceID, caller.GetPluginId())
}

// isSessionGateway reports whether caller holds Device-local session-gateway
// approval for the Space its binding names.
func (i *callerInvoker) isSessionGateway(caller *bldr_plugin.PluginCaller) bool {
	if i.gateway == nil {
		return false
	}
	spaceID, ok := space.SpaceIdFromEngineId(caller.GetBindingKey())
	return ok && i.gateway.PermitsSessionGatewayPlugin(spaceID, caller.GetPluginId())
}

// logDecision emits a structured refusal or would-be-refusal log entry.
func (i *callerInvoker) logDecision(
	level logrus.Level,
	key MethodKey,
	caller *bldr_plugin.PluginCaller,
	reason, action, msg string,
) {
	// Skip structured logging when no logger was injected.
	if i.le == nil {
		return
	}

	// Attach service, method, plugin, Space, and mode fields to the entry.
	spaceID, _ := space.SpaceIdFromEngineId(caller.GetBindingKey())
	entry := i.le.WithFields(logrus.Fields{
		"service":     key.ServiceID,
		"method":      key.String(),
		"rpc-method":  key.MethodID,
		"plugin-id":   caller.GetPluginId(),
		"space-id":    spaceID,
		"binding-key": caller.GetBindingKey(),
		"policy":      reason,
		"action":      action,
		"mode":        i.modeFn().String(),
	})
	if level == logrus.WarnLevel {
		entry.Warn(msg)
		return
	}
	entry.Info(msg)
}

// _ is a type assertion
var _ srpc.Invoker = (*callerInvoker)(nil)
