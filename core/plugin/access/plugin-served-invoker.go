package plugin_access

import "github.com/aperturerobotics/starpc/srpc"

// PluginServedInvoker is a Resource invoker that forwards every call to a
// plugin's own handler. The access filter lets that plugin call services the
// table does not list on it, since each such call returns to its own code.
//
// Only an invoker whose serving plugin the host authenticated may implement it.
type PluginServedInvoker interface {
	srpc.Invoker
	// ServingPlugin returns the ID of the plugin serving the calls and the
	// installation it registered under. The installation is empty for a
	// registration made outside any installation.
	ServingPlugin() (pluginID, instanceKey string)
}
