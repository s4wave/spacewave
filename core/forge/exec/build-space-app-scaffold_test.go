//go:build !js && !tinygo

package space_exec

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/sdk/app/scaffold"
	"github.com/sirupsen/logrus"
)

// TestBuildSpaceAppScaffold verifies that the two starter files written by
// sdk/app/scaffold build unchanged on the two-file Space app builder.
func TestBuildSpaceAppScaffold(t *testing.T) {
	// Write the starter folder into an in-memory Space testbed and build it unchanged.
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	handlers := NewDefaultRegistry()
	tb, sender := setupIntegrationTest(t, handlers)
	handlers.Register(BuildPluginConfigID, func(ctx context.Context, le *logrus.Entry, ws world.WorldState, handle forge_target.ExecControllerHandle, inputs forge_target.InputMap, data []byte) (Handler, error) {
		return NewBuildPluginHandlerWithBus(ctx, tb.Bus, le, ws, handle, inputs, data)
	})
	const folderKey = "apps/starter"
	if err := scaffold.WriteStarterFolder(ctx, tb.WorldState, sender, folderKey, "starter/checklist", "Checklist"); err != nil {
		t.Fatal(err)
	}

	// Capture the folder snapshot and execute the two-file Space app build.
	obj, err := world.MustGetObject(ctx, tb.WorldState, folderKey)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := forge_value.NewWorldObjectSnapshot(ctx, obj, tb.WorldState)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"manifest_id":"starter","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`)
	createTestExecutionWithValueSet(t, ctx, tb.WorldState, sender, "space-app-scaffold", BuildPluginConfigID, config,
		&forge_target.ValueSet{Inputs: forge_value.ValueSlice{forge_value.NewValueWithWorldObjectSnapshot("source", snap)}})
	exec := runTestExecution(t, tb, "space-app-scaffold", sender)
	assertComplete(t, exec)
}
