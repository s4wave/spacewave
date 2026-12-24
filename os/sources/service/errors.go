// Package os_sources_service implements the Space-scoped StarPC service and
// exported Go build-run seam integrating os/sources into SPACEWAVE_OS
// workspaces with independent base_root and kernel selection, pinned board
// adapter ownership, non-destructive provider switching, authorized child
// Forge Bubblewrap staging, and UnixFS handoff promotion.
package os_sources_service

import (
	"github.com/pkg/errors"
	os_space "github.com/s4wave/spacewave/os/space"
)

var (
	// ErrAccessDenied is os_space.ErrAccessDenied.
	ErrAccessDenied = os_space.ErrAccessDenied
	// ErrWriteDenied is returned when a mutating RPC is called on a read-only Space mount.
	ErrWriteDenied = errors.New("os/sources/service: write authority is required")
	// ErrHostPathDenied is os_space.ErrHostPathDenied.
	ErrHostPathDenied = os_space.ErrHostPathDenied
	// ErrUnpinnedSource is os_space.ErrUnpinnedSource.
	ErrUnpinnedSource = os_space.ErrUnpinnedSource
	// ErrSourceNotFound is returned when a referenced Space World object does not exist.
	ErrSourceNotFound = errors.New("os/sources/service: source object not found")
	// ErrSourcePinMismatch is os_space.ErrSourcePinMismatch.
	ErrSourcePinMismatch = os_space.ErrSourcePinMismatch
	// ErrUnsupportedSource is returned when a Space World object is not a Git Repo, Worktree, or UnixFS tree.
	ErrUnsupportedSource = errors.New("os/sources/service: source must be a Git Repo, Git Worktree, or UnixFS directory")
	// ErrDeviceNotApproved is os_space.ErrDeviceNotApproved.
	ErrDeviceNotApproved = os_space.ErrDeviceNotApproved
	// ErrHandoffNotFound is returned when a requested handoff run ID does not exist.
	ErrHandoffNotFound = errors.New("os/sources/service: handoff not found")
	// ErrWorkspaceStale is returned when the saved workspace revision drifted from expected_workspace_revision.
	ErrWorkspaceStale = errors.New("os/sources/service: workspace revision is stale")
	// ErrSubSpaceUnavailable is returned when provisioning or mounting a disposable child sub-Space fails.
	ErrSubSpaceUnavailable = errors.New("os/sources/service: disposable child sub-Space is unavailable")
	// ErrPromoteDenied is returned when PromoteHandoff targets an unauthorized key or unverified handoff.
	ErrPromoteDenied = errors.New("os/sources/service: handoff promotion denied")
	// ErrToolRootRequired is returned when production staging lacks a dedicated guarded sandbox ToolRoot.
	ErrToolRootRequired = errors.New("os/sources/service: dedicated guarded sandbox toolroot is required")
)
