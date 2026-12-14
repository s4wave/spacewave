// Package s4wave_sandbox defines the spacewave/sandbox World object, its
// lifecycle operations, and helpers shared by native and browser runtimes.
package s4wave_sandbox

import (
	"context"
	"slices"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// BackendIDFromSpec returns the canonical Forge backend identifier implied by
// spec's backend oneof, or an empty string when no backend is pinned.
func BackendIDFromSpec(spec *forge_sandbox.SandboxSpec) string {
	if spec == nil {
		return ""
	}
	switch spec.GetBackend().(type) {
	case *forge_sandbox.SandboxSpec_Bwrap:
		return forge_sandbox.BackendBwrap
	case *forge_sandbox.SandboxSpec_S4FsNs:
		return forge_sandbox.BackendS4fsNs
	case *forge_sandbox.SandboxSpec_Docker:
		return forge_sandbox.BackendDocker
	case *forge_sandbox.SandboxSpec_KvmQemu:
		return forge_sandbox.BackendKvmQemu
	case *forge_sandbox.SandboxSpec_WasmVm:
		return forge_sandbox.BackendWasmVm
	default:
		return ""
	}
}

// NewCreateSandboxOp constructs a CreateSandboxOp for a new spacewave/sandbox
// World object.
func NewCreateSandboxOp(
	objKey string,
	name string,
	spec *forge_sandbox.SandboxSpec,
	activeCheckpointKey string,
	ts time.Time,
) *CreateSandboxOp {
	return &CreateSandboxOp{
		ObjectKey:           objKey,
		Name:                name,
		Spec:                spec,
		ActiveCheckpointKey: activeCheckpointKey,
		Timestamp:           timestamppb.New(ts),
	}
}

// Validate checks that the sandbox creation request has a key, spec, and
// valid timestamp.
func (o *CreateSandboxOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if o.GetSpec().SizeVT() == 0 {
		return forge_sandbox.ErrSpecRequired
	}
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp creates the spacewave/sandbox World object in dormant state.
func (o *CreateSandboxOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the creation operation before mutating World state.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Build the initial dormant Sandbox metadata record.
	var checkpoints []string
	if o.GetActiveCheckpointKey() != "" {
		checkpoints = []string{o.GetActiveCheckpointKey()}
	}
	sb := &Sandbox{
		Name:                o.GetName(),
		Spec:                o.GetSpec(),
		DesiredState:        SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
		ObservedState:       SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
		ActiveCheckpointKey: o.GetActiveCheckpointKey(),
		CheckpointKeys:      checkpoints,
		BackendId:           BackendIDFromSpec(o.GetSpec()),
		CreatedAt:           o.GetTimestamp(),
		UpdatedAt:           o.GetTimestamp(),
	}

	// Create the World object and commit its initial Sandbox block.
	objKey := o.GetObjectKey()
	created, _, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
		bcs.SetBlock(sb, true)
		return nil
	})
	world.ReleaseObjectState(created)
	if err != nil {
		return false, err
	}

	// Record the spacewave/sandbox object type edge.
	if err := world_types.SetObjectType(ctx, ws, objKey, SandboxTypeID); err != nil {
		return false, err
	}
	return false, nil
}

// NewSetSandboxStateOp constructs a SetSandboxStateOp for changing a sandbox's
// desired lifecycle state.
func NewSetSandboxStateOp(
	objKey string,
	desired SandboxLifecycleState,
	checkpointKey string,
	diskOnlyColdBoot bool,
	ts time.Time,
) *SetSandboxStateOp {
	return &SetSandboxStateOp{
		ObjectKey:        objKey,
		DesiredState:     desired,
		CheckpointKey:    checkpointKey,
		DiskOnlyColdBoot: diskOnlyColdBoot,
		Timestamp:        timestamppb.New(ts),
	}
}

// Validate checks that the state transition request names an object, a valid
// desired state, and a valid timestamp.
func (o *SetSandboxStateOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if o.GetDesiredState() == SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_UNKNOWN {
		return errors.New("sandbox desired_state is required")
	}
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp updates the desired lifecycle state of an existing
// spacewave/sandbox World object.
func (o *SetSandboxStateOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the state change request before loading the object.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Load the existing Sandbox object and verify its type.
	obj, sysErr, err := resolveSandboxObject(ctx, ws, o.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return sysErr, err
	}

	// Update desired state and advance run_generation inside the World block.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		// Decode the current Sandbox block.
		sb, unmarshalErr := block.UnmarshalBlock[Sandbox](ctx, bcs)
		if unmarshalErr != nil {
			return world.RefuseDecodeError(unmarshalErr)
		}
		if sb == nil {
			return world.NewOpRefusedError(errors.New("sandbox block missing on object"))
		}

		// Apply the requested desired state and advance run_generation on boot,
		// restore, or stop transitions so prior runtime observations are fenced.
		sb.DesiredState = o.GetDesiredState()
		sb.UpdatedAt = o.GetTimestamp()
		if o.GetCheckpointKey() != "" {
			sb.ActiveCheckpointKey = o.GetCheckpointKey()
			if !slices.Contains(sb.CheckpointKeys, o.GetCheckpointKey()) {
				sb.CheckpointKeys = append(sb.CheckpointKeys, o.GetCheckpointKey())
			}
		}
		switch o.GetDesiredState() {
		case SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING,
			SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_WAITING_CAPACITY,
			SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING,
			SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
			SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT:
			sb.RunGeneration++
		}
		if o.GetDiskOnlyColdBoot() {
			sb.ErrorMessage = ""
		}
		bcs.SetBlock(sb, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// NewRecordSandboxObservationOp constructs a RecordSandboxObservationOp for
// committing runtime-observed state and artifacts.
func NewRecordSandboxObservationOp(
	objKey string,
	runGeneration uint64,
	observed SandboxLifecycleState,
	ts time.Time,
) *RecordSandboxObservationOp {
	return &RecordSandboxObservationOp{
		ObjectKey:     objKey,
		RunGeneration: runGeneration,
		ObservedState: observed,
		Timestamp:     timestamppb.New(ts),
	}
}

// Validate checks that the observation names an object, a valid observed state,
// and a valid timestamp.
func (o *RecordSandboxObservationOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if o.GetObservedState() == SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_UNKNOWN {
		return errors.New("sandbox observed_state is required")
	}
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp records runtime-observed sandbox state when run_generation is
// not behind the object's current generation.
func (o *RecordSandboxObservationOp) ApplyWorldOp(
	ctx context.Context,
	_ *logrus.Entry,
	ws world.WorldState,
	_ peer.ID,
) (sysErr bool, err error) {
	// Validate the observation before loading the object.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Load the existing Sandbox object and verify its type.
	obj, sysErr, err := resolveSandboxObject(ctx, ws, o.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return sysErr, err
	}

	// Commit the observed lifecycle state, placement, checkpoints, and retained
	// crash artifacts when run_generation is not behind the stored generation.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		// Decode the current Sandbox block.
		sb, unmarshalErr := block.UnmarshalBlock[Sandbox](ctx, bcs)
		if unmarshalErr != nil {
			return world.RefuseDecodeError(unmarshalErr)
		}
		if sb == nil {
			return world.NewOpRefusedError(errors.New("sandbox block missing on object"))
		}

		// Drop stale runtime observations from an older run generation.
		if o.GetRunGeneration() < sb.GetRunGeneration() {
			return nil
		}

		// Merge the observed lifecycle state and placement metadata.
		sb.ObservedState = o.GetObservedState()
		sb.RunGeneration = o.GetRunGeneration()
		sb.ErrorMessage = o.GetErrorMessage()
		sb.UpdatedAt = o.GetTimestamp()

		// Settle one-shot SNAPSHOTTING and RESTORING requests once the runtime
		// records a terminal or running observation so the reconciler does not
		// re-run the transition on every subsequent World seqno advance.
		switch sb.DesiredState {
		case SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING,
			SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING:
			switch o.GetObservedState() {
			case SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING,
				SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
				SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_FAILED,
				SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_ABI_MISMATCH:
				sb.DesiredState = o.GetObservedState()
			}
		}
		if o.GetBackendId() != "" {
			sb.BackendId = o.GetBackendId()
		}
		if o.GetDeviceKey() != "" {
			sb.DeviceKey = o.GetDeviceKey()
		}
		if o.GetDisplayObjectKey() != "" {
			sb.DisplayObjectKey = o.GetDisplayObjectKey()
		}
		if o.GetTerminalObjectKey() != "" {
			sb.TerminalObjectKey = o.GetTerminalObjectKey()
		}

		// Update checkpoint lineage and retained crash artifacts, then commit.
		if o.GetActiveCheckpointKey() != "" {
			sb.ActiveCheckpointKey = o.GetActiveCheckpointKey()
			if !slices.Contains(sb.CheckpointKeys, o.GetActiveCheckpointKey()) {
				sb.CheckpointKeys = append(sb.CheckpointKeys, o.GetActiveCheckpointKey())
			}
		}
		if o.GetLastCrashLogRef().SizeVT() != 0 {
			sb.LastCrashLogRef = o.GetLastCrashLogRef().CloneVT()
		}
		if o.GetLastDisplayThumbnailRef().SizeVT() != 0 {
			sb.LastDisplayThumbnailRef = o.GetLastDisplayThumbnailRef().CloneVT()
		}
		bcs.SetBlock(sb, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// resolveSandboxObject opens the World object at objKey and confirms it has
// the spacewave/sandbox object type. The caller must release the returned
// ObjectState when err is nil.
func resolveSandboxObject(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
) (world.ObjectState, bool, error) {
	// Fetch the object state and verify it exists.
	obj, found, err := ws.GetObject(ctx, objKey)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, true, err
	}
	if !found {
		world.ReleaseObjectState(obj)
		return nil, false, world.NewOpRefusedError(errors.Errorf("sandbox object %q not found", objKey))
	}

	// Verify the object carries the spacewave/sandbox object type.
	gotTypeID, err := world_types.GetObjectType(ctx, ws, objKey)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, true, err
	}
	if gotTypeID != SandboxTypeID {
		world.ReleaseObjectState(obj)
		return nil, false, world.NewOpRefusedError(errors.Errorf("object %q is not %s (type=%q)", objKey, SandboxTypeID, gotTypeID))
	}
	return obj, false, nil
}

// _ are type assertions.
var (
	_ world.Operation = (*CreateSandboxOp)(nil)
	_ world.Operation = (*SetSandboxStateOp)(nil)
	_ world.Operation = (*RecordSandboxObservationOp)(nil)
)
