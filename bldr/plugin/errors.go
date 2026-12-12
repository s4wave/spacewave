package bldr_plugin

import (
	"errors"

	"github.com/s4wave/spacewave/bldr/plugin/pluginid"
	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

// ErrEmptyPluginID is returned if the plugin ID was empty.
var ErrEmptyPluginID = pluginid.ErrEmptyPluginID

// ErrWorkerGone fails the calls of a plugin worker that exited or was
// released, so a caller can tell a worker that left from one that is slow.
var ErrWorkerGone = errors.New("plugin worker is gone")

// ErrNotHostPlugin refuses a request to run controllers on the host bus from a
// plugin the host did not start itself, such as one loaded for a Space or
// approved by a person. Retrying cannot succeed.
var ErrNotHostPlugin = errors.New("only plugins the host starts may run controllers on the host bus")

func init() {
	// Keep plugin error identities across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_WORKER_GONE, ErrWorkerGone)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_NOT_HOST_PLUGIN, ErrNotHostPlugin)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_PLUGIN_RELAY_REFUSED, ErrRelayRefused)
}
