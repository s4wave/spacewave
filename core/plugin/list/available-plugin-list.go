package plugin_list

// AvailablePluginList wraps a slice of AvailablePlugin for use as a directive value.
type AvailablePluginList struct {
	// Plugins is the list of available plugins.
	Plugins []*AvailablePlugin
}
