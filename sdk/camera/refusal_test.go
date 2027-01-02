package s4wave_camera

import (
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestCreateCameraOpRefusals checks that the create operation refuses what the
// operation and the World decide as a *world.OpRefusedError, so a replay drops
// it instead of waiting to retry it.
func TestCreateCameraOpRefusals(t *testing.T) {
	// Create a Camera.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false))
	create := &CreateCameraOp{
		ObjectKey: "camera/one", Name: "One", DeviceObjectKey: "device/one", CapabilityId: "camera", Timestamp: timestamppb.Now(),
	}
	sender := tb.Volume.GetPeerID()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, create, sender); err != nil {
		t.Fatal(err)
	}

	// Refuse creating it again and malformed operations.
	noKey, noName, noTime := create.CloneVT(), create.CloneVT(), create.CloneVT()
	noKey.ObjectKey, noName.Name, noTime.Timestamp = "", "", nil
	for name, op := range map[string]world.Operation{
		"create again": create, "no key": noKey, "no name": noName, "no timestamp": noTime,
	} {
		if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, sender); !world.IsOpRefusedError(err) {
			t.Errorf("%s: err = %v, want *world.OpRefusedError", name, err)
		}
	}
}
