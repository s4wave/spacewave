//go:build !js

package s4wave_frametrack_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/media/camera"
	core_frametrack "github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/inproc"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_frametrack "github.com/s4wave/spacewave/sdk/frametrack"
	"github.com/sirupsen/logrus"
)

// errFirstPicture ends a Play call at its first picture.
var errFirstPicture = errors.New("first picture")

// TestPlayFallsBackFromOfflineRelay plays a placed camera whose track relay is
// on a Device that is offline but still published, and checks that the
// pictures come from the camera's own Device.
func TestPlayFallsBackFromOfflineRelay(t *testing.T) {
	// Start the camera Device and the viewer on one network.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	netw := inproc.NewNetwork()
	_, camST, _ := newSessionPeer(ctx, t, netw)
	viewerBus, viewerST, _ := newSessionPeer(ctx, t, netw)
	offline, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Serve the camera's unencrypted test pattern.
	const cameraProto, graphKey = "test/camera/fallback/1", "flowgraph/cameras"
	ctrl, err := camera.NewFactory(camST.GetChildBus()).Construct(ctx, &camera.Config{ProtocolId: cameraProto, SpaceId: testSpaceID}, controller.ConstructOpts{Logger: logrus.NewEntry(logrus.New())})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = ctrl.Execute(ctx) }()

	// Connect the camera node to a relay node on the offline Device.
	ws := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false)).WorldState
	device := func(id peer.ID, nodeID, kind, proto string) *s4wave_device.Device {
		return &s4wave_device.Device{PeerId: id.String(), Capabilities: []*s4wave_device.DeviceCapability{{
			Id: s4wave_flowgraph.NodeCapabilityID(graphKey, nodeID), Kind: kind,
			State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
			Link:  &s4wave_device.DeviceCapabilityLink{ProtocolId: proto},
		}}}
	}
	for key, body := range map[string]block.Block{
		"device/camera": device(camST.GetPeerID(), "camera", s4wave_device.DeviceCapabilityKindCamera, cameraProto),
		"device/relay":  device(offline.GetPeerID(), "relay", s4wave_device.DeviceCapabilityKindFlowgraphNode, "test/relay/1"),
		graphKey: &s4wave_flowgraph.Flowgraph{
			Nodes:       map[string]*s4wave_flowgraph.FlowgraphNode{"relay": {TypeId: s4wave_flowgraph.TrackRelayNodeTypeID}},
			Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{"cameras": {OutputNode: "camera", InputNode: "relay"}},
		},
	} {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(body, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	edge, err := s4wave_flowgraph.PlacementQuad(graphKey, "relay", &s4wave_flowgraph.FlowgraphPlacement{
		Kind: s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/relay",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.SetGraphQuad(ctx, edge); err != nil {
		t.Fatal(err)
	}

	// Play until the first picture.
	client := s4wave_frametrack.NewClient(
		viewerBus, ws, viewerST.GetPeerID(), "device/camera",
		s4wave_flowgraph.NodeCapabilityID(graphKey, "camera"), s4wave_device.DeviceCapabilityKindCamera,
	)
	err = client.Play(ctx, nil, func(ev *core_frametrack.FrameEvent) error {
		if ev.GetFrame() != nil {
			return errFirstPicture
		}
		return nil
	})
	if !errors.Is(err, errFirstPicture) {
		t.Fatalf("Play = %v, want the camera's first picture", err)
	}
}
