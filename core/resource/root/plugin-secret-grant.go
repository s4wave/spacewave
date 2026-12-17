package resource_root

// PluginSecretGrant decides which plugins may use a Space's Secrets on this
// Device. The Device policy implements it.
type PluginSecretGrant interface {
	// PermitsSecretPlugin reports whether pluginID may read, create and write
	// the Secrets of the Space with shared object ID spaceID.
	PermitsSecretPlugin(spaceID, pluginID string) bool
}

// PluginSessionGatewayGrant decides which plugins may list and mount Sessions
// and Spaces across accounts on this Device. The Device policy implements it.
type PluginSessionGatewayGrant interface {
	// PermitsSessionGatewayPlugin reports whether pluginID may list and mount
	// Sessions and Spaces across accounts when loaded by spaceID.
	PermitsSessionGatewayPlugin(spaceID, pluginID string) bool
}
