// Package os_sources_service implements the Space-scoped StarPC service and
// exported Go build-run seam integrating os/sources into SPACEWAVE_OS
// workspaces with independent base_root and kernel selection, pinned board
// adapter ownership, non-destructive provider switching, authorized child
// Forge Bubblewrap staging, and UnixFS handoff promotion.
package os_sources_service

import "github.com/pkg/errors"

var (
	// ErrAccessDenied is returned when a caller is not bound to this Space or
	// local DevicePolicy refuses Bubblewrap execution.
	ErrAccessDenied = errors.New("os/sources/service: caller is not authorized")
	// ErrWriteDenied is returned when a mutating RPC is called on a read-only Space mount.
	ErrWriteDenied = errors.New("os/sources/service: write authority is required")
	// ErrHostPathDenied is returned when a key or source reference uses a host filesystem path.
	ErrHostPathDenied = errors.New("os/sources/service: host filesystem paths are forbidden")
	// ErrUnpinnedSource is returned when a Space World source reference lacks an immutable pin.
	ErrUnpinnedSource = errors.New("os/sources/service: source must include an immutable revision pin")
	// ErrSourceNotFound is returned when a referenced Space World object does not exist.
	ErrSourceNotFound = errors.New("os/sources/service: source object not found")
	// ErrSourcePinMismatch is returned when a Space World object does not match its pinned commit or digest.
	ErrSourcePinMismatch = errors.New("os/sources/service: pin does not match Space World object")
	// ErrUnsupportedSource is returned when a Space World object is not a Git Repo, Worktree, or UnixFS tree.
	ErrUnsupportedSource = errors.New("os/sources/service: source must be a Git Repo, Git Worktree, or UnixFS directory")
	// ErrDeviceNotApproved is returned when the requested Device is missing, revoked,
	// policy-blocked, or lacks a Bubblewrap Forge Worker capability.
	ErrDeviceNotApproved = errors.New("os/sources/service: build device is not approved for bwrap sandbox")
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
