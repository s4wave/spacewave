package os_workspace_authoring_bridge

import (
	"time"

	"github.com/s4wave/spacewave/db/world"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_space "github.com/s4wave/spacewave/os/space"
	"github.com/sirupsen/logrus"
)

// Options configures a Space-scoped WorkspaceAuthoringService bridge.
type Options struct {
	// Logger logs bridge authorization, staging, and authoring events.
	Logger *logrus.Entry
	// WorldState accesses this Space's World for pinned sources and saves.
	WorldState world.WorldState
	// Engine evaluates Kconfig domains inside Forge Sandbox isolation.
	Engine os_kconfig.Engine
	// Authorizer enforces Space-scoped caller and writer checks.
	Authorizer os_space.Authorizer
	// SpaceID identifies the owning Space so default staging and scratch roots
	// remain strictly isolated per Space.
	SpaceID string
	// StagingRoot holds server-owned verified read-only source checkouts.
	StagingRoot string
	// ScratchRoot holds server-owned isolated writable scratch directories.
	ScratchRoot string
	// LinuxSourceRef optionally names a pinned Space World key@rev for Linux Kconfig.
	LinuxSourceRef string
	// LinuxTarballRef optionally names a pinned Space World key@rev for Linux tarballs.
	LinuxTarballRef string
	// Now supplies deterministic timestamps in tests; defaults to time.Now.
	Now func() time.Time
}
