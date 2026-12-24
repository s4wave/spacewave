// Package os_build_service exposes OSBuildService over SpaceResource's
// authenticated StarPC mux, bridging saved SkiffOSWorkspace objects to
// isolated disposable run sub-Spaces executing Forge Sandbox builds.
package os_build_service

import (
	"github.com/pkg/errors"
	os_space "github.com/s4wave/spacewave/os/space"
)

var (
	// ErrAccessDenied is os_space.ErrAccessDenied.
	ErrAccessDenied = os_space.ErrAccessDenied
	// ErrWriteDenied is returned when a read-only Space mount attempts a mutating
	// build RPC such as PlanBuild, StartBuild, CancelBuildRun, or PromoteArtifact.
	ErrWriteDenied = errors.New("os/build/service: write permission required")
	// ErrHostPathDenied is os_space.ErrHostPathDenied.
	ErrHostPathDenied = os_space.ErrHostPathDenied
	// ErrUnpinnedSource is os_space.ErrUnpinnedSource.
	ErrUnpinnedSource = os_space.ErrUnpinnedSource
	// ErrSourcePinMismatch is os_space.ErrSourcePinMismatch.
	ErrSourcePinMismatch = os_space.ErrSourcePinMismatch
	// ErrDeviceNotApproved is os_space.ErrDeviceNotApproved.
	ErrDeviceNotApproved = os_space.ErrDeviceNotApproved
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
