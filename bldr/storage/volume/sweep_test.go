//go:build !js

package storage_volume

import (
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/bldr/storage"
	storage_controller "github.com/s4wave/spacewave/bldr/storage/controller"
	storage_world "github.com/s4wave/spacewave/bldr/storage/world"
	"github.com/s4wave/spacewave/db/world/testbed"
)

type wrongVolumeConfig struct {
	config.Config
}

// TestFactoryConstructRejectsWrongConfigType verifies Factory.Construct returns
// an error rather than panicking when passed a non-*Config value.
func TestFactoryConstructRejectsWrongConfigType(t *testing.T) {
	f := NewFactory(nil)
	ctrl, err := f.Construct(t.Context(), &wrongVolumeConfig{}, controller.ConstructOpts{})
	if err == nil {
		t.Fatalf("expected error for wrong config type, got controller %v", ctrl)
	}
}

// TestDeleteVolumeDoesNotCreateWorldObjects verifies DeleteVolume on an absent
// volume backed by storage_world never creates World objects or advances the
// World head revision.
func TestDeleteVolumeDoesNotCreateWorldObjects(t *testing.T) {
	// Start a World testbed and register a World-backed StorageController.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	ws, err := storage_world.NewStorage(ctx, tb.Bus, tb.EngineID, "apps/test")
	if err != nil {
		t.Fatal(err)
	}
	sc := storage_controller.BuildStorageController("world-store", []storage.Storage{ws}, controller.NewInfo("test/storage", controller.MustParseVersion("0.0.1"), "test"))
	relSC, err := tb.Bus.AddController(ctx, sc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSC()

	// Record the initial World seqno before deleting an absent volume.
	seqBefore, err := tb.Engine.SyncThrough(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = DeleteVolume(ctx, tb.Bus, &Config{
		StorageId:       "world-store",
		StorageVolumeId: "never-created",
	})
	if err != nil {
		t.Fatalf("DeleteVolume failed: %v", err)
	}

	// Verify the World seqno did not advance.
	seqAfter, err := tb.Engine.SyncThrough(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if seqAfter != seqBefore {
		t.Fatalf("DeleteVolume on absent volume mutated World seqno from %d to %d", seqBefore, seqAfter)
	}
}
