package forge_sandbox

import (
	"context"
	"io"
	"slices"

	"github.com/s4wave/spacewave/db/unixfs"
)

// StartRequest carries the inputs needed to launch one sandbox instance.
type StartRequest struct {
	// RuntimeID is the deterministic, generation-fenced identifier allocated by
	// Forge admission for this attempt.
	RuntimeID string
	// ReservationObjectKey is the Forge Reservation object key backing this run.
	ReservationObjectKey string
	// ExecutionObjectKey is the Execution or standing node holder key.
	ExecutionObjectKey string
	// Generation is the fenced Reservation generation.
	Generation uint64
	// SpaceID identifies the requesting Space for policy enforcement.
	SpaceID string
	// Spec is the validated SandboxSpec to execute.
	Spec *SandboxSpec
	// WorkerMounts are the host directories the Worker prepared for this run,
	// mounted after Spec's own mounts. They come from the Worker and not the
	// job, so PolicyConsent does not see them.
	WorkerMounts []*Mount
	// RootCursor optionally supplies a pre-resolved UnixFS or OCI root cursor
	// for backends that stream roots lazily (such as s4fs-ns).
	RootCursor unixfs.FSCursor
	// MountCursors maps the target of each MOUNT_KIND_UNIXFS and
	// MOUNT_KIND_GIT_DIR mount to its resolved cursor. The caller owns the
	// cursors and releases them after Stop.
	MountCursors map[string]unixfs.FSCursor
	// CacheDirs maps each MOUNT_KIND_CACHE mount's target to the host directory
	// the Worker keeps for it. A backend refuses a cache mount without one.
	CacheDirs map[string]string
	// GitRPC executes the Git RPCs of the sandbox's writable
	// MOUNT_KIND_GIT_DIR mount. The runtime serves it to the sandbox under
	// SpaceID. Nil serves none.
	GitRPC func(ctx context.Context, serviceID, methodID string, payload []byte) ([]byte, error)
	// StagedRoots lists host directories the Worker itself created for this run,
	// such as checked-out inputs. A host bind inside one needs no entry in the
	// Device's host path allowlist. A SandboxSpec cannot set this.
	StagedRoots []string
	// SpaceSocketPath is an optional host Unix socket or private socket directory
	// created by the Worker itself for NETWORK_MODE_SPACE_ONLY. Because only
	// trusted Worker code populates StartRequest, PolicyConsent does not treat it
	// as a job-supplied host path; backends still validate it against StagedRoots
	// or the host-path allowlist.
	SpaceSocketPath string
	// SpaceSocketTarget is the container mountpoint for SpaceSocketPath when
	// NETWORK_MODE_SPACE_ONLY is active. Defaults to /run/spacewave/space.sock.
	SpaceSocketTarget string
	// UpperCursor optionally supplies a writable copy-on-write upper cursor for
	// backends that support OverlayFSCursor.
	UpperCursor unixfs.FSCursor
	// Devices lists host device paths reserved for this attempt (such as GPU
	// render nodes).
	Devices []string
	// Stdout optionally receives streaming standard output.
	Stdout io.Writer
	// Stderr optionally receives streaming standard error.
	Stderr io.Writer
}

// MountedSpec returns Spec with WorkerMounts appended to its mounts, for a
// backend to build its run from.
func (r *StartRequest) MountedSpec() *SandboxSpec {
	if len(r.WorkerMounts) == 0 {
		return r.Spec
	}
	spec := r.Spec.CloneVT()
	spec.Mounts = slices.Concat(spec.Mounts, r.WorkerMounts)
	return spec
}
