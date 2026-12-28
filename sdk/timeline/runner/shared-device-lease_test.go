package s4wave_timeline_runner

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	"gotest.tools/v3/assert"
)

// TestSharedDeviceTwoScenesControllerDrop verifies that two
// Scenes watching one shared Device via the standing RunService control lease both name the
// exact same holder while connected, then both immediately show the lease lost
// (naming the lost holder and marking outputs unknown) when the controller's
// connection drops.
func TestSharedDeviceTwoScenesControllerDrop(t *testing.T) {
	// Define two Scenes that both display the same shared Device via graph layers.
	const sharedDeviceKey = "device/arm-1"
	sceneA := &s4wave_scene.Scene{
		Name:      "Stage View",
		RootFrame: "scene/stage/root",
		Layers: []*s4wave_scene.SceneLayer{
			{
				Id: "devices",
				Body: &s4wave_scene.SceneLayer_Graph{
					Graph: &s4wave_scene.GraphLayer{
						Sources: []*s4wave_scene.GraphSource{
							{Source: &s4wave_scene.GraphSource_TypeId{TypeId: "spacewave/device"}},
						},
					},
				},
			},
		},
	}
	sceneB := &s4wave_scene.Scene{
		Name:      "Control Room View",
		RootFrame: "scene/control-room/root",
		Layers: []*s4wave_scene.SceneLayer{
			{
				Id: "devices",
				Body: &s4wave_scene.SceneLayer_Graph{
					Graph: &s4wave_scene.GraphLayer{
						Sources: []*s4wave_scene.GraphSource{
							{Source: &s4wave_scene.GraphSource_TypeId{TypeId: "spacewave/device"}},
						},
					},
				},
			},
		},
	}
	assert.NilError(t, sceneA.Validate())
	assert.NilError(t, sceneB.Validate())

	// Start one standing RunService owning the shared Device's control lease
	// with a call-counting fake output and checkpoint store so dropping the
	// controller connection proves safety stops and disarmed checkpoints run.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	droneOut := newFakeOutput()
	cpStore := NewMemoryCheckpointStore()
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithDeviceKey(sharedDeviceKey),
		WithOutput("track/drone-a", droneOut),
		WithCheckpointStore(cpStore),
	)

	// Wire three independent SRPC clients: Scene A, Scene B, and the controller.
	sceneAClient := serveRunServiceClient(t, svc)
	sceneBClient := serveRunServiceClient(t, svc)
	controllerClient := serveRunServiceClient(t, svc)

	obsA, err := NewSceneDeviceLeaseObserver("scene/stage", sharedDeviceKey, sceneAClient)
	assert.NilError(t, err)
	obsB, err := NewSceneDeviceLeaseObserver("scene/control-room", sharedDeviceKey, sceneBClient)
	assert.NilError(t, err)

	watchCtx, cancelWatch := context.WithCancel(t.Context())
	defer cancelWatch()
	go func() { _ = obsA.Watch(watchCtx) }()
	go func() { _ = obsB.Watch(watchCtx) }()

	// Wait for both Scenes to observe the initial AVAILABLE lease on device/arm-1.
	isAvailable := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE
	}
	initA, err := obsA.WaitSnapshot(t.Context(), isAvailable)
	assert.NilError(t, err)
	initB, err := obsB.WaitSnapshot(t.Context(), isAvailable)
	assert.NilError(t, err)
	assert.Equal(t, initA.GetLease().GetDeviceKey(), sharedDeviceKey)
	assert.Equal(t, initB.GetLease().GetDeviceKey(), sharedDeviceKey)

	// Controller Ana opens a connection-bound control lease, arms, and runs.
	ctrlCtx, dropControllerConn := context.WithCancel(t.Context())
	holdStream, err := controllerClient.HoldControl(ctrlCtx, &HoldControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	grantMsg, err := holdStream.Recv()
	assert.NilError(t, err)
	assert.Assert(t, grantMsg.GetGranted())
	leaseID := grantMsg.GetSnapshot().GetLease().GetLeaseId()
	assert.Assert(t, leaseID != "")

	armResp, err := controllerClient.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())
	playResp, err := controllerClient.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	assert.Assert(t, playResp.GetAccepted())

	// Both Scenes must observe the exact same active holder and running state.
	isHeldRunning := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
			s.GetState() == TimelineRunState_TIMELINE_RUN_STATE_RUNNING
	}
	heldA, err := obsA.WaitSnapshot(t.Context(), isHeldRunning)
	assert.NilError(t, err)
	heldB, err := obsB.WaitSnapshot(t.Context(), isHeldRunning)
	assert.NilError(t, err)

	assert.Equal(t, heldA.GetLease().GetHolderId(), "op/ana")
	assert.Equal(t, heldA.GetLease().GetHolderName(), "Ana")
	assert.Equal(t, heldA.GetLease().GetLeaseId(), leaseID)
	assert.Equal(t, heldA.GetLease().GetDeviceKey(), sharedDeviceKey)
	assert.Equal(t, heldB.GetLease().GetHolderId(), heldA.GetLease().GetHolderId())
	assert.Equal(t, heldB.GetLease().GetHolderName(), heldA.GetLease().GetHolderName())
	assert.Equal(t, heldB.GetLease().GetLeaseId(), heldA.GetLease().GetLeaseId())
	assert.Equal(t, heldB.GetLease().GetDeviceKey(), sharedDeviceKey)

	// A second controller from Scene B is refused and told Ana holds the Device.
	refusedStream, err := sceneBClient.HoldControl(t.Context(), &HoldControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	refusedMsg, err := refusedStream.Recv()
	assert.NilError(t, err)
	assert.Assert(t, !refusedMsg.GetGranted())
	assert.Equal(t, refusedMsg.GetRefusedReason(), "control is held by Ana")

	// Drop the controller's connection abruptly without releasing control.
	dropControllerConn()

	// Both Scenes must immediately show the lease LOST, name the lost holder,
	// halt actuators, and mark outputs unknown.
	isLost := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST
	}
	lostA, err := obsA.WaitSnapshot(t.Context(), isLost)
	assert.NilError(t, err)
	lostB, err := obsB.WaitSnapshot(t.Context(), isLost)
	assert.NilError(t, err)

	for _, snap := range []*RunSnapshot{lostA, lostB} {
		lease := snap.GetLease()
		assert.Equal(t, lease.GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST)
		assert.Equal(t, lease.GetHolderId(), "")
		assert.Equal(t, lease.GetHolderName(), "")
		assert.Equal(t, lease.GetLastHolderId(), "op/ana")
		assert.Equal(t, lease.GetLastHolderName(), "Ana")
		assert.Equal(t, lease.GetDeviceKey(), sharedDeviceKey)
		assert.Equal(t, lease.GetLostReason(), "controller connection dropped")
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
		assert.Assert(t, !snap.GetActuatorsMoving())
		assert.Assert(t, !snap.GetOutputsKnown())
		for _, out := range snap.GetOutputs() {
			assert.Equal(t, out.GetStatus(), OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN)
		}
	}
	assert.Equal(t, len(droneOut.StopCommands()), 1)
	cp, cpErr := cpStore.LoadCheckpoint(t.Context())
	assert.NilError(t, cpErr)
	assert.Equal(t, cp.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, len(cp.GetArmedOutputIds()) == 0)

	// After outputs confirm safe, a new controller can take over and both Scenes see Ben.
	for _, out := range lostA.GetOutputs() {
		_, err = sceneBClient.ReportOutput(t.Context(), &ReportOutputRequest{
			OutputId: out.GetOutputId(),
			Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED,
			Detail:   "Safe stop confirmed",
		})
		assert.NilError(t, err)
	}
	benCtx, cancelBen := context.WithCancel(t.Context())
	defer cancelBen()
	benStream, err := sceneBClient.HoldControl(benCtx, &HoldControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	benGrant, err := benStream.Recv()
	assert.NilError(t, err)
	assert.Assert(t, benGrant.GetGranted())

	isHeldByBen := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
			s.GetLease().GetHolderId() == "op/ben"
	}
	benA, err := obsA.WaitSnapshot(t.Context(), isHeldByBen)
	assert.NilError(t, err)
	benB, err := obsB.WaitSnapshot(t.Context(), isHeldByBen)
	assert.NilError(t, err)
	assert.Equal(t, benA.GetLease().GetHolderName(), "Ben")
	assert.Equal(t, benB.GetLease().GetHolderName(), "Ben")
	assert.Equal(t, benA.GetLease().GetLeaseId(), benB.GetLease().GetLeaseId())
	assert.Assert(t, benA.GetOutputsKnown())
}

// TestSharedDeviceTwoScenesVoluntaryReleaseAndExpiry verifies that voluntary
// ReleaseControl before closing HoldControl returns the lease to AVAILABLE
// (not LOST), while unary AcquireControl transitions to LOST across both
// Scenes once the controller stops renewing and TTL expires.
func TestSharedDeviceTwoScenesVoluntaryReleaseAndExpiry(t *testing.T) {
	// Start the standing service and connect two Scene observers.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(5*time.Second),
		WithDeviceKey("device/gantry-2"),
	)
	mux := srpc.NewMux()
	assert.NilError(t, SRPCRegisterTimelineRunService(mux, svc))
	newClient := func() SRPCTimelineRunServiceClient {
		return NewSRPCTimelineRunServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	}

	obsA, err := NewSceneDeviceLeaseObserver("scene/floor", "device/gantry-2", newClient())
	assert.NilError(t, err)
	obsB, err := NewSceneDeviceLeaseObserver("scene/booth", "device/gantry-2", newClient())
	assert.NilError(t, err)
	watchCtx, cancelWatch := context.WithCancel(t.Context())
	defer cancelWatch()
	go func() { _ = obsA.Watch(watchCtx) }()
	go func() { _ = obsB.Watch(watchCtx) }()

	// Acquire via HoldControl, release voluntarily, then close the stream: must stay AVAILABLE.
	ctrlClient := newClient()
	holdCtx, cancelHold := context.WithCancel(t.Context())
	holdStream, err := ctrlClient.HoldControl(holdCtx, &HoldControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	grant, err := holdStream.Recv()
	assert.NilError(t, err)
	assert.Assert(t, grant.GetGranted())

	rel, err := ctrlClient.ReleaseControl(t.Context(), &ReleaseControlRequest{
		HolderId: "op/ana",
		LeaseId:  grant.GetSnapshot().GetLease().GetLeaseId(),
	})
	assert.NilError(t, err)
	assert.Assert(t, rel.GetReleased())
	cancelHold()

	isAvailable := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE &&
			s.GetRevision() >= rel.GetSnapshot().GetRevision()
	}
	availA, err := obsA.WaitSnapshot(t.Context(), isAvailable)
	assert.NilError(t, err)
	availB, err := obsB.WaitSnapshot(t.Context(), isAvailable)
	assert.NilError(t, err)
	assert.Equal(t, availA.GetLease().GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE)
	assert.Equal(t, availB.GetLease().GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE)

	// Acquire via unary AcquireControl, then let the controller stop renewing past TTL.
	acq, err := ctrlClient.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	assert.Assert(t, acq.GetGranted())

	isHeldBen := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
			s.GetLease().GetHolderId() == "op/ben"
	}
	_, err = obsA.WaitSnapshot(t.Context(), isHeldBen)
	assert.NilError(t, err)
	_, err = obsB.WaitSnapshot(t.Context(), isHeldBen)
	assert.NilError(t, err)

	clk.Advance(6 * time.Second)
	assert.Assert(t, svc.CheckDeadlines())

	isExpired := func(s *RunSnapshot) bool {
		return s.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST
	}
	lostA, err := obsA.WaitSnapshot(t.Context(), isExpired)
	assert.NilError(t, err)
	lostB, err := obsB.WaitSnapshot(t.Context(), isExpired)
	assert.NilError(t, err)
	assert.Equal(t, lostA.GetLease().GetLastHolderName(), "Ben")
	assert.Equal(t, lostB.GetLease().GetLastHolderName(), "Ben")
	assert.Equal(t, lostA.GetLease().GetLostReason(), "control lease expired")
	assert.Equal(t, lostB.GetLease().GetLostReason(), "control lease expired")
}
