package os_build

import forge_target "github.com/s4wave/spacewave/forge/target"

// StepPlan describes one frozen Forge Task in a build Plan.
type StepPlan struct {
	// Name is the Forge Task name (valid RFC-1123 DNS label).
	Name string
	// Kind classifies the step role in the build DAG.
	Kind StepKind
	// PackageName records the Buildroot package name for StepKindPackage steps.
	PackageName string
	// TaskKey is the child Space World object key for this Task.
	TaskKey string
	// DependsOn lists upstream step names whose outputs feed this step.
	DependsOn []string
	// OutputTrees lists declared UnixFS directory output names for this step.
	OutputTrees []string
	// OutputFiles lists declared diagnostic file output names for this step.
	OutputFiles []string
	// ReuseKey records the planned content reuse key when known at plan time.
	ReuseKey string
	// Target is the immutable Forge Target configuration submitted for this step.
	Target *forge_target.Target
}
