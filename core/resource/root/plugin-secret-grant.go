package resource_root

import plugin_access "github.com/s4wave/spacewave/core/plugin/access"

// PluginSecretGrant decides which plugins may use a Space's Secrets on this
// Device. The Device policy implements it.
type PluginSecretGrant = plugin_access.PluginSecretGrant

// PluginSessionGatewayGrant decides which plugins may list and mount Sessions
// and Spaces across accounts on this Device. The Device policy implements it.
type PluginSessionGatewayGrant = plugin_access.PluginSessionGatewayGrant
