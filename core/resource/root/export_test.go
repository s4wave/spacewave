package resource_root

import "slices"

// PluginCallerDenied reports whether an ungranted plugin outside the host set
// is refused serviceID/methodID.
func PluginCallerDenied(serviceID, methodID string) bool {
	if _, governed := pluginCallerAllowListedServices[serviceID]; !governed {
		return false
	}
	_, allowed := pluginCallerAllowedMethods[webMethod(serviceID, methodID)]
	return !allowed
}

// PluginCallerAllowListedMethods returns the service/method keys listed in the
// base allow list, Secret grant list, and session-gateway grant list.
func PluginCallerAllowListedMethods() []string {
	seen := make(map[serviceMethodKey]struct{}, len(pluginCallerAllowedMethods)+len(pluginCallerSecretMethods)+len(pluginCallerGatewayMethods))
	for key := range pluginCallerAllowedMethods {
		seen[key] = struct{}{}
	}
	for key := range pluginCallerSecretMethods {
		seen[key] = struct{}{}
	}
	for key := range pluginCallerGatewayMethods {
		seen[key] = struct{}{}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key.String())
	}
	slices.Sort(keys)
	return keys
}
