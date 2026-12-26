package resource_root

import (
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	space "github.com/s4wave/spacewave/core/space"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
	s4wave_cdn "github.com/s4wave/spacewave/sdk/cdn"
	s4wave_debugdb "github.com/s4wave/spacewave/sdk/debugdb"
	s4wave_provider "github.com/s4wave/spacewave/sdk/provider"
	s4wave_provider_local "github.com/s4wave/spacewave/sdk/provider/local"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_root "github.com/s4wave/spacewave/sdk/root"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_sobject "github.com/s4wave/spacewave/sdk/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	s4wave_trace "github.com/s4wave/spacewave/sdk/trace"
	"github.com/sirupsen/logrus"
)

// errPluginCallerDenied is returned for a denied call from a plugin outside
// the host set.
var errPluginCallerDenied = errors.New("not available to a plugin outside the host set")

// pluginCallerAllowListedServices names the core governance services on the
// root Resource tree whose methods are default-deny for any plugin outside the
// host set. Any new method added to one of these services is refused to
// non-host plugins until explicitly added to pluginCallerAllowedMethods,
// pluginCallerSecretMethods, or pluginCallerGatewayMethods.
var pluginCallerAllowListedServices = map[string]struct{}{
	s4wave_root.SRPCRootResourceServiceServiceID:                            {},
	s4wave_session.SRPCSessionResourceServiceServiceID:                      {},
	s4wave_session.SRPCSpacewaveSessionResourceServiceServiceID:             {},
	s4wave_session.SRPCSharedObjectSelfEnrollmentResourceServiceServiceID:   {},
	s4wave_account.SRPCAccountResourceServiceServiceID:                      {},
	s4wave_cdn.SRPCCdnResourceServiceServiceID:                              {},
	s4wave_debugdb.SRPCDebugDbResourceServiceServiceID:                      {},
	s4wave_debugdb.SRPCDebugDbBenchmarkServiceServiceID:                     {},
	s4wave_provider.SRPCProviderResourceServiceServiceID:                    {},
	s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID:         {},
	s4wave_provider_spacewave.SRPCSpacewaveProviderResourceServiceServiceID: {},
	s4wave_sobject.SRPCSharedObjectResourceServiceServiceID:                 {},
	s4wave_space.SRPCSpaceResourceServiceServiceID:                          {},
	s4wave_space.SRPCSpaceContentsResourceServiceServiceID:                  {},
	s4wave_status.SRPCSystemStatusServiceServiceID:                          {},
	s4wave_trace.SRPCTraceServiceServiceID:                                  {},
}

// pluginCallerAllowedMethods lists the methods on pluginCallerAllowListedServices
// that any plugin outside the host set may call. Account and Space handle-mint
// methods and enumerations in this set are further pinned or filtered to the
// caller's own Space and account unless the caller holds a session gateway grant.
var pluginCallerAllowedMethods = map[serviceMethodKey]struct{}{
	// Root: own-account session listing/mounting, stateless hash helpers, and
	// anonymous read-only CDN access.
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "MountSession"):      {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "MountSessionByIdx"): {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "ListSessions"):      {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "WatchSessions"):     {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "MarshalHash"):       {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "ParseHash"):         {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "HashSum"):           {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "HashValidate"):      {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "GetCdn"):            {},

	// CDN: read-only anonymous CDN Space discovery and mount; cross-Space image
	// copy takes caller-supplied session_idx and dst_space_id and stays refused.
	webMethod(s4wave_cdn.SRPCCdnResourceServiceServiceID, "GetCdnSpaceId"): {},
	webMethod(s4wave_cdn.SRPCCdnResourceServiceServiceID, "MountCdnSpace"): {},

	// Session: own-Space discovery, mounting, health, Space-scoped peer streams,
	// and own-Session status.
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "GetSessionInfo"):          {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "WatchResourcesList"):      {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "MountSharedObject"):       {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "WatchSharedObjectHealth"): {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "WatchSyncStatus"):         {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "WatchLockState"):          {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "WatchDisplayName"):        {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "AccessPeerTransport"):     {},

	// SharedObject: operations on a SharedObject handle the caller mounted, which
	// the Resource server enforces.
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "WatchSharedObjectHealth"):        {},
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "WatchSharedObjectParticipation"): {},
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "OpenReadCheckpoint"):             {},
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "MountSharedObjectBody"):          {},
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "GetSharedObjectTrim"):            {},
	webMethod(s4wave_sobject.SRPCSharedObjectResourceServiceServiceID, "InspectSharedObjectOrder"):       {},

	// Space: operations on a Space handle the caller mounted, which the Resource
	// server enforces.
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WatchSpaceState"):         {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WatchProcessBindings"):    {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WatchSpaceSharingState"):  {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "AccessWorld"):             {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "MountSpaceContents"):      {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "HoldNodeTypePlugins"):     {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WatchSpaceBackfill"):      {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WatchQuorumHealth"):       {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "GetSneakernetPackStatus"): {},

	// Space contents: binding and state watches on a handle the caller mounted,
	// which the Resource server enforces.
	webMethod(s4wave_space.SRPCSpaceContentsResourceServiceServiceID, "WatchState"):             {},
	webMethod(s4wave_space.SRPCSpaceContentsResourceServiceServiceID, "SetProcessBinding"):      {},
	webMethod(s4wave_space.SRPCSpaceContentsResourceServiceServiceID, "BindAttachedRpcService"): {},
}

// pluginCallerSecretMethods are the Space Secret methods that grant admits: a
// plugin whose Space loaded it reads, creates and writes that Space's Secrets
// when the Device grants access. Granting participants and deleting stay
// refused.
var pluginCallerSecretMethods = map[serviceMethodKey]struct{}{
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "CreateSecret"):       {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "ReadSecretPayload"):  {},
	webMethod(s4wave_space.SRPCSpaceResourceServiceServiceID, "WriteSecretPayload"): {},
}

// pluginCallerGatewayMethods are the additional root, provider, and Session
// methods admitted to a Space plugin holding Device-local session-gateway
// approval (such as glados-matrix).
var pluginCallerGatewayMethods = map[serviceMethodKey]struct{}{
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "LookupProvider"):                                 {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "ListProviders"):                                  {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "GetSessionMetadata"):                             {},
	webMethod(s4wave_root.SRPCRootResourceServiceServiceID, "WatchSessionMetadata"):                           {},
	webMethod(s4wave_provider.SRPCProviderResourceServiceServiceID, "GetProviderInfo"):                        {},
	webMethod(s4wave_provider.SRPCProviderResourceServiceServiceID, "AccessProviderAccount"):                  {},
	webMethod(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "CreateAccount"):               {},
	webMethod(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "AttachAccount"):               {},
	webMethod(s4wave_provider_local.SRPCLocalProviderResourceServiceServiceID, "CompleteSpaceLinkEnrollment"): {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "CreateSpace"):                              {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "CreateSpaceInvite"):                        {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "JoinSpaceViaInvite"):                       {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "RemoveSpaceParticipants"):                  {},
	webMethod(s4wave_session.SRPCSessionResourceServiceServiceID, "LeaveSpace"):                               {},
}

// NewPluginCallerFilter returns the InvokerFilter for the core root Resource
// service. For every service in pluginCallerAllowListedServices, it enforces
// an explicit allow list for calls carrying a PluginCaller outside the host
// set, admitting pluginCallerSecretMethods and pluginCallerGatewayMethods only
// when Device policy grants them to that plugin in the Space its binding
// selects. A nil grant permits none.
//
// The filter decides which methods a plugin may call, not which handles. The
// Resource server decides that: it lets a plugin outside the host set use only
// the resources of a client generation that the same plugin opened under the
// same binding key.
//
// A call with no PluginCaller passes. That path is safe only because a plugin's
// calls reach core through the target's PluginRpc, where the host stamps them,
// while a plugin's root mux serves the host's calls alone. A path that lets a
// plugin reach core without passing through PluginRpc would bypass this filter.
func NewPluginCallerFilter(le *logrus.Entry, grant PluginSecretGrant) resource_server.InvokerFilter {
	gwGrant, _ := grant.(PluginSessionGatewayGrant)
	return func(inv srpc.Invoker) srpc.Invoker {
		return &pluginCallerInvoker{le: le, grant: grant, gatewayGrant: gwGrant, inv: inv}
	}
}

// pluginCallerInvoker enforces the allow-list on core governance services for
// plugins outside the host set.
type pluginCallerInvoker struct {
	// le logs refused calls.
	le *logrus.Entry
	// grant decides whether a Space plugin may call Secret methods.
	grant PluginSecretGrant
	// gatewayGrant decides whether a Space plugin may call session-gateway methods.
	gatewayGrant PluginSessionGatewayGrant
	// inv dispatches admitted calls to the underlying Resource.
	inv srpc.Invoker
}

// InvokeMethod refuses any unallowed governance method to a caller outside the
// host set, and marks session-gateway approved callers on the stream context.
func (i *pluginCallerInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Check stamped callers outside the host set against the governance allow list.
	caller := bldr_plugin.PluginCallerFromContext(strm.Context())
	if caller != nil && !caller.GetHostSet() {
		key := webMethod(serviceID, methodID)
		if !i.admitted(key, caller) {
			name := key.String()
			i.le.WithField("method", name).WithField("plugin-id", caller.GetPluginId()).Info("refused method to plugin")
			return true, errors.Wrap(errPluginCallerDenied, name)
		}
		if i.isSessionGateway(caller) {
			strm = srpc.NewStreamWithContext(strm, bldr_plugin.WithSessionGatewayApproved(strm.Context()))
		}
	}

	// Dispatch admitted calls to the wrapped Resource invoker.
	return i.inv.InvokeMethod(serviceID, methodID, strm)
}

// admitted reports whether caller may invoke key.
func (i *pluginCallerInvoker) admitted(key serviceMethodKey, caller *bldr_plugin.PluginCaller) bool {
	// Admit every service outside the governance set, such as a World engine. The
	// Resource server has already required that the same plugin, under the same
	// binding key, opened the client generation holding the handle.
	if _, governed := pluginCallerAllowListedServices[key.serviceID]; !governed {
		return true
	}

	// Admit methods on the base allow list, or explicitly granted Secret/gateway methods.
	if _, ok := pluginCallerAllowedMethods[key]; ok {
		return true
	}
	if i.grantedSecret(key, caller) {
		return true
	}
	return i.grantedGateway(key, caller)
}

// grantedSecret reports whether the Secret grant admits key to caller.
func (i *pluginCallerInvoker) grantedSecret(key serviceMethodKey, caller *bldr_plugin.PluginCaller) bool {
	if _, ok := pluginCallerSecretMethods[key]; !ok || i.grant == nil {
		return false
	}
	spaceID, ok := space.SpaceIdFromEngineId(caller.GetBindingKey())
	return ok && i.grant.PermitsSecretPlugin(spaceID, caller.GetPluginId())
}

// grantedGateway reports whether the session-gateway grant admits key to caller.
func (i *pluginCallerInvoker) grantedGateway(key serviceMethodKey, caller *bldr_plugin.PluginCaller) bool {
	if _, ok := pluginCallerGatewayMethods[key]; !ok {
		return false
	}
	return i.isSessionGateway(caller)
}

// isSessionGateway reports whether caller holds Device-local session-gateway
// approval for the Space its binding names.
func (i *pluginCallerInvoker) isSessionGateway(caller *bldr_plugin.PluginCaller) bool {
	if i.gatewayGrant == nil {
		return false
	}
	spaceID, ok := space.SpaceIdFromEngineId(caller.GetBindingKey())
	return ok && i.gatewayGrant.PermitsSessionGatewayPlugin(spaceID, caller.GetPluginId())
}

// _ is a type assertion
var _ srpc.Invoker = (*pluginCallerInvoker)(nil)
