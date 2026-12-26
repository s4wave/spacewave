// Package plugin_host defines the PluginHost, an environment that runs plugin
// entrypoints for one platform ID.
//
// A PluginHost reports its platform ID, lists its loaded plugins, and executes
// a plugin from its entrypoint, its distribution and asset filesystems, and an
// RPC mux that connects the plugin to the host. The scheduler may call
// ExecutePlugin for a replacement before its predecessor returned. The execution
// key tells them apart when they run different executables. The subpackages are
// the hosts themselves: process runs native executables, isojs runs JavaScript
// plugins natively in pure Go, and web runs WebAssembly and JavaScript plugins in
// browser workers through the WebRuntime. The default subpackage assembles the
// set for each runtime. The scheduler subpackage decides what runs where.
package plugin_host

import (
	"context"
	"errors"

	"github.com/aperturerobotics/starpc/srpc"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/volume"
)

// ErrPluginUninitialized is returned if the plugin was not initialized.
var ErrPluginUninitialized = errors.New("plugin is not yet initialized")

// PluginRpcInitCb is a callback to be called when the RPC channel is ready.
type PluginRpcInitCb func(client srpc.Client) error

// PluginHost manages and executes plugins.
type PluginHost interface {
	// GetPlatformId returns the platform ID for this host.
	// The plugin host must be capable of executing plugin manifests with this platform id.
	// Must return a value.
	GetPlatformId() string

	// Execute executes the plugin host.
	// If an error is returned, the plugin host execution will be retried.
	// If nil is returned, this indicates PluginHost does not need the Execute goroutin.
	// Return context.Canceled if context was canceled.
	Execute(ctx context.Context) error

	// ExecutePlugin executes the plugin with the given ID.
	// If the plugin was already initialized, existing state can be reused.
	// The plugin should be stopped if/when the function exits.
	// Return only after every host RPC handler started for the plugin has
	// returned (ServeHostCalls); the caller then releases hostMux.
	// Return ErrPluginUninitialized if the plugin was not ready.
	// May be called again for the same plugin ID and execution key while the
	// previous execution still cleans up, as when a released plugin loads again.
	// The host must keep the two apart.
	// pluginDist contains the plugin distribution files (binaries and assets).
	// rpcInit is called when the RPC client is ready, should return a mux for the server.
	// instanceKey is the logical instance key passed to the plugin in its start
	// info (empty for shared plugins).
	// executionKey distinguishes concurrent executions of one instance, such
	// as a replacement starting before its predecessor stops. Hosts derive
	// worker and controller identities from it.
	// manifestRoot identifies the exact files used by this execution.
	ExecutePlugin(
		ctx context.Context,
		pluginID,
		instanceKey,
		executionKey,
		manifestRoot,
		entrypoint string,
		pluginDist *unixfs.FSHandle,
		pluginAssets *unixfs.FSHandle,
		hostRpcMux srpc.Mux,
		rpcInit PluginRpcInitCb,
	) error
}

// PluginHostScheduler manages the PluginHosts and running plugins.
type PluginHostScheduler interface {
	// AddPluginReference adds a reference to the plugin, returning the RunningPlugin
	// handle and a release function.
	// instanceKey may be empty for shared (non-instanced) plugins.
	AddPluginReference(pluginID, instanceKey string) (bldr_plugin.RunningPluginRef, func())

	// AddPinnedPluginReference retains an exact executable without following replacement.
	AddPinnedPluginReference(pluginID, instanceKey, manifestRoot string) (bldr_plugin.RunningPluginRef, func())

	// AddSelectedPluginReference selects an installed artifact for a logical
	// binding. Each root runs only once AdmitPluginRoot admits it for peerID.
	AddSelectedPluginReference(pluginID, instanceKey, peerID string, refs ...*manifest.ManifestRef) (bldr_plugin.RunningPluginRef, func())

	// AddAssetsPluginReference retains a plugin whose files the caller serves
	// to a browser, mounting a browser manifest when no host can run it.
	AddAssetsPluginReference(pluginID, instanceKey, manifestRoot string) (bldr_plugin.RunningPluginRef, func())
}

// PluginHostServerConfig supplies the identity, permissions, and services of one plugin host.
type PluginHostServerConfig struct {
	// PluginID identifies the plugin this server serves.
	PluginID string
	// InstanceKey is the host scheduler's routing key.
	InstanceKey string
	// RegistrationInstanceKey identifies the logical installation, independent of the routing key.
	RegistrationInstanceKey string
	// ManifestSnapshot describes the running build.
	ManifestSnapshot *manifest.ManifestSnapshot
	// HostVolumeInfo describes the plugin's view of the host volume.
	HostVolumeInfo *volume.VolumeInfo
	// HostStorageID selects the storage that allocates named volumes. Empty selects the host default.
	HostStorageID string
	// Historical suppresses current-generation registration for a replay worker.
	Historical bool
	// Prepared delays publication until the scheduler admits the candidate.
	Prepared bool
	// NamesPeers permits the plugin to name the peer whose approvals decide its loads.
	// Grant it only to a plugin trusted to run plugins on the host.
	NamesPeers bool
	// HostExportPluginIDs lists the plugins the host trusts to use its bus and name instance keys.
	HostExportPluginIDs []string
	// Scheduler supplies plugin status when present.
	Scheduler bldr_plugin.PluginScheduler
}
