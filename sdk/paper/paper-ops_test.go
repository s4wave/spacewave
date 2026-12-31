//go:build !js

package s4wave_paper_test

import (
	"context"
	"slices"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
)

// testUUID is a made-up printer UUID.
const testUUID = "e3248000-80ce-11db-8000-000000000001"

// TestAddPrinter verifies that the Devices that add one printer share its
// object, and that a printer or Device that was deleted can be added again.
func TestAddPrinter(t *testing.T) {
	// Create two Devices in one World.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := tb.WorldState
	createDevice(ctx, t, ws, "device/a")
	createDevice(ctx, t, ws, "device/b")

	// Add the printer from both.
	key := s4wave_paper.MachineKey("printer", testUUID)
	add := func(name, deviceKey, uuid string) error {
		op := &s4wave_paper.CreatePrinterOp{
			ObjectKey: key, Name: name, Uuid: uuid, DeviceObjectKey: deviceKey, EquipmentId: uuid, Timestamp: timestamppb.Now(),
		}
		_, err := op.ApplyWorldOp(ctx, tb.Logger, ws, "")
		return err
	}
	for _, device := range []string{"device/a", "device/b", "device/b"} {
		if err := add("Added from "+device, device, testUUID); err != nil {
			t.Fatal(err)
		}
	}
	requireDevices(ctx, t, ws, key, "device/a", "device/b")
	if printer, err := world.LookupObjectBody[s4wave_paper.Printer](ctx, ws, key); err != nil || printer.GetName() != "Added from device/a" {
		t.Fatalf("printer = %v, err = %v", printer, err)
	}

	// Refuse a different machine at the same key.
	if err := add("Other", "device/a", "e3248000-80ce-11db-8000-000000000002"); err == nil {
		t.Fatal("another printer took over the object")
	}

	// Leave out a deleted Device, and take it back with a new object.
	deleteObject(ctx, t, ws, "device/b")
	requireDevices(ctx, t, ws, key, "device/a")
	createDevice(ctx, t, ws, "device/b")
	if err := add("Again", "device/b", testUUID); err != nil {
		t.Fatal(err)
	}
	requireDevices(ctx, t, ws, key, "device/a", "device/b")

	// Add a deleted printer again, whose old Connections are still there.
	deleteObject(ctx, t, ws, key)
	if err := add("Again", "device/a", testUUID); err != nil {
		t.Fatal(err)
	}
	requireDevices(ctx, t, ws, key, "device/a")
}

// requireDevices requires Connections from exactly the given Devices.
func requireDevices(ctx context.Context, t *testing.T, ws world.WorldState, machineKey string, want ...string) {
	t.Helper()
	connections, err := s4wave_paper.ListConnections(ctx, ws, machineKey)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range connections {
		got = append(got, entry.Connection.GetDeviceObjectKey())
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("connected Devices = %v, want %v", got, want)
	}
}

// createDevice creates an empty Device at key.
func createDevice(ctx context.Context, t *testing.T, ws world.WorldState, key string) {
	t.Helper()
	state, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_device.Device{Label: key}, true)
		return nil
	})
	world.ReleaseObjectState(state)
	if err == nil {
		err = world_types.SetObjectType(ctx, ws, key, s4wave_device.DeviceTypeID)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// deleteObject deletes the object at key.
func deleteObject(ctx context.Context, t *testing.T, ws world.WorldState, key string) {
	t.Helper()
	if deleted, err := ws.DeleteObject(ctx, key); err != nil || !deleted {
		t.Fatalf("deleted = %v, err = %v", deleted, err)
	}
}
