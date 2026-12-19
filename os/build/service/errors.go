// Package os_build_service exposes OSBuildService over SpaceResource's
// authenticated StarPC mux, bridging saved SkiffOSWorkspace objects to
// isolated disposable run sub-Spaces executing Forge Sandbox builds.
package os_build_service

import "github.com/pkg/errors"

var (
	// ErrAccessDenied is returned when caller binding, sandbox consent, or Space
	// policy refuses a build RPC.
	ErrAccessDenied = errors.New("os/build/service: access denied")
	// ErrWriteDenied is returned when a read-only Space mount attempts a mutating
	// build RPC such as PlanBuild, StartBuild, CancelBuildRun, or PromoteArtifact.
	ErrWriteDenied = errors.New("os/build/service: write permission required")
	// ErrHostPathDenied is returned when any request or workspace source key
	// contains host filesystem path syntax instead of a Space World object key.
	ErrHostPathDenied = errors.New("os/build/service: host filesystem paths are not allowed")
	// ErrUnpinnedSource is returned when a workspace or source input lacks an
	// immutable commit SHA, digest, or BlockRef pin.
	ErrUnpinnedSource = errors.New("os/build/service: unpinned build source")
	// ErrSourcePinMismatch is returned when a Space World source object's commit
	// or root reference does not match the saved workspace pin.
	ErrSourcePinMismatch = errors.New("os/build/service: source pin mismatch")
	// ErrDeviceNotApproved is returned when the requested Device is missing,
	// revoked, non-selectable, blocked by policy, or lacks approved bwrap support.
	ErrDeviceNotApproved = errors.New("os/build/service: build device is unknown or not approved")
	// ErrPlanStale is returned when the saved workspace or its pinned inputs
	// changed after the build Plan froze.
	ErrPlanStale = errors.New("os/build/service: build plan is stale")
	// ErrPlanDigestMismatch is returned when StartBuild supplies a plan_digest
	// that does not match the frozen Plan.
	ErrPlanDigestMismatch = errors.New("os/build/service: plan digest mismatch")
	// ErrRunNotFound is returned when a referenced build run or child Space
	// record cannot be found.
	ErrRunNotFound = errors.New("os/build/service: build run not found")
	// ErrShowInfoFailed is returned when Buildroot make show-info evaluation fails
	// or cannot run inside a Forge Sandbox.
	ErrShowInfoFailed = errors.New("os/build/service: make show-info evaluation failed")
	// ErrSubSpaceUnavailable is returned when an isolated disposable run
	// sub-Space cannot be created or mounted.
	ErrSubSpaceUnavailable = errors.New("os/build/service: isolated run sub-space unavailable")
)
