//go:build !js

package spacewave_cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/paper"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestChooseDevice verifies that the only Device needs no question, and that a
// list starts with this computer and ends with the Devices that are offline.
func TestChooseDevice(t *testing.T) {
	// Describe one Device of each kind, in the wrong order.
	online := &s4wave_device.DeviceStatus{Liveness: s4wave_device.DeviceLiveness_DEVICE_LIVENESS_ONLINE}
	entries := []deviceEntry{
		{key: "devices/a", device: &s4wave_device.Device{Label: "attic"}},
		{key: "devices/b", device: &s4wave_device.Device{Label: "barn", LastStatus: online}},
		{key: "devices/m", device: &s4wave_device.Device{Label: "mac"}},
	}

	// Take the only one.
	key, err := chooseDevice(entries[:1], nil)
	if err != nil || key != "devices/a" {
		t.Fatalf("key = %q, err = %v, want the only Device", key, err)
	}

	// Without a terminal the error lists the choices.
	_, err = chooseDevice(entries, func(key string) bool { return key == "devices/m" })
	if err == nil || !strings.HasSuffix(err.Error(), "mac (this computer), barn, attic (offline)") {
		t.Fatalf("err = %v, want the choices in order", err)
	}
	if _, err := chooseDevice(nil, nil); err == nil {
		t.Fatal("chose a Device of a Space without one")
	}
}

// TestChooseMachine verifies that add needs no name for the only machine, and
// matches a given name without regard to case.
func TestChooseMachine(t *testing.T) {
	found := []foundMachine{
		{identity: &paper.Identity{Id: "1", Name: "Office"}},
		{identity: &paper.Identity{Id: "2", Name: "Studio"}},
	}
	if got, err := printerKind.chooseMachine(found[:1], ""); err != nil || got.GetId() != "1" {
		t.Fatalf("machine = %v, err = %v, want the only one", got, err)
	}
	if got, err := printerKind.chooseMachine(found, "studio"); err != nil || got.GetId() != "2" {
		t.Fatalf("machine = %v, err = %v, want the named one", got, err)
	}
	if _, err := printerKind.chooseMachine(found, ""); err == nil || !strings.Contains(err.Error(), "Office, Studio") {
		t.Fatalf("err = %v, want both names", err)
	}
	if _, err := printerKind.chooseMachine(nil, ""); err == nil {
		t.Fatal("chose a machine from none")
	}
}

// TestPlacePaperNode verifies that sharing places one node on the Device, and
// that sharing again, or sharing a Device where someone placed a paper node by
// hand, adds no second one.
func TestPlacePaperNode(t *testing.T) {
	// Seed two Devices, one with a paper node placed by hand.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	device := &s4wave_device.Device{PeerId: "peer", Label: "mac"}
	err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		for _, key := range []string{"devices/mac", "devices/hand"} {
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(cursor *block.Cursor) error {
				cursor.SetBlock(device.CloneVT(), true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if err := world_types.SetObjectType(ctx, ws, key, s4wave_device.DeviceTypeID); err != nil {
				return err
			}
		}
		op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/hand", Name: "By hand"}
		if _, err := op.ApplyWorldOp(ctx, nil, ws, ""); err != nil {
			return err
		}
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, "flowgraph/hand", &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"mine": {TypeId: s4wave_flowgraph.PaperNodeTypeID}},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"mine": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
				Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "devices/hand",
			}}}},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Share each Device twice and read where its node is.
	for key, want := range map[string]s4wave_flowgraph.ObjectUse{
		"devices/mac":  {FlowgraphKey: "flowgraph/paper-mac", NodeID: paperNodeID},
		"devices/hand": {FlowgraphKey: "flowgraph/hand", NodeID: "mine"},
	} {
		for range 2 {
			graphKey, err := placePaperNode(ctx, tb.Engine, key, device)
			if err != nil || graphKey != want.FlowgraphKey {
				t.Fatalf("%s: flowgraph = %q, err = %v, want %q", key, graphKey, err, want.FlowgraphKey)
			}
		}
		err := world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
			uses, err := s4wave_flowgraph.ReadObjectUses(ctx, ws, key)
			if err != nil {
				return err
			}
			if len(uses) != 1 || !uses[0].Placed || uses[0].FlowgraphKey != want.FlowgraphKey || uses[0].NodeID != want.NodeID {
				t.Errorf("%s: uses = %+v, want one node in %s", key, uses, want.FlowgraphKey)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
