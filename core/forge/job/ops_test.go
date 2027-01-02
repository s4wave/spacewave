package forge_job_ops_test

import (
	"testing"

	forge_job_ops "github.com/s4wave/spacewave/core/forge/job"
)

// TestForgeJobCreateOpRefusesDuplicateTasks checks that a Job whose task names
// repeat is refused instead of losing all but the last task of that name.
func TestForgeJobCreateOpRefusesDuplicateTasks(t *testing.T) {
	// Accept distinct names.
	op := &forge_job_ops.ForgeJobCreateOp{
		JobKey: "job", ClusterKey: "cluster",
		TaskDefs: []*forge_job_ops.ForgeJobTaskDef{{Name: "build"}, {Name: "check"}},
	}
	if err := op.Validate(); err != nil {
		t.Fatal(err)
	}

	// Refuse the repeated one.
	op.TaskDefs = append(op.TaskDefs, &forge_job_ops.ForgeJobTaskDef{Name: "build"})
	if err := op.Validate(); err == nil {
		t.Fatal("accepted two tasks named build")
	}
}
