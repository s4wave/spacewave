package s4wave_scene_capture

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestMakeSplatRefusals checks what the app's Make a splat action refuses
// before it writes anything: a Device with no Worker, a Worker in no Cluster,
// and a name whose objects exist. It also checks that the action finds the
// Cluster from the Device alone.
func TestMakeSplatRefusals(t *testing.T) {
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := world.NewEngineWorldState(tb.Engine, true)

	// Store a Device with no Worker and one linked to worker/a.
	device := func(key string, caps ...*s4wave_device.DeviceCapability) {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{Label: key, Capabilities: caps}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err == nil {
			err = world_types.SetObjectType(ctx, ws, key, s4wave_device.DeviceTypeID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	device("device/bare")
	device("device/gpu", &s4wave_device.DeviceCapability{
		Id:    "forge-worker",
		Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
		State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
		Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: "worker/a", TypeId: forge_worker.WorkerTypeID},
	})
	op := &MakeSplatOp{Name: "room", DriveKey: "drive/a", Path: "room.mp4", DeviceKey: "device/bare"}
	refused := func(what string) {
		t.Helper()
		sysErr, err := op.ApplyWorldOp(ctx, nil, ws, "")
		if err == nil || sysErr || !world.IsOpRefusedError(err) {
			t.Fatalf("%s: sysErr=%v err=%v, want a refusal", what, sysErr, err)
		}
	}

	// Refuse the Device with no Worker, then the Worker in no Cluster.
	refused("device with no forge worker")
	op.DeviceKey = "device/gpu"
	refused("worker in no cluster")

	// Link the Worker to a Cluster, which the action finds from the Device.
	for _, key := range []string{"cluster/a", "worker/a"} {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("cluster/a", forge_cluster.PredClusterToWorker.String(), "worker/a", "")); err != nil {
		t.Fatal(err)
	}
	if key, err := DeviceCluster(ctx, ws, op.DeviceKey); err != nil || key != "cluster/a" {
		t.Fatalf("device cluster %q err=%v, want cluster/a", key, err)
	}

	// Refuse a name whose splat object exists, before writing the video.
	obj, err := ws.CreateObject(ctx, op.Splat(DefaultImages).Capture.SplatKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	refused("taken name")
	video := op.Splat(DefaultImages).Capture.VideoKey
	if obj, found, err := ws.GetObject(ctx, video); found || err != nil {
		world.ReleaseObjectState(obj)
		t.Fatalf("taken name wrote %s: found=%v err=%v", video, found, err)
	}

	// Refuse a name that is not one key segment.
	op.Name = "a/b"
	if err := op.Validate(); err == nil {
		t.Fatal("validate accepted a name with a slash")
	}
}
