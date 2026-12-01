//go:build !skip_e2e && !js

package wasm

import (
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fsnotify"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	b58 "github.com/mr-tron/base58/base58"
	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/testpattern"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_poserecorder "github.com/s4wave/spacewave/sdk/scene/poserecorder"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/s4wave/spacewave/testbed/reporoot"
)

// sceneLiveFlowgraph is the Flowgraph that runs the pattern camera, the tag
// detector and the pose recorder on the native Device.
const sceneLiveFlowgraph = "flowgraph/live"

// TestSceneFollowsLivePoses is Phase 5 and 6's browser check against a
// native Device. A native spacewave daemon, built with the provider harness
// that points its signaling at the browser's loopback fixture, joins the
// browser owner's Space as a writer with a local account and allows the
// pattern camera, the AprilTag detector and the pose recorder. The owner
// places all three on that Device and gives the moving tag and the camera
// live frames. The Scene then moves the tag's marker along the pattern's
// path, measures the time from each pose's capture to the frame that drew
// it, shows Not seen when the camera stops and Stopped when the Device stops
// offering the detector. Last, with the daemon stopped, it scrubs, plays and
// leaves the stored history after a reload.
//
// SPACEWAVE_SCENE_SPLAT overrides the fixture room splat, as in
// TestSceneOpensRoomSplat.
func TestSceneFollowsLivePoses(t *testing.T) {
	splat := sceneRoomSplat(t)

	// The owner's Space holds the room splat.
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
	seedSceneFiles(t, ctx, mounted.eng, sender, map[string][]byte{"room.glb": splat})
	if err := h.SettleProjectManifest("spacewave-scene"); err != nil {
		t.Fatal(err)
	}

	// The owner adds the Scenes plugin, creates a Scene and shows the room,
	// with the probe set before the canvas mounts.
	owner := &scenePage{t: t, name: "owner", page: ownerSess.Page()}
	for _, hook := range []string{sceneDrawHook, sceneProbeHook} {
		if err := owner.page.AddInitScript(playwright.Script{Content: new(hook)}); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.page.Evaluate(hook); err != nil {
			t.Fatal(err)
		}
	}
	sceneKey := openNewScene(owner, h, scenario.sessionIndex, scenario.spaceID)

	// A native Device with a local account joins the Space as a writer and
	// serves it.
	native := startSceneNativeDevice(t, h.cloudEndpoint)
	native.run("login", "local")
	ownerSDK, err := ownerSess.MountSessionByIdx(ctx, scenario.sessionIndex)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerSDK.Release()
	before := spaceParticipantPeers(ctx, t, ownerSDK, scenario.spaceID)
	native.join(ctx, ownerSDK, scenario.spaceID)
	_, deviceKey := joinedDevice(ctx, t, ownerSDK, mounted.eng, scenario.spaceID, before)
	native.run("device", "policy", "node-type", "add",
		s4wave_flowgraph.CameraNodeTypeID, s4wave_tagdetector.NodeTypeID, s4wave_poserecorder.NodeTypeID)

	// The owner anchors tag 0 in the room and places the pattern's Flowgraph
	// on the Device, which moves tag 1 and the camera.
	anchorAt := seedLivePattern(t, ctx, mounted.eng, sender, sceneKey, deviceKey)

	// The moving tag goes live and follows the pattern's path: a circle of
	// 8 cm about a point 1.2 m before the camera, which sits back from the
	// anchor by the reverse of where the pattern draws it.
	owner.openPlaced()
	moving := owner.placedLive("tag36h11 #"+strconv.Itoa(testpattern.MovingTagID), "live", 3*time.Minute)
	cameraAt := anchorAt.Compose(&s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 0.25, Z: 1.2}, Scale: 1}).Inverse()
	var path []sceneVec
	for range 20 {
		m := waitSceneMarker(t, owner.page, "frame/moving")
		q := cameraAt.Apply(&s4wave_scene.Vec3{X: m.World[0], Y: m.World[1], Z: m.World[2]})
		off := math.Hypot(math.Hypot(q.GetX()-0.2, q.GetY())-0.08, q.GetZ()+1.2)
		if off > 0.1 {
			t.Fatalf("the moving tag's marker is %.3f m off the pattern's path at %v", off, m.World)
		}
		path = append(path, m.World)
		owner.frames(6)
	}
	if spread := pathSpread(path); spread < 0.04 {
		t.Fatalf("the moving tag's marker moved only %.3f m in 20 reads", spread)
	}

	// Each frame that moves the marker draws within 200 ms of the pose's
	// capture at the 95th percentile. The Device and the browser share this
	// host's clock.
	delays := owner.captureToDrawn(3 * time.Second)
	p50, p95 := percentile(delays, 0.5), percentile(delays, 0.95)
	t.Logf("capture to drawn over %d frames: median %.1f ms, 95th percentile %.1f ms, most %.1f ms",
		len(delays), p50, p95, slices.Max(delays))
	if p95 > 200 {
		t.Fatalf("capture to drawn 95th percentile is %.1f ms, want under 200", p95)
	}

	// The camera stops, so the detector sends no newer pose and the tag shows
	// Not seen. The Device then stops offering the detector, which ends its
	// track, and the tag shows Stopped.
	native.run("device", "policy", "node-type", "remove", s4wave_flowgraph.CameraNodeTypeID)
	owner.visible(moving.Locator("[data-live='stale']"), "Not seen after the camera stopped", time.Minute)
	native.run("device", "policy", "node-type", "remove", s4wave_tagdetector.NodeTypeID)
	owner.visible(moving.Locator("[data-live='ended']"), "Stopped after the detector stopped", time.Minute)

	// The recorder's history reaches the owner while the Device is awake.
	owner.click(owner.button("History"))
	timeInput := owner.page.GetByLabel("Time", playwright.PageGetByLabelOptions{Exact: new(true)})
	owner.visible(timeInput, "the time bar's history", time.Minute)

	// With the Device asleep and the page reloaded, the stored history still
	// scrubs: the tag shows Recorded, plays and returns to live.
	native.stop()
	if _, err := owner.page.Reload(); err != nil {
		t.Fatal(err)
	}
	WaitForApp(t, owner.page)
	waitSceneShown(t, owner.page)
	owner.openPlaced()
	owner.click(owner.button("History"))
	owner.visible(timeInput, "the time bar's history after the Device slept", time.Minute)
	end, err := timeInput.GetAttribute("max")
	if err != nil {
		t.Fatal(err)
	}
	through, err := strconv.ParseInt(end, 10, 64)
	if err != nil || through == 0 {
		t.Fatalf("time bar ends at %q: %v", end, err)
	}
	if err := timeInput.Fill(strconv.FormatInt(through-2000, 10)); err != nil {
		t.Fatal(err)
	}
	owner.visible(moving.Locator("[data-live='history']"), "Recorded at the scrubbed time", time.Minute)
	owner.click(owner.button("Play"))
	owner.visible(owner.page.Locator("[data-clock='playing']"), "the playing clock", 30*time.Second)
	owner.click(owner.button("Live"))
	owner.visible(owner.page.Locator("[data-clock='live']"), "the live clock", 30*time.Second)
}

// openNewScene adds the Scenes plugin to the Space, creates a Scene showing
// splats/room.glb and returns its object key.
func openNewScene(p *scenePage, h *Harness, sessionIndex uint32, spaceID string) string {
	p.t.Helper()
	NavigateHash(p.t, h, p.page, "#/u/"+strconv.FormatUint(uint64(sessionIndex), 10)+"/so/"+spaceID+"/-/")
	p.click(p.button("Open shared object menu"))
	p.click(p.button("Plugins"))
	p.click(p.button("Add plugin"))
	p.click(p.page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Scenes"}))
	p.click(p.button("Close shared object menu"))

	// Create the Scene from the palette and point it at the room.
	p.click(p.page.GetByLabel("Create new object", playwright.PageGetByLabelOptions{Exact: new(true)}))
	p.click(p.page.GetByRole("option").Filter(playwright.LocatorFilterOptions{HasText: "A 3D view of a room splat"}))
	if err := p.page.WaitForURL("**/-/scene-*", playwright.PageWaitForURLOptions{Timeout: playwright.Float(60000)}); err != nil {
		p.fail("Scene route: %v (at %s)", err, p.page.URL())
	}
	sceneKey := p.page.URL()[strings.Index(p.page.URL(), "/-/")+3:]
	p.click(p.button("Choose splat"))
	p.click(p.page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "splats/room.glb"}))
	waitSceneShown(p.t, p.page)
	return sceneKey
}

// placedLive waits up to timeout for the placed entry labelled label to show
// the live state, and returns the entry.
func (p *scenePage) placedLive(label, state string, timeout time.Duration) playwright.Locator {
	p.t.Helper()
	entry := p.page.GetByRole("list", playwright.PageGetByRoleOptions{Name: "Placed things"}).
		GetByRole("listitem").Filter(playwright.LocatorFilterOptions{HasText: label})
	err := entry.Locator("[data-live='" + state + "']").WaitFor(playwright.LocatorWaitForOptions{Timeout: new(float64(timeout.Milliseconds()))})
	if err != nil {
		// Name the state the entry shows instead, with the reason its title
		// holds for an ended track.
		shown := entry.Locator("[data-live]")
		got, _ := shown.GetAttribute("data-live", playwright.LocatorGetAttributeOptions{Timeout: new(1000.0)})
		why, _ := shown.GetAttribute("title", playwright.LocatorGetAttributeOptions{Timeout: new(1000.0)})
		p.fail("%s %s never shown (shows %q: %q): %v", label, state, got, why, err)
	}
	return entry
}

// frames waits for n animation frames.
func (p *scenePage) frames(n int) {
	p.t.Helper()
	_, err := p.page.Evaluate(`(n) => new Promise((done) => {
		const step = () => (n-- > 0 ? requestAnimationFrame(step) : done())
		step()
	})`, n)
	if err != nil {
		p.fail("wait for frames: %v", err)
	}
}

// captureToDrawn clears the probe's delays, waits for d, and returns the
// delays the canvas recorded meanwhile, in milliseconds.
func (p *scenePage) captureToDrawn(d time.Duration) []float64 {
	p.t.Helper()
	if _, err := p.page.Evaluate(`() => { globalThis.__swSceneProbe.captureToDrawn = [] }`); err != nil {
		p.fail("clear delays: %v", err)
	}
	time.Sleep(d)
	value, err := p.page.Evaluate(`() => globalThis.__swSceneProbe.captureToDrawn`)
	if err != nil {
		p.fail("read delays: %v", err)
	}
	list, _ := value.([]any)
	delays := make([]float64, 0, len(list))
	for _, v := range list {
		switch n := v.(type) {
		case float64:
			delays = append(delays, n)
		case int:
			delays = append(delays, float64(n))
		}
	}
	if len(delays) == 0 {
		p.fail("the canvas drew no live move in %s", d)
	}
	return delays
}

// percentile returns the q quantile of values by the nearest rank.
func percentile(values []float64, q float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[min(len(sorted)-1, int(math.Ceil(q*float64(len(sorted))))-1)]
}

// pathSpread returns the largest distance between two points of path.
func pathSpread(path []sceneVec) float64 {
	var spread float64
	for i, a := range path {
		for _, b := range path[i+1:] {
			spread = max(spread, a.distance(b))
		}
	}
	return spread
}

// joinedDevice waits for the native Device that joined the Space to write
// its Device object, and returns its peer and the object's key. A join adds
// every peer of the joining account, while the daemon names its Device by
// the session peer that serves the Space, so the Device is the one joined
// peer whose Device object appears.
func joinedDevice(ctx context.Context, t *testing.T, owner *s4wave_session.Session, engine world.Engine, spaceID string, before []string) (peer.ID, string) {
	t.Helper()
	var joined []peer.ID
	for _, id := range spaceParticipantPeers(ctx, t, owner, spaceID) {
		if slices.Contains(before, id) {
			continue
		}
		pid, err := peer.IDB58Decode(id)
		if err != nil {
			t.Fatal(err)
		}
		joined = append(joined, pid)
	}
	if len(joined) == 0 {
		t.Fatal("the join added no participant peer")
	}

	ws := world.NewEngineWorldState(engine, false)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		// Take the revision, then look for each joined peer's Device, so a
		// write after the look wakes the wait below.
		seq, err := ws.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range joined {
			key := s4wave_device_world.EnrolledDeviceObjectKey(id)
			ok, err := ws.HasObject(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				return id, key
			}
		}

		// Look again after the next change, or fail at the deadline.
		if time.Now().After(deadline) {
			t.Fatalf("no Device object appeared for the joined peers %v", joined)
		}
		waitCtx, cancel := context.WithDeadline(ctx, deadline)
		_, _ = ws.WaitSeqno(waitCtx, seq+1)
		cancel()
	}
}

// seedLivePattern writes, as sender, the pattern's tags and frames into the
// Scene and a Flowgraph that runs the pattern camera, the detector and the
// recorder on the Device at deviceKey. It returns where tag 0 is anchored.
func seedLivePattern(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, sceneKey, deviceKey string) *s4wave_scene.Transform {
	t.Helper()
	now := timestamppb.Now()
	root := s4wave_scene.RootFrameKey(sceneKey)
	half := math.Pi / 12
	anchorAt := &s4wave_scene.Transform{
		Position:    &s4wave_scene.Vec3{X: 1, Y: 0.5, Z: -2},
		Orientation: &s4wave_scene.Quat{Y: math.Sin(half), W: math.Cos(half)},
		Scale:       1,
	}

	// Anchor tag 0, and give tag 1 and the camera frames the detector moves.
	live := &s4wave_scene.LivePose{FlowgraphKey: sceneLiveFlowgraph, NodeId: "detector", Port: s4wave_tagdetector.PosesPort}
	tag36 := s4wave_scene.SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11
	applySceneOps(t, ctx, engine, sender,
		&s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: sceneLiveFlowgraph, Name: "Tag pattern"},
		&s4wave_scene.CreateSpatialTagOp{ObjectKey: "tag/anchor", Family: tag36, TagId: testpattern.AnchorTagID, Size: testpattern.AnchorTagSize, Timestamp: now},
		&s4wave_scene.CreateSpatialTagOp{ObjectKey: "tag/moving", Family: tag36, TagId: testpattern.MovingTagID, Size: testpattern.MovingTagSize, Timestamp: now},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/anchor", ParentKey: root, ObjectKey: "tag/anchor", Transform: anchorAt, Timestamp: now},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/moving", ParentKey: root, ObjectKey: "tag/moving", Transform: s4wave_scene.IdentityTransform(), Timestamp: now, LivePose: live},
		&s4wave_scene.PlaceSpatialFrameOp{FrameKey: "frame/camera", ParentKey: root, Transform: s4wave_scene.IdentityTransform(), Timestamp: now, LivePose: live},
	)

	// Describe the pattern camera, the detector with the pattern's lens, and
	// the recorder that stores the poses.
	tc := testpattern.TagCamera
	format := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	nodes := map[string]*s4wave_flowgraph.FlowgraphNode{
		"camera": {
			TypeId:     s4wave_flowgraph.CameraNodeTypeID,
			Ports:      []*s4wave_flowgraph.FlowgraphPort{{Name: "frames", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: s4wave_flowgraph.PictureTrackPortTypeID}},
			Parameters: map[string]string{"pattern": "tags"},
		},
		"detector": {
			TypeId: s4wave_tagdetector.NodeTypeID,
			Ports:  s4wave_tagdetector.NodeType{}.GetPorts(),
			Parameters: map[string]string{
				s4wave_tagdetector.ParamFx: format(tc.Fx), s4wave_tagdetector.ParamFy: format(tc.Fy),
				s4wave_tagdetector.ParamCx: format(tc.Cx), s4wave_tagdetector.ParamCy: format(tc.Cy),
			},
		},
		"recorder": {TypeId: s4wave_poserecorder.NodeTypeID, Ports: s4wave_poserecorder.NodeType{}.GetPorts(), ObjectKey: "poses/room"},
	}

	// Connect them and place each on the Device.
	placements := make(map[string]*s4wave_flowgraph.FlowgraphPlacements, len(nodes))
	for id := range nodes {
		placements[id] = &s4wave_flowgraph.FlowgraphPlacements{Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: deviceKey,
		}}}
	}
	updateSceneFlowgraph(t, ctx, engine, sceneLiveFlowgraph, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: nodes,
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"camera-detector":   {OutputNode: "camera", OutputPort: "frames", InputNode: "detector", InputPort: s4wave_tagdetector.FramesPort},
			"detector-recorder": {OutputNode: "detector", OutputPort: s4wave_tagdetector.PosesPort, InputNode: "recorder", InputPort: s4wave_poserecorder.PosesPort},
		},
		SetPlacements: placements,
	})
	return anchorAt
}

// updateSceneFlowgraph applies one Flowgraph edit in one transaction, as the
// Flowgraph Resource does. A World state that commits each write on its own
// would publish the edit's placement edges before the node body they place,
// and a watch opened in between would find the node missing.
func updateSceneFlowgraph(t *testing.T, ctx context.Context, engine world.Engine, key string, request *s4wave_flowgraph.UpdateFlowgraphRequest) {
	t.Helper()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, key, request); err != nil {
		t.Fatalf("update %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// sceneNativeDevice is a native spacewave daemon in a test's state directory.
type sceneNativeDevice struct {
	t         *testing.T
	bin       string
	statePath string
	cmd       *exec.Cmd
	endpoint  string
	env       []string
	done      chan struct{}
	log       string
}

// startSceneNativeDevice builds the spacewave CLI with the provider harness,
// starts its daemon with signaling at endpoint and env added to its
// environment, and waits until it is ready. Test cleanup stops it.
func startSceneNativeDevice(t *testing.T, endpoint string, env ...string) *sceneNativeDevice {
	t.Helper()
	dir := t.TempDir()

	// The daemon's socket lives in its state directory, and a Unix socket
	// path holds at most 107 bytes, so the state directory takes a short
	// name instead of one under the test's own directory.
	statePath, err := os.MkdirTemp("", "sw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(statePath) })
	d := &sceneNativeDevice{
		t:         t,
		bin:       filepath.Join(dir, "spacewave"),
		statePath: statePath,
		endpoint:  endpoint,
		env:       env,
		log:       filepath.Join(dir, "serve.log"),
	}
	build := exec.Command("go", "build", "-tags", "native_provider_harness", "-o", d.bin, "./cmd/spacewave")
	build.Dir = reporoot.Must(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the native CLI: %v\n%s", err, out)
	}

	// Stop the daemon at cleanup. A failed test shows the end of the
	// daemon's log, after the daemon stopped, since the writer's side of a
	// failure is only there.
	t.Cleanup(d.stop)
	t.Cleanup(func() {
		if t.Failed() {
			d.stop()
			t.Logf("native daemon log tail:\n%s", d.tail())
		}
	})
	d.start()
	return d
}

// start starts the daemon on its state directory, appending to its log, and
// waits for its readiness marker.
func (d *sceneNativeDevice) start() {
	t := d.t
	t.Helper()

	// Watch the state directory for the daemon's readiness marker, after
	// removing a stopped run's marker.
	readyPath := filepath.Join(d.statePath, daemon.SocketName) + ".ready"
	if err := os.Remove(readyPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	if err := watcher.Add(d.statePath); err != nil {
		t.Fatal(err)
	}

	// Start the daemon with its output in the log.
	logFile, err := os.OpenFile(d.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logFile.Close() })
	d.cmd = d.command("serve", "--idle-timeout=0")
	d.cmd.Stdout, d.cmd.Stderr = logFile, logFile
	if err := d.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	d.done = done
	cmd := d.cmd
	go func() { _ = cmd.Wait(); close(done) }()

	// Wait for the readiness marker, or the daemon's exit.
	timeout := time.After(2 * time.Minute)
	for {
		if ready, err := os.ReadFile(readyPath); err == nil && string(ready) == "ready\n" {
			return
		}
		select {
		case <-watcher.Events:
		case err := <-watcher.Errors:
			t.Fatal(err)
		case <-done:
			t.Fatalf("the native daemon exited before ready; log:\n%s", d.tail())
		case <-timeout:
			t.Fatalf("the native daemon never became ready; log:\n%s", d.tail())
		}
	}
}

// command returns the CLI command for args against the daemon's state. It
// runs in the state directory, so no project-local state applies.
func (d *sceneNativeDevice) command(args ...string) *exec.Cmd {
	cmd := exec.Command(d.bin, args...)
	cmd.Dir = d.statePath
	cmd.Env = append(os.Environ(),
		"SPACEWAVE_STATE_PATH="+d.statePath,
		"SPACEWAVE_NATIVE_PROVIDER_HARNESS_ENDPOINT="+d.endpoint,
	)
	cmd.Env = append(cmd.Env, d.env...)
	return cmd
}

// run runs the CLI with args and returns its output.
func (d *sceneNativeDevice) run(args ...string) string {
	d.t.Helper()
	out, err := d.command(args...).CombinedOutput()
	if err != nil {
		d.t.Fatalf("spacewave %s: %v\n%s\ndaemon log:\n%s", strings.Join(args, " "), err, out, d.tail())
	}
	return string(out)
}

// join redeems a writer invite from owner to the Space.
func (d *sceneNativeDevice) join(ctx context.Context, owner *s4wave_session.Session, spaceID string) {
	d.t.Helper()
	invite, err := owner.CreateSpaceInvite(ctx, &s4wave_session.CreateSpaceInviteRequest{
		SpaceId: spaceID,
		Role:    sobject.SOParticipantRole_SOParticipantRole_WRITER,
		MaxUses: 1,
	})
	if err != nil {
		d.t.Fatalf("create invite: %v", err)
	}
	data, err := invite.GetInviteMessage().MarshalVT()
	if err != nil {
		d.t.Fatal(err)
	}
	d.redeem("bearer:" + b58.Encode(data))
}

// redeem joins the Space of an invite token. A local join needs the owner
// online over signaling, which can lag the daemon's start, so it retries
// while the owner is unreachable.
func (d *sceneNativeDevice) redeem(token string) {
	d.t.Helper()

	// Retry while the owner is not yet reachable.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, err := d.command("space", "join", token).CombinedOutput()
		if err == nil {
			return
		}
		if !bytes.Contains(out, []byte("must be online")) || time.Now().After(deadline) {
			d.t.Fatalf("space join: %v\n%s\ndaemon log:\n%s", err, out, d.tail())
		}
		time.Sleep(2 * time.Second)
	}
}

// stop interrupts the daemon and waits for it to exit.
func (d *sceneNativeDevice) stop() {
	if d.cmd == nil || d.cmd.Process == nil {
		return
	}
	select {
	case <-d.done:
		return
	default:
	}
	_ = d.cmd.Process.Signal(os.Interrupt)
	select {
	case <-d.done:
	case <-time.After(15 * time.Second):
		_ = d.cmd.Process.Kill()
		<-d.done
	}
}

// tail returns the end of the daemon's log.
func (d *sceneNativeDevice) tail() string {
	data, _ := os.ReadFile(d.log)
	if len(data) > 64<<10 {
		data = data[len(data)-64<<10:]
	}
	return string(data)
}
