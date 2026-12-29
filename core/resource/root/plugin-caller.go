package resource_root

import (
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	"github.com/sirupsen/logrus"
)

// errPluginCallerDenied is returned for a denied call from a plugin outside
// the host set.
var errPluginCallerDenied = plugin_access.ErrPluginCallerDenied

// NewPluginCallerFilter returns the InvokerFilter for the core root Resource
// service. It delegates to core/plugin/access's single closed access table,
// enforcing explicit PolicyAnyPlugin, PolicySecretGrant, PolicyGatewayGrant,
// and PolicyHostOnly rules and refusing unlisted services by default (or
// logging would-be refusals when SPACEWAVE_PLUGIN_ACCESS_UNLISTED=log-only).
func NewPluginCallerFilter(le *logrus.Entry, grant PluginSecretGrant, opts ...plugin_access.FilterOption) resource_server.InvokerFilter {
	return plugin_access.NewFilter(le, grant, opts...)
}
