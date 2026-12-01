//go:build !skip_e2e && !js

package wasm

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// Keys the Make a splat test gives the native Device's Forge Worker.
const (
	splatWorkerFlowgraph = "flowgraph/worker"
	splatWorkerCluster   = "clusters/splat"
	splatWorkerKey       = "workers/splat"
)

// splatPlaceholder is an empty PLY splat file. Make a splat offers itself on a
// file by its extension, and the dialog lists Devices by the file's kind, so
// the test never reads its Gaussians.
var splatPlaceholder = []byte("ply\nformat ascii 1.0\nelement vertex 0\nend_header\n")

// TestSceneMakesSplat chooses Make a splat in the browser on a Space whose
// native Device hosts a Forge Worker offering this host's graphics cards. A
// splat file lists the Device, since tiling needs only a Worker. A video
// lists it only with a card: on a host without one, the dialog says no
// Device offers a card. With a card and SPACEWAVE_SPLAT_VIDEO, the person
// picks the Device and starts the run, a Step's container runs,
// and cancelling the run through the CLI stops it and leaves the splat
// object unwritten.
//
// The run's Steps use the sdk/scene/capture images, which this host's Docker
// must hold under the tags DefaultImages lists. SPACEWAVE_SCENE_SPLAT
// overrides the fixture room splat, as in TestSceneOpensRoomSplat.
func TestSceneMakesSplat(t *testing.T) {
	// The Space holds the room splat the Scene shows, a splat file for Make a
	// splat to tile, and a video: the one SPACEWAVE_SPLAT_VIDEO names, or a
	// placeholder the dialog reads only the name of.
	video := []byte("not a video")
	videoPath := os.Getenv("SPACEWAVE_SPLAT_VIDEO")
	if videoPath != "" {
		var err error
		if video, err = os.ReadFile(videoPath); err != nil {
			t.Fatal(err)
		}
	}
	h := harness(t)
	ctx := t.Context()
	ownerSess := h.NewCleanPageSession(t)
	scenario := CreateDriveScenario(t, h, ownerSess)
	if err := ownerSess.ConnectResources(ctx); err != nil {
		t.Fatal(err)
	}
	mounted := ownerSess.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
	defer func() { mounted.Release() }()
	sender := sceneSessionPeer(t, ctx, ownerSess, scenario.sessionIndex)
	seedSceneFiles(t, ctx, mounted.eng, sender, map[string][]byte{
		"room.glb":    sceneRoomSplat(t),
		"room.ply":    splatPlaceholder,
		"capture.mp4": video,
	})
	if err := h.SettleProjectManifest("spacewave-scene"); err != nil {
		t.Fatal(err)
	}

	// The owner adds the Scenes plugin, which offers Make a splat.
	owner := &scenePage{t: t, name: "owner", page: ownerSess.Page()}
	openNewScene(owner, h, scenario.sessionIndex, scenario.spaceID)

	// A native Device joins as a writer, creates a Cluster and a Worker for
	// its own peer, and accepts the forge-worker node type.
	native := startSceneNativeDevice(t, h.cloudEndpoint)
	native.run("login", "local")
	ownerSDK, err := ownerSess.MountSessionByIdx(ctx, scenario.sessionIndex)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerSDK.Release()
	before := spaceParticipantPeers(ctx, t, ownerSDK, scenario.spaceID)
	native.join(ctx, ownerSDK, scenario.spaceID)
	devicePeer, deviceKey := joinedDevice(ctx, t, ownerSDK, mounted.eng, scenario.spaceID, before)
	native.run("forge", "create-cluster", "--name", "splat", splatWorkerCluster)
	native.run("forge", "create-worker", "--name", "splat-worker", "--peer-id", devicePeer.String(),
		"--cluster", splatWorkerCluster, splatWorkerKey)
	native.run("device", "policy", "node-type", "add", s4wave_flowgraph.ForgeWorkerNodeTypeID)

	// The owner places the Worker on the Device with every card it has, and
	// the Device starts it.
	placeSplatWorker(t, ctx, mounted.eng, sender, deviceKey)
	native.run("forge", "start-worker", splatWorkerKey)

	// A splat file runs on any Forge Worker, so the dialog lists the Device.
	files := "#/u/" + strconv.FormatUint(uint64(scenario.sessionIndex), 10) + "/so/" + scenario.spaceID + "/-/splats"
	NavigateHash(t, h, owner.page, files)
	openDriveEntryContextMenu(t, owner.page, "room.ply")
	clickDropdownMenuItem(t, owner.page, "Make a splat")
	device := owner.page.GetByRole("radio")
	owner.visible(device, "the Worker Device for a splat file", 3*time.Minute)
	if err := owner.page.Keyboard().Press("Escape"); err != nil {
		t.Fatal(err)
	}
	owner.gone(device, "the closed dialog's Device", 30*time.Second)

	// A video trains on a card. Without one here, the dialog offers no
	// Device and says what to add.
	cards, err := s4wave_device.DetectGraphicsCards(os.DirFS("/sys"))
	if err != nil {
		t.Fatal(err)
	}
	openDriveEntryContextMenu(t, owner.page, "capture.mp4")
	clickDropdownMenuItem(t, owner.page, "Make a splat")
	if len(cards) == 0 {
		owner.visible(owner.page.GetByText("No Device in this Space offers a graphics card"),
			"the no-card state", time.Minute)
		t.Skip("this host has no graphics card, so no run starts here; " +
			"forge's RX 6700 XT runs it with SPACEWAVE_SPLAT_VIDEO and the capture images")
	}
	count := "1 graphics card"
	if len(cards) != 1 {
		count = strconv.Itoa(len(cards)) + " graphics cards"
	}
	owner.visible(owner.page.GetByText(count), "the Device's card count", time.Minute)
	if videoPath == "" {
		t.Skip("set SPACEWAVE_SPLAT_VIDEO to a room video to start, follow and cancel a run")
	}

	// Start: the dialog applies the op, approves the run and opens it.
	owner.click(device)
	owner.click(owner.button("Start"))
	// The name defaults to the file's, which keys the run and the splat.
	runKey := "flowgraph-run/capture"
	if err := owner.page.WaitForURL("**/-/"+runKey, playwright.PageWaitForURLOptions{Timeout: playwright.Float(60000)}); err != nil {
		owner.fail("run route: %v (at %s)", err, owner.page.URL())
	}

	// Progress: a Step's Task runs in a container on the Device.
	ws := world.NewEngineWorldState(mounted.eng, false)
	stepTask, image := waitSplatStep(t, ctx, ws, runKey, s4wave_scene_capture.DefaultImages, 5*time.Minute)

	// Cancel: the run ends, the Task completes without a result, the
	// container stops, and no splat object is written.
	native.run("flowgraph", "run", "cancel", runKey)
	waitSplatCancelled(t, ctx, ws, runKey, stepTask, image, time.Minute)
	waitSplatContainer(t, image, false, 2*time.Minute)
	splatKey := "scene/capture/splat"
	obj, found, err := ws.GetObject(ctx, splatKey)
	world.ReleaseObjectState(obj)
	if err != nil || found {
		t.Fatalf("splat object after cancel: found=%v err=%v", found, err)
	}
}

// placeSplatWorker places a forge-worker node on deviceKey, hosting
// splatWorkerKey with every card the host has and Docker as its backend.
func placeSplatWorker(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, deviceKey string) {
	t.Helper()
	applySceneOps(t, ctx, engine, sender,
		&s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: splatWorkerFlowgraph, Name: "Splat worker"})
	updateSceneFlowgraph(t, ctx, engine, splatWorkerFlowgraph, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"worker": {
			TypeId: s4wave_flowgraph.ForgeWorkerNodeTypeID,
			Parameters: map[string]string{
				"worker":       splatWorkerKey,
				"milli_cpu":    "4000",
				"memory_bytes": strconv.FormatUint(8<<30, 10),
				"backends":     "docker",
				"cards":        "all",
			},
		}},
		SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"worker": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: deviceKey,
		}}}},
	})
}

// readSplatRun reads the run at key.
func readSplatRun(t *testing.T, ctx context.Context, ws world.WorldState, key string) *s4wave_flowgraph.FlowgraphRun {
	t.Helper()
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	var run *s4wave_flowgraph.FlowgraphRun
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		var err error
		run, err = s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// waitSplatStep waits up to timeout for a Step of the run to have a running
// Task whose container runs on the Device, and returns the Task's key and the
// container's image. It follows whichever Step runs, because a short Step,
// such as frames on a short video, can start and end between two reads. A
// paused run fails the test with its reason.
func waitSplatStep(t *testing.T, ctx context.Context, ws world.WorldState, runKey string, images s4wave_scene_capture.Images, timeout time.Duration) (string, string) {
	t.Helper()
	stepImages := map[string]string{
		s4wave_scene_capture.NodeFrames: images.Frames,
		s4wave_scene_capture.NodePoses:  images.Poses,
		s4wave_scene_capture.NodeTrain:  images.Train,
		s4wave_scene_capture.NodeTile:   images.Tile,
	}
	deadline := time.Now().Add(timeout)
	for {
		// Take the revision, then read the run's activations and their
		// Tasks, so a change after the read wakes the wait below.
		seq, err := ws.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		run := readSplatRun(t, ctx, ws, runKey)
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
			t.Fatalf("run paused at %s: %s", run.GetPausedNode(), run.GetPauseReason())
		}
		for _, a := range run.GetActivations() {
			image := stepImages[a.GetNodeId()]
			if image == "" || a.GetTaskKey() == "" {
				continue
			}
			task, err := forge_task.LookupTaskBody(ctx, ws, a.GetTaskKey())
			if err != nil {
				t.Fatal(err)
			}
			if task.GetTaskState() == forge_task.State_TaskState_RUNNING && splatContainerRunning(t, image) {
				return a.GetTaskKey(), image
			}
		}

		// Look again after the next change, or within two seconds, since the
		// container starts outside the World. Fail at the deadline.
		if time.Now().After(deadline) {
			t.Fatalf("no Step ran a container in %s: run %s", timeout, run.GetState())
		}
		waitCtx, cancel := context.WithTimeout(ctx, min(2*time.Second, time.Until(deadline)))
		_, _ = ws.WaitSeqno(waitCtx, seq+1)
		cancel()
	}
}

// waitSplatCancelled waits up to timeout for the run to read cancelled and
// stepTask to read complete in ws. The cancel commits on the Device, so ws, a
// replica, reads it only once the change syncs.
func waitSplatCancelled(t *testing.T, ctx context.Context, ws world.WorldState, runKey, stepTask, image string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		seq, err := ws.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		run := readSplatRun(t, ctx, ws, runKey)
		task, err := forge_task.LookupTaskBody(ctx, ws, stepTask)
		if err != nil {
			t.Fatal(err)
		}
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED && task.IsComplete() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after cancel the run is %s and the %s Task is %s", run.GetState(), image, task.GetTaskState())
		}
		waitCtx, cancel := context.WithTimeout(ctx, time.Until(deadline))
		_, _ = ws.WaitSeqno(waitCtx, seq+1)
		cancel()
	}
}

// waitSplatContainer waits up to timeout for a container of image to be
// running, or for none to be.
func waitSplatContainer(t *testing.T, image string, running bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for splatContainerRunning(t, image) != running {
		if time.Now().After(deadline) {
			t.Fatalf("a container of %s running is %v after %s, want %v", image, !running, timeout, running)
		}
		time.Sleep(2 * time.Second)
	}
}

// splatContainerRunning reports whether a container of image is running.
func splatContainerRunning(t *testing.T, image string) bool {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", "ps", "--quiet", "--filter", "ancestor="+image).Output()
	if err != nil {
		t.Fatalf("docker ps: %v", err)
	}
	return strings.TrimSpace(string(out)) != ""
}
