package os_workspace_authoring

import (
	"time"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// ControllerOptions configures optional World persistence, isolated scratch
// storage, and read-only Linux source locations for AuthoringController.
type ControllerOptions struct {
	// WorldState optionally persists saved workspaces via SaveWorkspaceOp.
	WorldState world.WorldState
	// Sender identifies the peer applying SaveWorkspaceOp transactions.
	Sender peer.ID
	// ScratchRoot holds the base isolated writable scratch directory for native solves.
	ScratchRoot string
	// LinuxSourceDir optionally points to a read-only extracted Linux kernel tree.
	LinuxSourceDir string
	// LinuxTarballDir optionally points to a read-only Buildroot dl/linux directory.
	LinuxTarballDir string
	// Now returns the current time for timestamps; defaults to time.Now.
	Now func() time.Time
}
