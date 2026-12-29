//go:build !js

package device_flowgraph

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/callback"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/s4wave/spacewave/core/checkoutroot"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	core_poserecorder "github.com/s4wave/spacewave/core/poserecorder"
	core_tagdetector "github.com/s4wave/spacewave/core/tagdetector"
	terminal_remoteshell "github.com/s4wave/spacewave/core/terminal/remoteshell"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/media/camera"
	"github.com/s4wave/spacewave/media/display"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/testpattern"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	stream_listening "github.com/s4wave/spacewave/net/stream/listening"
	"github.com/s4wave/spacewave/net/transport/inproc"
	s4wave_camera "github.com/s4wave/spacewave/sdk/camera"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_nodetype "github.com/s4wave/spacewave/sdk/flowgraph/nodetype"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_poserecorder "github.com/s4wave/spacewave/sdk/scene/poserecorder"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	"github.com/sirupsen/logrus"
)

const (
	// testFlowgraphKey is the fixture graph.
	testFlowgraphKey = "flowgraph/main"
	// testSelfKey is the Device the fixture reconciles.
	testSelfKey = "device/self"
	// testOtherKey is the Device that runs the other end of each connection.
	testOtherKey = "device/other"
	// testSpaceID is the Space holding the fixture graph.
	testSpaceID = "test-space"
)

// TestReconciler runs a Reconciler for one Device against a World holding a
// Flowgraph that places a TCP Port and a Local Port on it, and checks the
// node state in the Device object through each policy, graph, and Session
// change.
func TestReconciler(t *testing.T) {
	// Bound the test, since a missing change would wait forever.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Seed this daemon's Device, another Device, and the Flowgraph.
	tb := world_testbed.MustDefault(t, ctx)
	engine := tb.Engine
	selfKey, selfPeer := newSessionPeer(t)
	otherPeer := newPeerID(t)
	seedFlowgraph(t, ctx, engine, map[string]string{testSelfKey: selfPeer, testOtherKey: otherPeer})

	// Allow only the TCP Port.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{NodeTypeId: []string{s4wave_flowgraph.TCPPortNodeTypeID}}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Serve the node types on the bus with this daemon's test state volume.
	b := tb.Bus
	release, err := b.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Connect a viewer and an unrelated account to the same in-process network.
	network := inproc.NewNetwork()
	viewer, viewerBus := newPluginPortPeer(t, ctx, le, network)
	outsider, _ := newPluginPortPeer(t, ctx, le, network)

	// Run the Device's Session transport and admit only the account viewer.
	var checkoutPublications sync.Mutex
	st, err := transport.NewSessionTransport(
		le,
		b,
		selfKey,
		"",
		"",
		transport.WithChildFactories(
			func(b bus.Bus) controller.Factory { return terminal_remoteshell.NewFactory(b) },
			func(b bus.Bus) controller.Factory { return camera.NewFactory(b) },
			func(b bus.Bus) controller.Factory {
				return checkoutroot.NewFactory(b, tb.Volume.GetID(), &checkoutPublications)
			},
			func(b bus.Bus) controller.Factory { return display.NewFactory(b) },
		),
		transport.WithInprocNetwork(network),
		transport.WithPeerAuthorizer(func(_ context.Context, id peer.ID) error {
			if id != viewer.GetPeerID() {
				return errors.New("fixture peer belongs to another account")
			}
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	sessionCtx, stopSession := context.WithCancel(ctx)
	sessionDone := make(chan struct{})
	go func() {
		defer close(sessionDone)
		_ = st.Execute(sessionCtx)
	}()
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Run the Reconciler until the test stops it, counting its holds on the
	// daemon.
	var holds atomic.Int32
	hold := func() func() {
		holds.Add(1)
		return func() { holds.Add(-1) }
	}
	forgeWorker := NewForgeWorkerWatch()
	runCtx, stop := context.WithCancel(ctx)
	runErr := make(chan error, 1)
	go func() {
		runErr <- NewReconciler(le, b, engine, tb.EngineID, testSpaceID, policy, forgeWorker, testSelfKey, selfPeer, hold).Run(runCtx)
	}()

	// Place a TCP Port and a Local Port on this Device. Each connects to a node
	// on the other Device, so this Device runs the forwarding end of one
	// connection and the listening end of the other.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"tcp-self":    portNode(s4wave_flowgraph.TCPPortNodeTypeID, "127.0.0.1:8080", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				"local-other": portNode(s4wave_flowgraph.LocalPortNodeTypeID, "127.0.0.1:0", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
				"local-self":  portNode(s4wave_flowgraph.LocalPortNodeTypeID, "127.0.0.1:0", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
				"tcp-other":   portNode(s4wave_flowgraph.TCPPortNodeTypeID, "127.0.0.1:8081", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"out": {OutputNode: "tcp-self", OutputPort: "stream", InputNode: "local-other", InputPort: "stream"},
				"in":  {OutputNode: "tcp-other", OutputPort: "stream", InputNode: "local-self", InputPort: "stream"},
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"tcp-self":    {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"local-self":  {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"local-other": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
				"tcp-other":   {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
			},
		})
		return err
	})

	// Require the disallowed Local Port to show as rejected while the TCP Port
	// shows as active.
	capabilities := waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "tcp-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "local-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	if detail := capabilities[capabilityID("local-self")].GetDetail(); !strings.Contains(detail, "not allowed") {
		t.Fatalf("rejected node detail %q does not state the policy", detail)
	}
	if len(capabilities) != 2 {
		t.Fatalf("device holds %d node capabilities, want only the nodes placed on it", len(capabilities))
	}
	if n := holds.Load(); n != 1 {
		t.Fatalf("reconciler holds the daemon %d times while a node runs, want 1", n)
	}

	// Allow the Local Port and require both ends to run.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.TCPPortNodeTypeID, s4wave_flowgraph.LocalPortNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}
	waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "tcp-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "local-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
	})

	// Remove the connection from the TCP Port and require its node to be
	// available while the other connection keeps running.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveConnectionIds: []string{"out"},
		})
		return err
	})
	waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "tcp-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE &&
			capabilityState(capabilities, "local-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
	})

	// Restart the Session transport and require the Local Port to run again on
	// the new Session bus.
	stopSession()
	<-sessionDone
	waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "local-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_DECLARED
	})
	go func() { _ = st.Execute(ctx) }()
	waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "local-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
	})

	// Allow the Checkout Root and place three on this Device: one that
	// advertises the skiffos root, one with a relative path, and one that
	// repeats the skiffos name.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.LocalPortNodeTypeID, s4wave_flowgraph.CheckoutRootNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}

	// Place two host directories with the same selection name and one invalid path.
	writableDir, readOnlyDir := t.TempDir(), t.TempDir()
	for _, dir := range []string{writableDir, readOnlyDir} {
		if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"root-a":        checkoutRootNode("skiffos", writableDir, "read-write"),
				"root-b":        checkoutRootNode("skiffos", readOnlyDir, "read-only"),
				"root-relative": checkoutRootNode("relative", "srv/relative", "read-only"),
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"root-a":        {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"root-b":        {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"root-relative": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
			},
		})
		return err
	})

	// Require the first root to serve, and the others to be rejected.
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "root-a") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "root-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED &&
			capabilityState(capabilities, "root-relative") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	rootCap := capabilities[capabilityID("root-a")]
	if rootCap.GetKind() != s4wave_device.DeviceCapabilityKindFilesystem {
		t.Fatalf("checkout root capability kind = %q, want %q", rootCap.GetKind(), s4wave_device.DeviceCapabilityKindFilesystem)
	}
	if detail := capabilities[capabilityID("root-b")].GetDetail(); !strings.Contains(detail, testFlowgraphKey+"/root-a") {
		t.Fatalf("duplicate root detail %q does not name the node that keeps the root", detail)
	}

	// Require the Device to select only the root that is available.
	device := &s4wave_device.Device{}
	for _, capability := range capabilities {
		device.Capabilities = append(device.Capabilities, capability)
	}
	if root := device.FindSelectableCheckoutRoot("skiffos"); root.GetId() != capabilityID("root-a") {
		t.Fatalf("selectable skiffos root = %v, want the capability of root-a", root)
	}
	if root := device.FindSelectableCheckoutRoot("relative"); root != nil {
		t.Fatalf("selectable relative root = %v, want none", root)
	}

	// Verify the advertised protocol accepts the account peer and refuses an outsider.
	t.Run("CheckoutRootAdmission", func(t *testing.T) {
		id := protocol.ID(rootCap.GetLink().GetProtocolId())
		checkCheckoutRootAccess(t, ctx, st.GetPeerID(), viewer, id, writableDir, true)
		refused := openFrameControl(t, ctx, st.GetPeerID(), outsider, id).GetStream()
		checkFrameControlClosed(t, refused)
	})

	// Access the same folder through a Device Resource using the viewer's Session.
	t.Run("CheckoutRootResource", func(t *testing.T) {
		checkCheckoutRootResource(t, ctx, le, viewerBus, viewer.GetPeerID(), engine, rootCap.GetId(), writableDir)
	})

	// A host edit reaches the peer without going through any UnixFS mutation.
	t.Run("CheckoutRootWatch", func(t *testing.T) {
		id := protocol.ID(rootCap.GetLink().GetProtocolId())
		checkCheckoutRootWatch(t, ctx, st.GetPeerID(), viewer, id, writableDir)
	})

	// Remove the node that keeps the skiffos root and require its capability to
	// leave the Device, even though it is a filesystem one, and the repeated
	// root to take over.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveNodeIds: []string{"root-a"},
		})
		return err
	})
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "root-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
	})
	if _, ok := capabilities[capabilityID("root-a")]; ok {
		t.Fatal("removed checkout root node still has a capability")
	}

	// A fully specified write to the read-only root leaves the host file untouched.
	t.Run("CheckoutRootReadOnly", func(t *testing.T) {
		id := protocol.ID(capabilities[capabilityID("root-b")].GetLink().GetProtocolId())
		checkCheckoutRootAccess(t, ctx, st.GetPeerID(), viewer, id, readOnlyDir, false)
	})

	// Allow the Remote Shell and leave the Camera and Display out of policy.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.LocalPortNodeTypeID, s4wave_flowgraph.CheckoutRootNodeTypeID, s4wave_flowgraph.RemoteShellNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}

	// Run the same AVC subscription against the hardware source on its build host.
	displayParameters := map[string]string{}
	switch {
	case os.Getenv("SPACEWAVE_TEST_PRIVATE_PLASMA_HELPER") != "":
		displayParameters["source"] = "plasma"
	case os.Getenv("SPACEWAVE_GST_TEST_HELPER") != "":
		displayParameters["source"] = "gstreamer-test"
	}
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"shell-a":   {TypeId: s4wave_flowgraph.RemoteShellNodeTypeID},
				"shell-b":   {TypeId: s4wave_flowgraph.RemoteShellNodeTypeID},
				"camera":    {TypeId: s4wave_flowgraph.CameraNodeTypeID},
				"display-a": {TypeId: s4wave_flowgraph.DisplayNodeTypeID, Parameters: map[string]string{"codec": "jpeg"}},
				"display-b": {TypeId: s4wave_flowgraph.DisplayNodeTypeID, Parameters: displayParameters},
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"shell-a":   {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"shell-b":   {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"camera":    {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"display-a": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"display-b": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
			},
		})
		return err
	})
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "shell-a") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "shell-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED &&
			capabilityState(capabilities, "camera") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED &&
			capabilityState(capabilities, "display-a") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	if kind := capabilities[capabilityID("shell-a")].GetKind(); kind != s4wave_device.DeviceCapabilityKindRemoteShell {
		t.Fatalf("remote shell capability kind = %q, want %q", kind, s4wave_device.DeviceCapabilityKindRemoteShell)
	}

	if detail := capabilities[capabilityID("camera")].GetDetail(); !strings.Contains(detail, `node type "camera" is not allowed by the Device policy`) {
		t.Fatalf("rejected camera detail = %q", detail)
	}

	if detail := capabilities[capabilityID("display-a")].GetDetail(); !strings.Contains(detail, `node type "display" is not allowed by the Device policy`) {
		t.Fatalf("rejected display detail = %q", detail)
	}

	// Allow the Camera and Display and keep only the first placed display.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{
			s4wave_flowgraph.LocalPortNodeTypeID, s4wave_flowgraph.CheckoutRootNodeTypeID,
			s4wave_flowgraph.RemoteShellNodeTypeID, s4wave_flowgraph.CameraNodeTypeID, s4wave_flowgraph.DisplayNodeTypeID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "camera") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "display-a") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE &&
			capabilityState(capabilities, "display-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	if detail := capabilities[capabilityID("display-b")].GetDetail(); !strings.Contains(detail, "already provided") {
		t.Fatalf("second display was refused for the wrong reason: %q", detail)
	}

	// Attach both viewers to the capabilities that their placed nodes publish.
	cameraCap := capabilities[capabilityID("camera")]
	controlProtocol := protocol.ID(cameraCap.GetLink().GetProtocolId())
	wantProtocol, err := s4wave_flowgraph.NodePortProtocolID(testFlowgraphKey, "camera", "frames")
	if err != nil {
		t.Fatal(err)
	}
	if cameraCap.GetKind() != s4wave_device.DeviceCapabilityKindCamera || controlProtocol != wantProtocol {
		t.Fatalf("camera capability kind = %q, protocol = %q", cameraCap.GetKind(), controlProtocol)
	}

	// Exercise the control and group protocols over authenticated peer links.
	frames := checkCameraSubscription(
		t, ctx, tb.WorldState, st.GetPeerID(), viewer, viewerBus, outsider, controlProtocol, cameraCap.GetId(),
	)

	displayCap := capabilities[capabilityID("display-a")]
	displayProtocol := protocol.ID(displayCap.GetLink().GetProtocolId())
	if displayCap.GetKind() != s4wave_device.DeviceCapabilityKindDisplay || displayProtocol != display.ControlProtocolID(displayCap.GetId()) {
		t.Fatalf("display capability kind = %q, protocol = %q", displayCap.GetKind(), displayProtocol)
	}
	jpegFrames := openDisplay(t, ctx, engine, viewerBus, viewer.GetPeerID(), displayCap.GetId(), "display/jpeg")
	checkDisplayJPEG(t, ctx, st.GetPeerID(), outsider, displayProtocol, jpegFrames)

	// Move to the next eligible display and decode its AVC stream.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveNodeIds: []string{"display-a"},
		})
		return err
	})
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilities[capabilityID("display-a")] == nil &&
			capabilityState(capabilities, "display-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
	})
	checkFrameTrackEnded(t, jpegFrames.Recv)
	avcFrames := openDisplay(t, ctx, engine, viewerBus, viewer.GetPeerID(), capabilities[capabilityID("display-b")].GetId(), "display/avc")
	checkDisplayAVC(t, avcFrames)

	// Revoke the policy while both admitted subscriptions are live.
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.ForgeWorkerNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}
	waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "camera") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED &&
			capabilityState(capabilities, "display-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	checkFrameTrackEnded(t, avcFrames.Recv)
	checkFrameTrackEnded(t, frames.Recv)

	// Create four Workers for the Forge Worker nodes: two
	// in a Cluster and one outside any, plus one in the Cluster that acts as
	// another peer.
	foreignKey, _ := newSessionPeer(t)
	createWorkers(t, ctx, engine, "cluster/main", map[string]crypto.PubKey{
		"worker/a":       selfKey.GetPublic(),
		"worker/b":       selfKey.GetPublic(),
		"worker/foreign": foreignKey.GetPublic(),
	})
	createWorkers(t, ctx, engine, "", map[string]crypto.PubKey{"worker/orphan": selfKey.GetPublic()})

	// Place a Forge Worker for the Worker outside a Cluster and one for the
	// Worker of another peer. Require both to be rejected with their rule
	// and no declaration for the plugin.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"fw-orphan":  forgeWorkerNode("worker/orphan"),
				"fw-foreign": forgeWorkerNode("worker/foreign"),
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"fw-orphan":  {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"fw-foreign": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
			},
		})
		return err
	})
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "fw-orphan") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED &&
			capabilityState(capabilities, "fw-foreign") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	if detail := capabilities[capabilityID("fw-orphan")].GetDetail(); !strings.Contains(detail, "not assigned to a Cluster") {
		t.Fatalf("orphan Forge Worker detail %q does not state the Cluster rule", detail)
	}
	if detail := capabilities[capabilityID("fw-foreign")].GetDetail(); !strings.Contains(detail, "do not include Device peer "+strconv.Quote(selfPeer)) {
		t.Fatalf("foreign Forge Worker detail %q does not state the peer rule", detail)
	}
	if value, err := forgeWorker.WaitForgeWorker(ctx, tb.EngineID, 0); err != nil || len(value.GetDeclaration()) != 0 {
		t.Fatalf("rejected Forge Worker reached the plugin: declaration %v, error %v", value, err)
	}

	// Place two Forge Workers for Workers in the Cluster and require the first
	// to show as available and to reach the plugin, and the second to show as
	// rejected.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"fw-a": forgeWorkerNode("worker/a"),
				"fw-b": forgeWorkerNode("worker/b"),
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"fw-a": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"fw-b": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
			},
		})
		return err
	})
	capabilities = waitCapabilities(t, ctx, engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return capabilityState(capabilities, "fw-a") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE &&
			capabilityState(capabilities, "fw-b") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_REJECTED
	})
	if detail := capabilities[capabilityID("fw-b")].GetDetail(); !strings.Contains(detail, testFlowgraphKey+"/fw-a") {
		t.Fatalf("second Forge Worker detail %q does not name the node that keeps the Worker", detail)
	}
	if kind := capabilities[capabilityID("fw-a")].GetKind(); kind != s4wave_device.DeviceCapabilityKindForgeWorker {
		t.Fatalf("Forge Worker capability kind = %q, want %q", kind, s4wave_device.DeviceCapabilityKindForgeWorker)
	}
	expectDeclaration(t, ctx, forgeWorker, tb.EngineID, forgeWorkerDeclaration("worker/a"))

	// Approve an image signer for this Space and another for a different Space, and
	// require the Worker to get only its own Space's.
	changed, err := device_policy.ReadFile(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	changed.LaunchApproval = []*device_policy.LaunchApproval{
		{SpaceId: testSpaceID, ImageSignerIds: []string{selfPeer}},
		{SpaceId: "another-space", ImageSignerIds: []string{viewer.GetPeerID().String()}},
	}
	if err := device_policy.WriteFile(stateRoot, changed); err != nil {
		t.Fatal(err)
	}
	if err := policy.Reload(); err != nil {
		t.Fatal(err)
	}
	var revision uint64
	for {
		value, err := forgeWorker.WaitForgeWorker(ctx, tb.EngineID, revision)
		if err != nil {
			t.Fatalf("approved image signer never reached the Worker: %v", err)
		}
		if signers := value.GetImageSignerIds(); len(signers) != 0 {
			if !slices.Equal(signers, []string{selfPeer}) {
				t.Fatalf("image signers %v, want %v", signers, []string{selfPeer})
			}
			break
		}
		revision = value.GetRevision()
	}

	// Remove the first node and require the second to take over.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveNodeIds: []string{"fw-a"},
		})
		return err
	})
	expectDeclaration(t, ctx, forgeWorker, tb.EngineID, forgeWorkerDeclaration("worker/b"))

	// Remove the second node and require the plugin to lose the declaration.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveNodeIds: []string{"fw-b"},
		})
		return err
	})
	expectDeclaration(t, ctx, forgeWorker, tb.EngineID, nil)

	// Place a Forge Worker again, stop the Reconciler, and require it to
	// withdraw the declaration and release the daemon.
	commit(t, ctx, engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"fw-a": forgeWorkerNode("worker/a")},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"fw-a": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}}},
		})
		return err
	})
	expectDeclaration(t, ctx, forgeWorker, tb.EngineID, forgeWorkerDeclaration("worker/a"))
	stop()
	if err := <-runErr; err != nil {
		t.Fatal(err)
	}
	if value, err := forgeWorker.WaitForgeWorker(ctx, tb.EngineID, 0); err != nil || len(value.GetDeclaration()) != 0 {
		t.Fatalf("stopped Reconciler left declaration %v, error %v", value, err)
	}
	if n := holds.Load(); n != 0 {
		t.Fatalf("reconciler holds the daemon %d times after it stops, want 0", n)
	}
}

// TestTrackPort connects a camera on one Device to a probe node on another
// through track ports. The probe's Device must subscribe to the camera's track
// and receive its color bars, and removing the connection must end the
// subscription.
func TestTrackPort(t *testing.T) {
	// Bound the test, since a missing change would wait forever.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Seed the camera's Device, the probe's Device, and the Flowgraph.
	tb := world_testbed.MustDefault(t, ctx)
	cameraKey, cameraPeer := newSessionPeer(t)
	probeKey, probePeer := newSessionPeer(t)
	seedFlowgraph(t, ctx, tb.Engine, map[string]string{testSelfKey: cameraPeer, testOtherKey: probePeer})

	// Allow the camera and the probe on both Devices.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.CameraNodeTypeID, trackProbeNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Serve the core node types and the probe on the World's bus.
	releaseTypes, err := tb.Bus.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTypes()
	releaseProbe, err := tb.Bus.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(s4wave_flowgraph.LookupFlowgraphNodeType)
		if !ok || dir.LookupFlowgraphNodeTypeID() != trackProbeNodeTypeID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]s4wave_flowgraph.LookupFlowgraphNodeTypeValue{trackProbe{}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseProbe()

	// Run each Device's Session on one network, each admitting the other.
	network := inproc.NewNetwork()
	packets := make(chan *track.Packet, 8)
	ended := make(chan error, 4)
	runDeviceSession(t, ctx, le, tb.Bus, cameraKey, network, probePeer,
		func(b bus.Bus) controller.Factory { return camera.NewFactory(b) })
	runDeviceSession(t, ctx, le, tb.Bus, probeKey, network, cameraPeer,
		func(b bus.Bus) controller.Factory { return &trackProbeFactory{b: b, packets: packets, ended: ended} })

	// Run a Reconciler for each Device until the test ends.
	runCtx, stop := context.WithCancel(ctx)
	var reconcilers sync.WaitGroup
	defer func() { stop(); reconcilers.Wait() }()
	for key, peerID := range map[string]string{testSelfKey: cameraPeer, testOtherKey: probePeer} {
		reconcilers.Go(func() {
			hold := func() func() { return func() {} }
			_ = NewReconciler(le, tb.Bus, tb.Engine, tb.EngineID, testSpaceID, policy, NewForgeWorkerWatch(), key, peerID, hold).Run(runCtx)
		})
	}

	// Place the camera on one Device and the probe on the other, and connect
	// the camera's frames to the probe.
	commit(t, ctx, tb.Engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"camera": trackNode(s4wave_flowgraph.CameraNodeTypeID, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				"probe":  trackNode(trackProbeNodeTypeID, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"camera-probe": {OutputNode: "camera", OutputPort: "frames", InputNode: "probe", InputPort: "frames"},
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"camera": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"probe":  {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
			},
		})
		return err
	})

	// The probe receives the camera's color bars in rising groups.
	var pictures frametrack.Pictures
	var sequence uint64
	for range 2 {
		var packet *track.Packet
		select {
		case packet = <-packets:
		case err := <-ended:
			t.Fatalf("probe subscription ended before two pictures: %v", err)
		case <-ctx.Done():
			t.Fatal("probe received no picture through the connection")
		}
		picture := pictures.Packet(packet)
		if picture == nil {
			t.Fatalf("probe received %v, want a picture", packet)
		}
		checkCameraPicture(t, picture.GetFormat(), picture.GetFrame())
		if picture.GetGroupSequence() <= sequence {
			t.Fatalf("probe group %d after sequence %d", picture.GetGroupSequence(), sequence)
		}
		sequence = picture.GetGroupSequence()
	}

	// Removing the connection stops the probe's subscription.
	commit(t, ctx, tb.Engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveConnectionIds: []string{"camera-probe"},
		})
		return err
	})
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("probe subscription ended with %v, want its controller stopped", err)
		}
	case <-ctx.Done():
		t.Fatal("probe subscription outlived its connection")
	}
}

// TestTagDetector places the AprilTag test pattern camera on one Device and
// a detector on the other, connected by the camera's frames, with a Scene
// that anchors tag 0 and moves tag 1 and the camera's frame by the detector's
// poses. A probe on the camera's Device subscribes to the poses: the camera
// frame and tag 1 must land where the pattern drew them, in the root. A pose
// recorder on the camera's Device stores the poses for recordFor, which
// POSE_RECORD_DURATION may lengthen, such as to an hour.
func TestTagDetector(t *testing.T) {
	// Bound the test, since a missing pose would wait forever.
	recordFor := 25 * time.Second
	if d := os.Getenv("POSE_RECORD_DURATION"); d != "" {
		var err error
		if recordFor, err = time.ParseDuration(d); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second+recordFor)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Seed the Devices and the Flowgraph, with the Scene operations.
	tb := world_testbed.MustDefault(t, ctx)
	cameraKey, cameraPeer := newSessionPeer(t)
	detectorKey, detectorPeer := newSessionPeer(t)
	seedFlowgraph(t, ctx, tb.Engine, map[string]string{testSelfKey: cameraPeer, testOtherKey: detectorPeer})
	opc := world.NewLookupOpController("test-scene-ops", tb.EngineID, world.NewSchema(s4wave_scene.SceneTypes).LookupOp)
	releaseOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOps()

	// Anchor tag 0 in the root, turned 30 degrees about +Y, and give tag 1
	// and the camera live frames the detector moves.
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	root := s4wave_scene.RootFrameKey("scene/room")
	half := math.Pi / 12
	anchorAt := &s4wave_scene.Transform{
		Position:    &s4wave_scene.Vec3{X: 1, Y: 0.5, Z: -2},
		Orientation: &s4wave_scene.Quat{Y: math.Sin(half), W: math.Cos(half)},
		Scale:       1,
	}
	live := &s4wave_scene.LivePose{FlowgraphKey: testFlowgraphKey, NodeId: "detector", Port: s4wave_tagdetector.PosesPort}
	tag36 := s4wave_scene.SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11
	for _, op := range []world.Operation{
		&s4wave_scene.CreateSceneOp{ObjectKey: "scene/room", Name: "Room", Timestamp: now},
		&s4wave_scene.CreateSpatialTagOp{ObjectKey: "tag/anchor", Family: tag36, TagId: testpattern.AnchorTagID, Size: testpattern.AnchorTagSize, Timestamp: now},
		&s4wave_scene.CreateSpatialTagOp{ObjectKey: "tag/moving", Family: tag36, TagId: testpattern.MovingTagID, Size: testpattern.MovingTagSize, Timestamp: now},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/anchor", ParentKey: root, ObjectKey: "tag/anchor", Transform: anchorAt, Timestamp: now},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/moving", ParentKey: root, ObjectKey: "tag/moving", Transform: s4wave_scene.IdentityTransform(), Timestamp: now, LivePose: live},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/camera", ParentKey: root, Transform: s4wave_scene.IdentityTransform(), Timestamp: now, LivePose: live},
	} {
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err != nil {
			t.Fatal(err)
		}
	}

	// Allow the camera, the detector and the probe on both Devices.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{
		NodeTypeId: []string{s4wave_flowgraph.CameraNodeTypeID, s4wave_tagdetector.NodeTypeID, s4wave_poserecorder.NodeTypeID, trackProbeNodeTypeID},
	}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Serve the core node types and the probe on the World's bus.
	releaseTypes, err := tb.Bus.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTypes()
	releaseProbe, err := tb.Bus.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(s4wave_flowgraph.LookupFlowgraphNodeType)
		if !ok || dir.LookupFlowgraphNodeTypeID() != trackProbeNodeTypeID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]s4wave_flowgraph.LookupFlowgraphNodeTypeValue{trackProbe{}}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseProbe()

	// Run the camera, the recorder and the probe on one Device, the detector
	// on the other.
	network := inproc.NewNetwork()
	packets := make(chan *track.Packet, 8)
	ended := make(chan error, 4)
	runDeviceSession(t, ctx, le, tb.Bus, cameraKey, network, detectorPeer,
		func(b bus.Bus) controller.Factory { return camera.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return core_poserecorder.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return &trackProbeFactory{b: b, packets: packets, ended: ended} })
	runDeviceSession(t, ctx, le, tb.Bus, detectorKey, network, cameraPeer,
		func(b bus.Bus) controller.Factory { return core_tagdetector.NewFactory(b) })

	// Run a Reconciler for each Device until the test ends.
	runCtx, stop := context.WithCancel(ctx)
	var reconcilers sync.WaitGroup
	defer func() { stop(); reconcilers.Wait() }()
	for key, peerID := range map[string]string{testSelfKey: cameraPeer, testOtherKey: detectorPeer} {
		reconcilers.Go(func() {
			hold := func() func() { return func() {} }
			_ = NewReconciler(le, tb.Bus, tb.Engine, tb.EngineID, testSpaceID, policy, NewForgeWorkerWatch(), key, peerID, hold).Run(runCtx)
		})
	}

	// Connect the tag camera to the detector, and the poses to the probe and
	// the recorder.
	cameraNode := trackNode(s4wave_flowgraph.CameraNodeTypeID, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)
	cameraNode.Parameters = map[string]string{"pattern": "tags"}
	tc := testpattern.TagCamera
	format := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	detectorNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_tagdetector.NodeTypeID,
		Ports:  s4wave_tagdetector.NodeType{}.GetPorts(),
		Parameters: map[string]string{
			s4wave_tagdetector.ParamFx: format(tc.Fx), s4wave_tagdetector.ParamFy: format(tc.Fy),
			s4wave_tagdetector.ParamCx: format(tc.Cx), s4wave_tagdetector.ParamCy: format(tc.Cy),
		},
	}
	probeNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId: trackProbeNodeTypeID,
		Ports: []*s4wave_flowgraph.FlowgraphPort{{
			Name: "frames", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: s4wave_flowgraph.PoseTrackPortTypeID,
		}},
	}
	recorderNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId:    s4wave_poserecorder.NodeTypeID,
		Ports:     s4wave_poserecorder.NodeType{}.GetPorts(),
		ObjectKey: "poses/room",
	}
	commit(t, ctx, tb.Engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"camera": cameraNode, "detector": detectorNode, "probe": probeNode, "recorder": recorderNode},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"camera-detector":   {OutputNode: "camera", OutputPort: "frames", InputNode: "detector", InputPort: s4wave_tagdetector.FramesPort},
				"detector-probe":    {OutputNode: "detector", OutputPort: s4wave_tagdetector.PosesPort, InputNode: "probe", InputPort: "frames"},
				"detector-recorder": {OutputNode: "detector", OutputPort: s4wave_tagdetector.PosesPort, InputNode: "recorder", InputPort: s4wave_poserecorder.PosesPort},
			},
			SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
				"camera":   {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"detector": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
				"probe":    {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
				"recorder": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
			},
		})
		return err
	})

	// Apply the poses until one picture has moved both frames.
	var view posetrack.View
	var cam, moving *posetrack.Pose
	for cam == nil || moving == nil || !cam.GetCapturedAt().AsTime().Equal(moving.GetCapturedAt().AsTime()) {
		select {
		case packet := <-packets:
			if _, err := view.Apply(packet); err != nil {
				t.Fatal(err)
			}
		case err := <-ended:
			t.Fatalf("pose subscription ended before both poses: %v", err)
		case <-ctx.Done():
			t.Fatalf("probe saw camera %v and tag %v, want both from one picture", cam, moving)
		}
		cam, moving = view.Pose("frame/camera"), view.Pose("frame/moving")
	}

	// The pattern draws tag 0 straight ahead of the camera at (-0.25, 0,
	// -1.2) in its frame, so the camera sits back from the anchor by the
	// reverse. It draws tag 1 at (0.2 + 0.08 cos a, -0.08 sin a, -1.2),
	// turned by -a about the camera's axis, at the angle a of the picture's
	// capture time.
	wantCamera := anchorAt.Compose(&s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 0.25, Z: 1.2}, Scale: 1})
	drawn := testpattern.MovingTagPose(moving.GetCapturedAt().AsTime())
	c, sn := drawn.Rotation[0], drawn.Rotation[3]
	a := math.Atan2(sn, c)
	wantMoving := wantCamera.Compose(&s4wave_scene.Transform{
		Position:    &s4wave_scene.Vec3{X: 0.2 + 0.08*c, Y: -0.08 * sn, Z: -1.2},
		Orientation: &s4wave_scene.Quat{Z: math.Sin(-a / 2), W: math.Cos(-a / 2)},
		Scale:       1,
	})

	// Compare where each pose maps its origin and two axis points, which
	// shows both its position and its rotation. Tag 1 seen from the camera
	// holds to a centimeter. The camera's place in the root carries the
	// anchor's rotation error, a few degrees for a tag seen face on, times
	// the 1.2 m to the anchor, so it holds to 8 cm; a wrong axis or sign
	// would put it meters off.
	var failed bool
	for _, check := range []struct {
		name      string
		got, want *s4wave_scene.Transform
		bound     float64
	}{
		{"camera", cam.GetTransform(), wantCamera, 0.08},
		{"tag 1", moving.GetTransform(), wantMoving, 0.08},
		{"tag 1 from the camera", cam.GetTransform().Inverse().Compose(moving.GetTransform()), wantCamera.Inverse().Compose(wantMoving), 0.01},
	} {
		for _, p := range []*s4wave_scene.Vec3{{}, {X: 0.1}, {Y: 0.1}} {
			g, w := check.got.Apply(p), check.want.Apply(p)
			dist := math.Sqrt(math.Pow(g.GetX()-w.GetX(), 2) + math.Pow(g.GetY()-w.GetY(), 2) + math.Pow(g.GetZ()-w.GetZ(), 2))
			t.Logf("%s maps %v to %v, want %v: off by %.4f m", check.name, p, g, w, dist)
			failed = failed || dist > check.bound
		}
	}
	if failed {
		t.Fatal("a pose is farther from where the pattern drew it than its bound")
	}

	// Watch the poses as the camera's Session would through the Flowgraph
	// Resource: the detector's Device online, then the opened track, then
	// units that move both live frames.
	sessionPeer, err := peer.IDB58Decode(cameraPeer)
	if err != nil {
		t.Fatal(err)
	}
	resource := s4wave_flowgraph.NewFlowgraphResource(ws, tb.Engine, tb.Bus, tb.EngineID, testFlowgraphKey, sessionPeer, nil)
	client := s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))))
	strm, err := client.WatchNodeTrack(ctx, &s4wave_flowgraph.WatchNodeTrackRequest{NodeId: "detector", Port: s4wave_tagdetector.PosesPort})
	if err != nil {
		t.Fatal(err)
	}
	var online, opened bool
	var watched posetrack.View
	for watched.Pose("frame/camera") == nil || watched.Pose("frame/moving") == nil {
		ev, err := strm.Recv()
		if err != nil {
			t.Fatalf("node track watch ended before both poses: %v", err)
		}
		switch state := ev.GetState().(type) {
		case *s4wave_flowgraph.NodeTrackEvent_Device:
			online = state.Device.GetState() == s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE
		case *s4wave_flowgraph.NodeTrackEvent_Opened:
			if !online {
				t.Fatal("node track opened before its Device was online")
			}
			opened = true
		case *s4wave_flowgraph.NodeTrackEvent_Unit:
			if !opened {
				t.Fatal("node track sent a unit before it opened")
			}
			if _, err := watched.Apply(&track.Packet{Frame: state.Unit.GetFrame()}); err != nil {
				t.Fatal(err)
			}
		case *s4wave_flowgraph.NodeTrackEvent_Ended:
			t.Fatalf("node track ended before both poses: %s", state.Ended.GetError())
		}
	}

	// Measure each picture's latency from its capture to the receipt of its
	// poses through the Flowgraph Resource, over three seconds of the
	// pattern. Keyframes resend held poses, so only a newer capture counts.
	var ages []time.Duration
	var newest time.Time
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		ev, err := strm.Recv()
		if err != nil {
			t.Fatalf("node track watch ended while measuring: %v", err)
		}
		if ended := ev.GetEnded(); ended != nil {
			t.Fatalf("node track ended while measuring: %s", ended.GetError())
		}
		unit := ev.GetUnit()
		if unit == nil {
			continue
		}
		received := time.Now()
		var poses posetrack.Poses
		if err := poses.UnmarshalVT(unit.GetFrame().GetData()); err != nil {
			t.Fatal(err)
		}
		for _, pose := range poses.GetPoses() {
			if at := pose.GetCapturedAt().AsTime(); at.After(newest) {
				newest = at
				ages = append(ages, received.Sub(at))
			}
		}
	}
	_ = strm.Close()

	// Hold the 95th percentile under the Scene's 200 ms live target.
	if len(ages) < 10 {
		t.Fatalf("measured %d pictures in three seconds, want at least 10", len(ages))
	}
	slices.Sort(ages)
	p50, p95 := ages[len(ages)/2], ages[len(ages)*95/100]
	t.Logf("capture to pose receipt over %d pictures: p50 %v, p95 %v, max %v", len(ages), p50, p95, ages[len(ages)-1])
	// The race detector slows every step several times over, so only an
	// uninstrumented binary is held to the live target.
	if p95 > 200*time.Millisecond && !raceEnabled {
		t.Fatalf("capture to pose receipt p95 %v, want under 200ms", p95)
	}
	checkPoseRecording(t, ctx, ws, "poses/room", packets, ended, started.Add(recordFor))
}

// checkPoseRecording collects the probe's poses until the deadline, waits for
// the recorder to commit past the last of them, and checks that every
// recorded series reads back within its tolerance at each pose the probe saw.
// It logs the recording's stored bytes per second.
func checkPoseRecording(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	key string,
	packets <-chan *track.Packet,
	ended <-chan error,
	deadline time.Time,
) {
	t.Helper()

	// Collect each newer pose of each frame until the deadline.
	type sample struct {
		t      int64
		values [7]float64
	}
	seen := make(map[string][]sample)
	var view posetrack.View
	var last int64
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	for collecting := true; collecting; {
		select {
		case packet := <-packets:
			poses, err := view.Apply(packet)
			if err != nil {
				t.Fatal(err)
			}
			for _, pose := range poses {
				at := pose.GetCapturedAt().AsTime().UnixMilli()
				s := seen[pose.GetFrameKey()]
				if len(s) != 0 && at <= s[len(s)-1].t {
					continue
				}
				p, o := pose.GetTransform().GetPosition(), pose.GetTransform().GetOrientation()
				seen[pose.GetFrameKey()] = append(s, sample{at, [7]float64{p.GetX(), p.GetY(), p.GetZ(), o.GetX(), o.GetY(), o.GetZ(), o.GetW()}})
				last = max(last, at)
			}
		case err := <-ended:
			t.Fatalf("probe subscription ended while recording: %v", err)
		case <-timer.C:
			collecting = false
		case <-ctx.Done():
			t.Fatal("recording outlived the test")
		}
	}

	// Watch the recording through its Resource until a commit passes the
	// last collected pose, keeping each series' knots later than its
	// latest, as a viewer does.
	type series struct {
		frame, component string
		knots            [][2]float64
		bytes            int
	}
	recorded := make(map[uint64]*series)
	var first, committed int64
	var total int
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	responses := make(chan *s4wave_timeseries.WatchSegmentsResponse)
	watchErr := make(chan error, 1)
	go func() {
		strm := &segmentStream{ctx: watchCtx, out: responses}
		watchErr <- s4wave_timeseries.NewResource(ws, nil, key).WatchSegments(&s4wave_timeseries.WatchSegmentsRequest{}, strm)
	}()
	for committed < last {
		var resp *s4wave_timeseries.WatchSegmentsResponse
		select {
		case resp = <-responses:
		case err := <-watchErr:
			t.Fatalf("segment watch ended: %v", err)
		case <-ctx.Done():
			t.Fatalf("recorder never committed past %d", last)
		}
		committed = resp.GetThrough()
		for _, named := range resp.GetSeries() {
			lset := timeseries.ToLabels(named.GetLabels())
			recorded[named.GetSeries()] = &series{frame: lset.Get(core_poserecorder.FrameLabel), component: lset.Get(core_poserecorder.ComponentLabel)}
		}
		for _, seg := range resp.GetSegments() {
			if first == 0 {
				first = seg.GetMinTime()
			}
			total += seg.SizeVT()
			for _, sc := range seg.GetSeries() {
				s := recorded[sc.GetSeries()]
				if s == nil {
					t.Fatalf("segment names series %d before the watch named it", sc.GetSeries())
				}
				for _, c := range sc.GetChunks() {
					s.bytes += len(c.GetData())
					smp, _, err := c.Decode()
					if err != nil {
						t.Fatal(err)
					}
					it := smp.Iterator(nil)
					for it.Next() == chunkenc.ValFloat {
						kt, kv := it.At()
						if n := len(s.knots); n == 0 || float64(kt) > s.knots[n-1][0] {
							s.knots = append(s.knots, [2]float64{float64(kt), kv})
						}
					}
					if err := it.Err(); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	}
	stopWatch()

	// Each frame the probe saw has seven series, and each reads back within
	// its tolerance at every pose, by linear interpolation between knots.
	position, angle := (&s4wave_poserecorder.Config{}).Tolerances()
	quat := angle * math.Pi / 180 / 4
	if want := 7 * len(seen); len(recorded) != want {
		t.Fatalf("recorded %d series, want %d for %d frames", len(recorded), want, len(seen))
	}
	frameBytes := make(map[string]int)
	var knots int
	for _, s := range recorded {
		frameBytes[s.frame] += s.bytes
		knots += len(s.knots)
		i := slices.Index(core_poserecorder.Components[:], s.component)
		bound := position
		if i >= 3 {
			bound = quat
		}
		k := 0
		for _, smp := range seen[s.frame] {
			if smp.t < first || smp.t > committed {
				continue
			}
			for k+1 < len(s.knots) && s.knots[k+1][0] <= float64(smp.t) {
				k++
			}
			a, got := s.knots[k], s.knots[k][1]
			if a[0] != float64(smp.t) {
				b := s.knots[k+1]
				got = a[1] + (b[1]-a[1])*(float64(smp.t)-a[0])/(b[0]-a[0])
			}
			// The recorder may flip a quaternion's sign to keep it
			// continuous, so a component matches either sign.
			want := smp.values[i]
			d := math.Abs(got - want)
			if i >= 3 {
				d = min(d, math.Abs(got+want))
			}
			if math.IsNaN(got) || d > bound*(1+1e-9) {
				t.Fatalf("%s %s at %d: read %v, the probe saw %v", s.frame, s.component, smp.t, got, want)
			}
		}
	}
	span := float64(committed-first) / 1000
	for frame, n := range frameBytes {
		t.Logf("recorded %s: %d samples, %d chunk bytes, %.1f B/s", frame, len(seen[frame]), n, float64(n)/span)
	}
	t.Logf("recorded %.0f s: %d series, %d knots, %d segment bytes, %.1f B/s", span, len(recorded), knots, total, float64(total)/span)
}

// segmentStream is a WatchSegments stream that hands each response to out
// until ctx ends.
type segmentStream struct {
	srpc.Stream
	ctx context.Context
	out chan<- *s4wave_timeseries.WatchSegmentsResponse
}

// Context returns the watch's context.
func (s *segmentStream) Context() context.Context {
	return s.ctx
}

// Send hands one response to the test.
func (s *segmentStream) Send(resp *s4wave_timeseries.WatchSegmentsResponse) error {
	select {
	case s.out <- resp:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// SendAndClose hands one response to the test.
func (s *segmentStream) SendAndClose(resp *s4wave_timeseries.WatchSegmentsResponse) error {
	return s.Send(resp)
}

// TestReconcilersPerSpace runs one Device's Reconcilers in 2 and in 20 Spaces
// on one bus, each Space placing the same Flowgraph node on the Device. Every
// Space must run its node, and a placement change in one Space must open
// transactions in that Space's World alone, as many at both sizes.
func TestReconcilersPerSpace(t *testing.T) {
	small := reconcileChangeInOneSpace(t, 2)
	large := reconcileChangeInOneSpace(t, 20)
	t.Logf("a change in one Space opened %d transactions there with 2 Spaces, %d with 20", small, large)
	if large > 2*small {
		t.Fatalf("a change in one of 20 Spaces opened %d transactions there, %d in one of 2", large, small)
	}
}

// countingEngine counts the transactions a Reconciler opens on a World and
// shows when the Reconciler watches for the next revision.
type countingEngine struct {
	// Engine is the counted World.
	world.Engine
	// txs counts the transactions opened since the last reset.
	txs atomic.Int32

	// bcast guards watching and wakes waitIdle after each change.
	bcast broadcast.Broadcast
	// watching is one more than the seqno the reconcile loop's running
	// WatchChanges watches after, or zero while none runs.
	watching uint64
	// delivered lists the seqnos the change feed passed to the Reconciler.
	delivered []uint64
}

// NewTransaction counts and opens a transaction.
func (e *countingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	e.txs.Add(1)
	return e.Engine.NewTransaction(ctx, write)
}

// WatchChanges watches the World's change feed, showing the reconcile loop's
// watch to waitIdle. The Reconciler also watches for deleted Devices. That
// watch can start last from an older seqno, and a change of the Device object
// alone does not concern it.
func (e *countingEngine) WatchChanges(ctx context.Context, afterSeqno uint64, touches world.ChangeFilter, cb func(uint64, *world.ChangeSet) error) error {
	// Show the reconcile loop's watch until it returns.
	if touches.Accepts(&world.ChangeSet{Keys: []string{testSelfKey}}) {
		e.setWatching(afterSeqno + 1)
		defer e.setWatching(0)
	}

	// Record each change the filter lets through to the Reconciler.
	return e.Engine.WatchChanges(ctx, afterSeqno, touches, func(seqno uint64, changes *world.ChangeSet) error {
		e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			e.delivered = append(e.delivered, seqno)
		})
		return cb(seqno, changes)
	})
}

// deliveredIn returns the delivered seqnos within [from, to].
func (e *countingEngine) deliveredIn(from, to uint64) []uint64 {
	var out []uint64
	e.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, seqno := range e.delivered {
			if seqno >= from && seqno <= to {
				out = append(out, seqno)
			}
		}
	})
	return out
}

// setWatching records the watch and wakes waitIdle.
func (e *countingEngine) setWatching(value uint64) {
	e.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		e.watching = value
		broadcast()
	})
}

// waitIdle waits until the Reconciler watches for a revision after the
// current one, which it does only after a pass that wrote nothing.
func (e *countingEngine) waitIdle(t *testing.T, ctx context.Context) {
	t.Helper()
	for {
		var watching uint64
		var waitCh <-chan struct{}
		e.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			watching, waitCh = e.watching, getWaitCh()
		})
		seqno, err := e.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if watching > seqno {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("reconciler never went idle: %v", ctx.Err())
		case <-waitCh:
		}
	}
}

// reconcileChangeInOneSpace runs one Device's Reconcilers in n Spaces, waits
// for each to run its TCP Port, removes the placement in the first Space and
// returns the transactions the first Space's World opened until its Device
// dropped the node. It fails the test if any other Space's World opened one,
// or if unrelated commits in the first Space reached its Reconciler.
func reconcileChangeInOneSpace(t *testing.T, n int) int32 {
	// Bound the run, since a missed change would wait forever.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Allow the TCP Port.
	stateRoot := t.TempDir()
	if err := device_policy.WriteFile(stateRoot, &device_policy.DevicePolicy{NodeTypeId: []string{s4wave_flowgraph.TCPPortNodeTypeID}}); err != nil {
		t.Fatal(err)
	}
	policy, err := device_policy.NewPolicyStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}

	// Seed n Worlds, each holding this Device, another Device, and a
	// Flowgraph that connects the same TCP Port node on this Device to a Local
	// Port on the other, so this Device runs the forwarding end.
	selfKey, selfPeer := newSessionPeer(t)
	otherPeer := newPeerID(t)
	engines := make([]*countingEngine, n)
	var b bus.Bus
	for i := range engines {
		tb := world_testbed.MustDefault(t, ctx)
		if b == nil {
			b = tb.Bus
		}
		engines[i] = &countingEngine{Engine: tb.Engine}
		commit(t, ctx, tb.Engine, func(tx world.Tx) error {
			for key, peerID := range map[string]string{testSelfKey: selfPeer, testOtherKey: otherPeer} {
				obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
					cursor.SetBlock(&s4wave_device.Device{PeerId: peerID, Label: key}, true)
					return nil
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if err := world_types.SetObjectType(ctx, tx, key, s4wave_device.DeviceTypeID); err != nil {
					return err
				}
			}
			if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: testFlowgraphKey, Name: "main"}, ""); err != nil {
				return err
			}
			_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
				SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"tcp-self":    portNode(s4wave_flowgraph.TCPPortNodeTypeID, "127.0.0.1:8080", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
					"local-other": portNode(s4wave_flowgraph.LocalPortNodeTypeID, "127.0.0.1:0", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
				},
				SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
					"out": {OutputNode: "tcp-self", OutputPort: "stream", InputNode: "local-other", InputPort: "stream"},
				},
				SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
					"tcp-self":    {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testSelfKey)}},
					"local-other": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{devicePlacement(testOtherKey)}},
				},
			})
			return err
		})
	}

	// Serve the node types and this Device's Session on the shared bus.
	releaseTypes, err := b.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseTypes()
	st, err := transport.NewSessionTransport(le, b, selfKey, "", "", transport.WithInprocNetwork(inproc.NewNetwork()))
	if err != nil {
		t.Fatal(err)
	}
	sessionCtx, stopSession := context.WithCancel(ctx)
	defer stopSession()
	go func() { _ = st.Execute(sessionCtx) }()
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Run one Reconciler per Space, sharing the bus, policy and declaration.
	forgeWorker := NewForgeWorkerWatch()
	runCtx, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	defer func() {
		stop()
		running.Wait()
	}()
	for i, engine := range engines {
		spaceID := "space-" + strconv.Itoa(i)
		r := NewReconciler(le, b, engine, "engine/"+spaceID, spaceID, policy, forgeWorker, testSelfKey, selfPeer, func() func() { return func() {} })
		running.Go(func() {
			if err := r.Run(runCtx); err != nil {
				t.Errorf("reconciler of %s: %v", spaceID, err)
			}
		})
	}

	// Require every Space to run its node.
	for _, engine := range engines {
		waitCapabilities(t, ctx, engine.Engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
			return capabilityState(capabilities, "tcp-self") == s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE
		})
	}

	// Remove the placement in the first Space once every Reconciler is idle,
	// and count the transactions each World opens until its Device drops the
	// node and every Reconciler is idle again.
	for _, engine := range engines {
		engine.waitIdle(t, ctx)
		engine.txs.Store(0)
	}

	// Commit objects the Reconciler never reads in the first Space; none may
	// reach its change watch or open a transaction there.
	unrelatedFrom, err := engines[0].GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		commit(t, ctx, engines[0].Engine, func(tx world.Tx) error {
			obj, err := tx.CreateObject(ctx, "unrelated/"+strconv.Itoa(i), nil)
			world.ReleaseObjectState(obj)
			return err
		})
	}
	unrelatedTo, err := engines[0].GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Remove the placement, which the Reconciler must still see promptly.
	commit(t, ctx, engines[0].Engine, func(tx world.Tx) error {
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, testFlowgraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{RemovePlacementNodeIds: []string{"tcp-self"}})
		return err
	})
	waitCapabilities(t, ctx, engines[0].Engine, func(capabilities map[string]*s4wave_device.DeviceCapability) bool {
		return len(capabilities) == 0
	})
	for _, engine := range engines {
		engine.waitIdle(t, ctx)
	}
	for i, engine := range engines[1:] {
		if txs := engine.txs.Load(); txs != 0 {
			t.Fatalf("a change in Space 0 of %d opened %d transactions in Space %d", n, txs, i+1)
		}
	}
	if seqnos := engines[0].deliveredIn(unrelatedFrom+1, unrelatedTo); len(seqnos) != 0 {
		t.Fatalf("unrelated commits %d..%d reached the Reconciler: %v", unrelatedFrom+1, unrelatedTo, seqnos)
	}
	return engines[0].txs.Load()
}

// checkCameraSubscription checks account admission and plays two live JPEGs
// through the viewer's Camera resource, which registers its subscription in
// the viewer Session's frame registry. It leaves the admitted frame track
// playing to test policy revocation.
func checkCameraSubscription(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	devicePeer peer.ID,
	viewer *transport.SessionTransport,
	viewerBus bus.Bus,
	outsider *transport.SessionTransport,
	controlProtocol protocol.ID,
	capabilityID string,
) s4wave_camera.SRPCCameraResourceService_WatchFramesClient {
	// Open the frame track through the Camera resource of the viewer's Session.
	t.Helper()
	resource := s4wave_camera.NewCameraResource(viewerBus, ws, viewer.GetPeerID(), "", &s4wave_camera.Camera{
		Name: "camera", DeviceObjectKey: testSelfKey, CapabilityId: capabilityID,
	})
	client := s4wave_camera.NewSRPCCameraResourceServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(resource.GetMux()))),
	)
	frames, err := client.WatchFrames(ctx, &s4wave_camera.WatchFramesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = frames.Close() })
	if opened, err := frames.Recv(); err != nil || opened.GetOpened() == nil {
		t.Fatalf("camera frame track opened with %v, error %v", opened, err)
	}

	// Read two complete keyframes and check the counter assigned to each group.
	var sequence uint64
	var captured time.Time
	for range 2 {
		// Wait for the newest picture from the camera's shared track.
		resp, err := frames.Recv()
		if err != nil {
			t.Fatal(err)
		}
		packet := resp.GetFrame()
		format, frame := packet.GetFormat(), packet.GetFrame()
		if format == nil || frame == nil {
			t.Fatalf("camera frame track sent %v, want a picture", resp)
		}

		// Check that the Device sent the format and a complete JPEG together,
		// in groups with rising sequence and capture time.
		checkCameraPicture(t, format, frame)
		if packet.GetGroupSequence() <= sequence {
			t.Fatalf("camera group %d after sequence %d", packet.GetGroupSequence(), sequence)
		}
		if at := frame.GetCapturedAt().AsTime(); !at.After(captured) {
			t.Fatalf("camera frame capture time %v did not advance after %v", at, captured)
		}
		sequence, captured = packet.GetGroupSequence(), frame.GetCapturedAt().AsTime()
	}

	// A linked peer from another account gets EOF instead of a subscription.
	refused := openFrameControl(t, ctx, devicePeer, outsider, controlProtocol).GetStream()
	// Refusal can close the stream before the request reaches the Device.
	_ = track.WriteSubscription(refused, &track.Subscription{SubscriptionId: "camera-outsider"})
	checkFrameControlClosed(t, refused)
	return frames
}

// checkFrameTrackEnded drains in-flight pictures until the Device ends playback.
func checkFrameTrackEnded(t *testing.T, recv func() (*frametrack.FrameEvent, error)) {
	t.Helper()
	for {
		// Closing the control stream ends the RPC after pictures in flight.
		event, err := recv()
		if err == nil && event.GetFrame() != nil {
			continue
		}
		if !errors.Is(err, io.EOF) {
			t.Fatalf("stopped track sent %v, error %v, want EOF", event, err)
		}
		return
	}
}

// checkFrameControlClosed requires EOF on a refused or stopped control stream.
func checkFrameControlClosed(t *testing.T, control stream.Stream) {
	t.Helper()
	var extra [1]byte
	if n, err := control.Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("frame control stream read %d bytes, error %v, want EOF", n, err)
	}
}

// openFrameControl holds the peer link and opens the named control protocol.
func openFrameControl(
	t *testing.T,
	ctx context.Context,
	devicePeer peer.ID,
	viewer *transport.SessionTransport,
	controlProtocol protocol.ID,
) link.MountedStream {
	// Keep the real mounted stream and link until test cleanup.
	t.Helper()
	ms, release, err := link.OpenStreamWithPeerEx(
		ctx, viewer.GetChildBus(), controlProtocol, viewer.GetPeerID(), devicePeer, 0, stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	control := ms.GetStream()
	t.Cleanup(func() { _ = control.Close() })

	// Bound pending I/O by the test context's deadline.
	deadline, _ := ctx.Deadline()
	if err := control.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	return ms
}

// checkCameraPicture checks a JPEG picture against its group's format.
func checkCameraPicture(t *testing.T, format *frametrack.PictureFormat, frame *track.Frame) {
	// Check the wire metadata against the dimensions inside the JPEG.
	t.Helper()
	if format.GetCodec() != frametrack.Codec_CODEC_JPEG || format.GetWidth() != 640 || format.GetHeight() != 360 {
		t.Fatalf("camera group format = %v", format)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(frame.GetData()))
	if err != nil {
		t.Fatal(err)
	}
	if bounds := decoded.Bounds(); bounds.Dx() != 640 || bounds.Dy() != 360 {
		t.Fatalf("camera JPEG dimensions = %v", bounds.Size())
	}
}

// newSessionPeer returns the private key and ID of a new peer.
func newSessionPeer(t *testing.T) (crypto.PrivKey, string) {
	t.Helper()
	p, key, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	return key, p.GetPeerID().String()
}

// newPeerID returns the ID of a new peer.
func newPeerID(t *testing.T) string {
	t.Helper()
	_, id := newSessionPeer(t)
	return id
}

// seedFlowgraph creates a ready Device for each key and peer ID in devices,
// and the empty fixture Flowgraph.
func seedFlowgraph(t *testing.T, ctx context.Context, engine world.Engine, devices map[string]string) {
	t.Helper()
	commit(t, ctx, engine, func(tx world.Tx) error {
		for key, peerID := range devices {
			obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
				cursor.SetBlock(&s4wave_device.Device{
					PeerId: peerID, Label: key,
					SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
				}, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if err := world_types.SetObjectType(ctx, tx, key, s4wave_device.DeviceTypeID); err != nil {
				return err
			}
		}
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: testFlowgraphKey, Name: "main"}, "")
		return err
	})
}

// commit applies fn in one committed write transaction.
func commit(t *testing.T, ctx context.Context, engine world.Engine, fn func(tx world.Tx) error) {
	// Report failures at the caller.
	t.Helper()

	// Run fn in a write transaction and commit it.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := fn(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// portNode returns a TCP Port or Local Port node with one stream port.
func portNode(typeID, address string, direction s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:     typeID,
		Parameters: map[string]string{"address": address},
		Ports:      []*s4wave_flowgraph.FlowgraphPort{{Name: "stream", Direction: direction, TypeId: "stream"}},
	}
}

// checkoutRootNode returns a Checkout Root node.
func checkoutRootNode(name, path, access string) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.CheckoutRootNodeTypeID,
		Parameters: map[string]string{"name": name, "path": path, "access": access},
	}
}

// forgeWorkerNode returns a Forge Worker node for the Worker at workerKey.
func forgeWorkerNode(workerKey string) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId: s4wave_flowgraph.ForgeWorkerNodeTypeID,
		Parameters: map[string]string{
			"worker":       workerKey,
			"milli_cpu":    "2000",
			"memory_bytes": "4294967296",
			"backends":     "docker,fuse",
		},
	}
}

// forgeWorkerDeclaration returns the declaration forgeWorkerNode makes.
func forgeWorkerDeclaration(workerKey string) *s4wave_device.ForgeWorkerDeclaration {
	return &s4wave_device.ForgeWorkerDeclaration{
		WorkerObjectKey: workerKey,
		MilliCpu:        2000,
		MemoryBytes:     4294967296,
		Backends:        []string{"docker", "fuse"},
	}
}

// createWorkers creates a Worker at each key of workerPubs that acts as the
// peer of its public key, and assigns the Worker to the Cluster at clusterKey.
// createWorkers creates the Cluster first. An empty clusterKey leaves the
// Workers outside every Cluster.
func createWorkers(t *testing.T, ctx context.Context, engine world.Engine, clusterKey string, workerPubs map[string]crypto.PubKey) {
	// Report failures at the caller.
	t.Helper()

	// Sign the operations as a new peer.
	p, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	sender := p.GetPeerID()

	// Create the Cluster and each Worker in one transaction.
	commit(t, ctx, engine, func(tx world.Tx) error {
		if clusterKey != "" {
			if _, _, err := tx.ApplyWorldOp(ctx, forge_cluster.NewClusterCreateOp(clusterKey, "cluster", sender), sender); err != nil {
				return err
			}
		}
		for workerKey, workerPub := range workerPubs {
			keypair, err := identity.NewKeypair(workerPub, "", nil)
			if err != nil {
				return err
			}
			if _, _, err := tx.ApplyWorldOp(ctx, forge_worker.NewWorkerCreateOp(workerKey, "worker", []*identity.Keypair{keypair}), sender); err != nil {
				return err
			}
			if clusterKey == "" {
				continue
			}
			if _, _, err := tx.ApplyWorldOp(ctx, forge_cluster.NewClusterAssignWorkerOp(clusterKey, workerKey), sender); err != nil {
				return err
			}
		}
		return nil
	})
}

// expectDeclaration waits until the watch declares want in World engineID, or
// no Worker when want is nil, and fails the test if ctx ends first.
func expectDeclaration(t *testing.T, ctx context.Context, watch *ForgeWorkerWatch, engineID string, want *s4wave_device.ForgeWorkerDeclaration) {
	t.Helper()
	var last uint64
	for {
		value, err := watch.WaitForgeWorker(ctx, engineID, last)
		if err != nil {
			t.Fatalf("watch never declared %v: %v", want, err)
		}
		last = value.GetRevision()
		got := &s4wave_device.ForgeWorkerDeclaration{}
		if err := got.UnmarshalVT(value.GetDeclaration()); err != nil {
			t.Fatal(err)
		}
		if got.EqualVT(want) || (want == nil && len(value.GetDeclaration()) == 0) {
			return
		}
	}
}

// devicePlacement returns a placement on the Device at key.
func devicePlacement(key string) *s4wave_flowgraph.FlowgraphPlacement {
	return &s4wave_flowgraph.FlowgraphPlacement{
		Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
		ObjectKey: key,
	}
}

// capabilityID returns the ID of the capability that shows a node of the test
// Flowgraph.
func capabilityID(nodeID string) string {
	return s4wave_device.DeviceCapabilityKindFlowgraphNode + "/" + testFlowgraphKey + "/" + nodeID
}

// capabilityState returns the state of the node's capability, or UNKNOWN while
// the Device holds none.
func capabilityState(capabilities map[string]*s4wave_device.DeviceCapability, nodeID string) s4wave_device.DeviceCapabilityState {
	return capabilities[capabilityID(nodeID)].GetState()
}

// waitCapabilities waits until the node capabilities of this daemon's Device
// satisfy ready, then returns them by ID. It reads the Device after every World
// change.
func waitCapabilities(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	ready func(map[string]*s4wave_device.DeviceCapability) bool,
) map[string]*s4wave_device.DeviceCapability {
	t.Helper()
	seqno, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for {
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		obj, _, err := tx.GetObject(ctx, testSelfKey)
		if err != nil {
			t.Fatal(err)
		}
		device, err := readDevice(ctx, obj)
		world.ReleaseObjectState(obj)
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}

		capabilities := make(map[string]*s4wave_device.DeviceCapability)
		for _, capability := range device.GetCapabilities() {
			if s4wave_flowgraph.IsNodeCapabilityID(capability.GetId()) {
				capabilities[capability.GetId()] = capability
			}
		}
		if ready(capabilities) {
			return capabilities
		}
		if seqno, err = engine.WaitSeqno(ctx, seqno+1); err != nil {
			t.Fatalf("device capabilities never satisfied the check, last read %v: %v", capabilities, err)
		}
	}
}

// trackProbeNodeTypeID is the test node type that subscribes to a connected
// picture track.
const trackProbeNodeTypeID = "test/track-probe"

// trackProbe is a node type whose frames input compiles to one subscription
// per connection.
type trackProbe struct{}

// GetDisplayName returns the name shown for the node type.
func (trackProbe) GetDisplayName() string { return "Track probe" }

// GetPorts returns the probe's picture track input.
func (trackProbe) GetPorts() []*s4wave_flowgraph.FlowgraphPort {
	return trackNode(trackProbeNodeTypeID, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT).GetPorts()
}

// GetConfigIDs returns the probe controller's config ID.
func (trackProbe) GetConfigIDs() []string { return []string{trackProbeNodeTypeID} }

// Compile subscribes the probe's Device to each connected track.
func (trackProbe) Compile(_ context.Context, node *s4wave_flowgraph.PlacedFlowgraphNode) (map[string]config.Config, error) {
	inputs, err := s4wave_flowgraph.TrackInputs(node, "frames")
	if err != nil {
		return nil, err
	}
	entries := make(map[string]config.Config, len(inputs))
	for _, in := range inputs {
		entries[in.ConnectionID] = &trackProbeConfig{Config: &stream_listening.Config{
			LocalPeerId: node.DevicePeerID, RemotePeerId: in.RemotePeerID, ProtocolId: string(in.ProtocolID),
		}}
	}
	return entries, nil
}

// trackProbeConfig names the subscribing peer, the serving peer and the
// track's protocol. It reuses the fields of a listening config.
type trackProbeConfig struct {
	*stream_listening.Config
}

// GetConfigID returns the probe controller's config ID.
func (c *trackProbeConfig) GetConfigID() string { return trackProbeNodeTypeID }

// Validate accepts any probe config.
func (c *trackProbeConfig) Validate() error { return nil }

// EqualsConfig reports whether other subscribes to the same track.
func (c *trackProbeConfig) EqualsConfig(other config.Config) bool {
	o, ok := other.(*trackProbeConfig)
	return ok && c.EqualVT(o.Config)
}

// trackProbeFactory runs a probe subscription on a Device Session's bus. Each
// subscription sends its packets to packets and, once admitted, its result to
// ended.
type trackProbeFactory struct {
	b       bus.Bus
	packets chan<- *track.Packet
	ended   chan<- error
}

// GetConfigID returns the probe controller's config ID.
func (f *trackProbeFactory) GetConfigID() string { return trackProbeNodeTypeID }

// GetControllerID returns the probe controller ID.
func (f *trackProbeFactory) GetControllerID() string { return trackProbeNodeTypeID }

// ConstructConfig constructs an empty probe config.
func (f *trackProbeFactory) ConstructConfig() config.Config {
	return &trackProbeConfig{Config: &stream_listening.Config{}}
}

// Construct builds the controller that holds one subscription while it runs.
func (f *trackProbeFactory) Construct(_ context.Context, conf config.Config, _ controller.ConstructOpts) (controller.Controller, error) {
	c := conf.(*trackProbeConfig)
	local, err := peer.IDB58Decode(c.GetLocalPeerId())
	if err != nil {
		return nil, err
	}
	remote, err := peer.IDB58Decode(c.GetRemotePeerId())
	if err != nil {
		return nil, err
	}
	info := controller.NewInfo(trackProbeNodeTypeID, f.GetVersion(), "track probe")
	return callback.NewCallbackController(info, func(ctx context.Context) error {
		var opened bool
		err := track_client.Subscribe(ctx, f.b, local, remote, protocol.ID(c.GetProtocolId()), 4,
			func(stream.Stream) error {
				opened = true
				return nil
			},
			func(packet *track.Packet) error {
				select {
				case f.packets <- packet:
					return nil
				case <-ctx.Done():
					return context.Cause(ctx)
				}
			})
		if opened {
			f.ended <- err
		}
		return err
	}, nil, nil), nil
}

// GetVersion returns the probe controller version.
func (f *trackProbeFactory) GetVersion() controller.Version {
	return controller.MustParseVersion("0.0.1")
}

// trackNode returns a node with one picture track port named frames.
func trackNode(typeID string, direction s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId: typeID,
		Ports:  []*s4wave_flowgraph.FlowgraphPort{{Name: "frames", Direction: direction, TypeId: s4wave_flowgraph.PictureTrackPortTypeID}},
	}
}

// runDeviceSession runs a Device's Session transport on b until test cleanup.
// It admits only the peer with ID admit and builds the given child factories.
func runDeviceSession(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	key crypto.PrivKey,
	network *inproc.Network,
	admit string,
	factories ...transport.ChildFactoryFunc,
) *transport.SessionTransport {
	t.Helper()
	st, err := transport.NewSessionTransport(le, b, key, "", "",
		transport.WithChildFactories(factories...),
		transport.WithInprocNetwork(network),
		transport.WithPeerAuthorizer(func(_ context.Context, id peer.ID) error {
			if id.String() != admit {
				return errors.New("fixture peer belongs to another account")
			}
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = st.Execute(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}
