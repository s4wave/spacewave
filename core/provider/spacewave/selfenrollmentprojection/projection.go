package selfenrollmentprojection

import "slices"

// Projection is the backend state projection for Session Self-Enrollment.
type Projection struct {
	// SharedObjectIDs lists the pending shared objects of the generation.
	SharedObjectIDs []string
	// GenerationKey identifies the pending object set.
	GenerationKey string
	// Count is the number of pending shared objects.
	Count uint32
	// PendingLoaded reports whether the pending list was read.
	PendingLoaded bool
	// CredentialRequired reports whether a passkey confirm is needed first.
	CredentialRequired bool
	// Running reports whether a visible self-enrollment run is active.
	Running bool
	// CurrentSharedObjectID is the object the run is enrolling.
	CurrentSharedObjectID string
	// CompletedSharedObjectIDs lists the objects the run already enrolled.
	CompletedSharedObjectIDs []string
	// Skipped reports that the user skipped this generation.
	Skipped bool
	// SkippedGenerationKey names the generation the user skipped.
	SkippedGenerationKey string
	// Failures lists the objects the run failed to enroll.
	Failures []*RunFailure
}

// Build builds a Session Self-Enrollment projection from cached backend state.
func Build(snapshot Snapshot) *Projection {
	// Copy the run state the snapshot carries.
	proj := &Projection{
		SkippedGenerationKey: snapshot.SkippedGenerationKey,
	}
	if snapshot.Run != nil {
		proj.Running = snapshot.Run.Running
		proj.CurrentSharedObjectID = snapshot.Run.CurrentSharedObjectID
		proj.CompletedSharedObjectIDs = slices.Clone(snapshot.Run.CompletedIDs)
		proj.Failures = CloneRunFailures(snapshot.Run.Failures)
	}

	// Keep the projection empty when no self-enrollment is pending.
	if !snapshot.Summary.Present {
		return proj
	}

	// Copy the pending summary and derive the credential and skip flags.
	proj.SharedObjectIDs = slices.Clone(snapshot.Summary.SharedObjects)
	proj.GenerationKey = snapshot.Summary.GenerationKey
	proj.Count = snapshot.Summary.Count
	proj.PendingLoaded = snapshot.Summary.Loaded
	proj.CredentialRequired = snapshot.Summary.Count != 0 &&
		(!snapshot.HasCredentialStore || snapshot.UnlockedCredentialCount == 0)
	proj.Skipped = snapshot.SkippedGenerationKey != "" &&
		snapshot.SkippedGenerationKey == snapshot.Summary.GenerationKey
	return proj
}

// CloneRunFailures snapshots run failures.
func CloneRunFailures(failures []*RunFailure) []*RunFailure {
	if len(failures) == 0 {
		return nil
	}
	next := make([]*RunFailure, len(failures))
	for i, failure := range failures {
		if failure != nil {
			next[i] = &RunFailure{
				SharedObjectID: failure.SharedObjectID,
				Err:            failure.Err,
			}
		}
	}
	return next
}
