package plugin_host_root

import (
	"context"

	sdk_plugin_host "github.com/s4wave/spacewave/bldr/sdk/plugin/host"
)

// ForgeWorkerSource exposes the daemon-owned Forge Worker declaration of each
// Space World without mutation authority.
type ForgeWorkerSource interface {
	// WaitForgeWorker returns the current value of the World engineID once its
	// revision differs from last. A zero last returns the value at once. The
	// declaration is empty while the Device declares no Worker there.
	WaitForgeWorker(ctx context.Context, engineID string, last uint64) (*sdk_plugin_host.WatchForgeWorkerResponse, error)
}
