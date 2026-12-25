package space_migration_test

import (
	"context"
	"fmt"
	"testing"

	space_migration "github.com/s4wave/spacewave/core/space/migration"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_canvas_world "github.com/s4wave/spacewave/sdk/canvas/world"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
)

// BenchmarkPlanner plans and verifies a merge that renames the parent of every
// source object, with as many objects in the destination.
func BenchmarkPlanner(b *testing.B) {
	for _, size := range []int{50, 500} {
		// Open the source and destination Worlds.
		ctx := context.Background()
		source, err := world_testbed.Default(ctx)
		if err != nil {
			b.Fatal(err)
		}
		defer source.Release()
		destination, err := world_testbed.Default(ctx)
		if err != nil {
			b.Fatal(err)
		}
		defer destination.Release()

		// Fill both, with one colliding parent key.
		setObject(b, ctx, source.WorldState, "dir", s4wave_kv_world.KvStoreTypeID)
		setObject(b, ctx, destination.WorldState, "dir", s4wave_canvas_world.CanvasTypeID)
		for i := range size {
			setObject(b, ctx, source.WorldState, fmt.Sprintf("dir/%06d", i), s4wave_kv_world.KvStoreTypeID)
			setObject(b, ctx, destination.WorldState, fmt.Sprintf("other/%06d", i), s4wave_kv_world.KvStoreTypeID)
		}

		// Plan the merge once, for VerifyFresh.
		registry, err := space_migration.BuiltInRegistry()
		if err != nil {
			b.Fatal(err)
		}
		planner := space_migration.NewPlanner(registry)
		input := &space_migration.PlannerInput{
			SourceSpaceID: "source-space", DestinationSpaceID: "destination-space",
			Source: source.WorldState, Destination: destination.WorldState,
			Operation:            space_migration.MigrationOperation_MIGRATION_OPERATION_MERGE,
			CollisionResolutions: map[string]space_migration.MigrationConflictResolution{"dir": space_migration.MigrationConflictResolution_MIGRATION_CONFLICT_RESOLUTION_RENAME},
		}
		preview, err := planner.Plan(ctx, input)
		if err != nil {
			b.Fatal(err)
		}

		// Measure each step.
		steps := []struct {
			name string
			run  func(context.Context) error
		}{
			{"plan", func(ctx context.Context) error {
				_, err := planner.Plan(ctx, input)
				return err
			}},
			{"verify", func(ctx context.Context) error {
				return planner.VerifyFresh(ctx, input, preview)
			}},
		}
		for _, step := range steps {
			b.Run(fmt.Sprintf("%s/objects=%d", step.name, size), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := step.run(ctx); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
