// Package os_build plans, isolates, executes, and verifies Spacewave OS whole
// image builds and per-package Forge graph builds.
package os_build

import "github.com/pkg/errors"

var (
	// ErrInvalidSpec is returned when a BuildSpec lacks required pins or fields.
	ErrInvalidSpec = errors.New("os/build: invalid build spec")
	// ErrToolRootRequired is returned when a BuildSpec omits a declared ToolRoot
	// or its SHA-256 digest pin.
	ErrToolRootRequired = errors.New("os/build: declared tool root with digest is required")
	// ErrToolRootInvalid is returned when a ToolRoot points to host "/" or is not
	// a readable directory.
	ErrToolRootInvalid = errors.New("os/build: tool root path is invalid or points to host /")
	// ErrToolRootDigestMismatch is returned when a ToolRoot's verified SHA-256
	// digest differs from its pinned Digest.
	ErrToolRootDigestMismatch = errors.New("os/build: tool root digest mismatch")
	// ErrPlanStale is returned when the workspace changed after the plan froze.
	ErrPlanStale = errors.New("os/build: plan is stale")
	// ErrAccessDenied is returned when a child Space or sandbox grant refuses access.
	ErrAccessDenied = errors.New("os/build: access denied")
	// ErrGrantRequired is returned when an operation requires an explicit grant.
	ErrGrantRequired = errors.New("os/build: explicit grant required")
	// ErrWorkerLost is returned when the assigned Worker stops or loses custody
	// before completing the build.
	ErrWorkerLost = errors.New("os/build: worker lost before completion")
	// ErrBuildFailed is returned when one or more Forge build Tasks fail.
	ErrBuildFailed = errors.New("os/build: build failed")
	// ErrBuildCanceled is returned when a build run is canceled before completion.
	ErrBuildCanceled = errors.New("os/build: build canceled")
	// ErrOutputUnreadable is returned when a published UnixFS output cannot be read.
	ErrOutputUnreadable = errors.New("os/build: output tree unreadable")
	// ErrOutputIncomplete is returned when a required output artifact is missing.
	ErrOutputIncomplete = errors.New("os/build: required output missing")
	// ErrInvalidShowInfo is returned when solve produces missing, malformed, or
	// synthetic show-info.json that does not match real Buildroot metadata.
	ErrInvalidShowInfo = errors.New("os/build: invalid or synthetic show-info.json")
	// ErrInvalidArtifact is returned when a required image artifact fails format
	// or minimum size verification.
	ErrInvalidArtifact = errors.New("os/build: invalid image artifact")
)
