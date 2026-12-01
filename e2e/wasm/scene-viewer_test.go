//go:build !skip_e2e && !js

package wasm

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
)

// sceneDrawHook counts WebGL draw calls and stamps each animation frame that
// drew, so the test can tell an idle Scene from one that keeps rendering.
const sceneDrawHook = `(() => {
	if (globalThis.__sceneDraws) return
	const s = (globalThis.__sceneDraws = { calls: 0, frames: [], tick: 0, drawn: -1 })
	const tick = () => { s.tick++; requestAnimationFrame(tick) }
	requestAnimationFrame(tick)
	const proto = WebGL2RenderingContext.prototype
	for (const name of ['drawArrays', 'drawElements', 'drawArraysInstanced', 'drawElementsInstanced']) {
		const draw = proto[name]
		proto[name] = function (...args) {
			s.calls++
			if (s.drawn !== s.tick) { s.drawn = s.tick; s.frames.push(performance.now()) }
			return draw.apply(this, args)
		}
	}
})()`

// sceneKeepFrame keeps each WebGL 2 drawing buffer after it is shown.
// WebKit's page screenshot reads the canvas again after the browser has
// presented and cleared its buffer, so a Scene that draws only on change
// would capture blank once idle. Chromium captures the presented frame and
// keeps the production context.
const sceneKeepFrame = `(() => {
	const get = HTMLCanvasElement.prototype.getContext
	HTMLCanvasElement.prototype.getContext = function (kind, options, ...rest) {
		if (kind === 'webgl2') options = { ...options, preserveDrawingBuffer: true }
		return get.call(this, kind, options, ...rest)
	}
})()`

// sceneProbeHook asks a development build's canvas to fill a probe the test
// reads: the drawn markers, and the delay from a live pose's capture to the
// frame that drew it (plugin/scene/scene-probe.ts).
const sceneProbeHook = `globalThis.__swSceneProbe ??= {}`

// sceneNoWebGL makes the page a browser without WebGL 2.
const sceneNoWebGL = `(() => {
	const get = HTMLCanvasElement.prototype.getContext
	HTMLCanvasElement.prototype.getContext = function (kind, ...rest) {
		return kind === 'webgl2' ? null : get.call(this, kind, ...rest)
	}
})()`

// TestSceneOpensRoomSplat adds the Scenes plugin to a Space, creates a Scene,
// points it at a room splat stored in the Space, orbits it and reloads. It
// captures each SceneViewer.tla state, checks that the Space's creator is
// offered Rename and Place, checks that an idle Scene draws no frames, and
// logs frame time while orbiting.
//
// With SPACEWAVE_SCENE_TILESET set, it then draws that splat tileset. It
// anchors the root frame on the Earth, sees the ground refuse a session with
// no Spacewave Cloud account, and zooms out to the ellipsoid and back. Last,
// it opens Make a splat on a Drive video in a Space with no graphics card.
//
// SPACEWAVE_SCENE_SPLAT names a splat GLB with KHR_gaussian_splatting,
// SPACEWAVE_SCENE_TILESET a directory holding a splat tileset.json and its
// tiles, and SPACEWAVE_SCENE_EVIDENCE the directory for captures and
// measurements.
func TestSceneOpensRoomSplat(t *testing.T) {
	splatPath := os.Getenv("SPACEWAVE_SCENE_SPLAT")
	if splatPath == "" {
		t.Skip("set SPACEWAVE_SCENE_SPLAT to a splat GLB to run the Scene check")
	}
	splat, err := os.ReadFile(splatPath)
	if err != nil {
		t.Fatal(err)
	}
	evidence := os.Getenv("SPACEWAVE_SCENE_EVIDENCE")
	if evidence == "" {
		evidence = t.TempDir()
	}
	evidence = filepath.Join(evidence, resolveBrowserName(""))
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		t.Fatal(err)
	}

	// A Space whose files hold the room splat and a file that is not one.
	h := harness(t)
	ctx := t.Context()
	sess := h.NewRetainedStatePageSession(t)
	page := sess.Page()
	scenario := CreateDriveScenario(t, h, sess)
	if err := sess.ConnectResources(ctx); err != nil {
		t.Fatal(err)
	}
	mounted := sess.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
	defer func() { mounted.Release() }()
	sender := sceneSessionPeer(t, ctx, sess, scenario.sessionIndex)
	files := map[string][]byte{
		"room.glb":   splat,
		"broken.glb": []byte("not a glTF file"),
		// Make a splat reads only a video's name before a Device runs it.
		"capture.mp4": []byte("not a video"),
	}
	tileset := os.Getenv("SPACEWAVE_SCENE_TILESET")
	if tileset != "" {
		readSceneTileset(t, tileset, "playroom", files)
	}
	seedSceneFiles(t, ctx, mounted.eng, sender, files)
	if err := h.SettleProjectManifest("spacewave-scene"); err != nil {
		t.Fatal(err)
	}
	hooks := []string{sceneDrawHook, sceneProbeHook}
	if resolveBrowserName("") == "webkit" {
		hooks = append(hooks, sceneKeepFrame)
	}
	for _, hook := range hooks {
		if err := page.AddInitScript(playwright.Script{Content: new(hook)}); err != nil {
			t.Fatal(err)
		}
		if _, err := page.Evaluate(hook); err != nil {
			t.Fatal(err)
		}
	}

	click := func(locator playwright.Locator) {
		t.Helper()
		if err := locator.Click(playwright.LocatorClickOptions{Timeout: playwright.Float(30000)}); err != nil {
			body, _ := page.Locator("body").InnerText()
			t.Fatalf("click: %v\n%s", err, body)
		}
	}
	button := func(name string) playwright.Locator {
		return page.GetByRole("button", playwright.PageGetByRoleOptions{Name: name, Exact: new(true)})
	}
	// visible waits for a control the session's role allows.
	visible := func(locator playwright.Locator, what string) {
		t.Helper()
		if err := locator.WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(60000)}); err != nil {
			body, _ := page.Locator("body").InnerText()
			t.Fatalf("%s never shown: %v\n%s", what, err, body)
		}
	}
	waitText := func(text string) {
		t.Helper()
		if err := page.GetByText(text).First().WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(120000)}); err != nil {
			body, _ := page.Locator("body").InnerText()
			t.Fatalf("wait for %q: %v\n%s", text, err, body)
		}
	}
	capture := func(name string) {
		t.Helper()
		if _, err := page.Screenshot(playwright.PageScreenshotOptions{Path: new(filepath.Join(evidence, name+".png"))}); err != nil {
			t.Fatal(err)
		}
	}
	// view captures the canvas alone, so the overlay does not count as a view change.
	canvas := page.Locator("[aria-label='Scene']")
	view := func(name string) []byte {
		t.Helper()
		capture(name)
		data, err := canvas.Screenshot()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	// Add the plugin through the Space's plugin list.
	spaceHash := "#/u/" + strconv.FormatUint(uint64(scenario.sessionIndex), 10) + "/so/" + scenario.spaceID + "/-/"
	NavigateHash(t, h, page, spaceHash)
	click(button("Open shared object menu"))
	click(button("Plugins"))
	click(button("Add plugin"))
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "Scenes"}))
	// The Space's creator owns it, so its settings offer Rename. The details
	// header and the settings editor both show it from one canRenameSpace.
	click(button("Settings"))
	visible(button("Rename").First(), "the creator's Rename")
	// The Space menu stays open over the viewer until closed.
	click(button("Close shared object menu"))

	// Create a Scene from the Create Object palette.
	click(page.GetByLabel("Create new object", playwright.PageGetByLabelOptions{Exact: new(true)}))
	click(page.GetByRole("option").Filter(playwright.LocatorFilterOptions{HasText: "A 3D view of a room splat"}))
	if err := page.WaitForURL("**/-/scene-*", playwright.PageWaitForURLOptions{Timeout: playwright.Float(60000)}); err != nil {
		t.Fatalf("Scene route: %v (at %s)", err, page.URL())
	}
	sceneKey := page.URL()[strings.Index(page.URL(), "/-/")+3:]
	waitText("This Scene has no splat yet")
	capture("1-empty")

	// A file that is not a splat fails with Retry, and Retry reads it again.
	click(button("Choose splat"))
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "splats/broken.glb"}))
	waitText("Could not load the splat")
	capture("2-layer-failed")
	click(button("Retry"))
	waitText("Could not load the splat")

	// The room splat loads and draws.
	click(button("Choose splat"))
	click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "splats/room.glb"}))
	loadStart := time.Now()
	waitText("Loading the splat")
	capture("3-loading")
	waitSceneShown(t, page)
	t.Logf("room splat shown %s after it was picked", time.Since(loadStart).Round(time.Millisecond))
	waitSceneIdle(t, page)
	// The creator writes to its own Space, so a shown room offers Place.
	visible(button("Place"), "the creator's Place")
	before := view("4-viewing")

	// An idle Scene draws no frames.
	if drawn := sceneFramesOver(t, page, 3000); drawn != 0 {
		t.Fatalf("idle Scene drew %d frames in 3 s", drawn)
	}

	// Orbit one pointer move per animation frame and time the frames drawn.
	box, err := canvas.BoundingBox()
	if err != nil || box == nil {
		t.Fatalf("Scene canvas box: %v", err)
	}
	cx, cy := box.X+box.Width/2, box.Y+box.Height/2
	first := sceneFrames(t, page)
	mouse := page.Mouse()
	if err := mouse.Move(cx, cy); err != nil {
		t.Fatal(err)
	}
	if err := mouse.Down(); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 90; i++ {
		if err := mouse.Move(cx+float64(i)*3, cy+float64(i)/2); err != nil {
			t.Fatal(err)
		}
		if _, err := page.Evaluate(`() => new Promise((done) => requestAnimationFrame(() => done()))`); err != nil {
			t.Fatal(err)
		}
	}
	if err := mouse.Up(); err != nil {
		t.Fatal(err)
	}
	stats := sceneFrameStats(t, page, first, resolveBrowserName(""))
	if err := os.WriteFile(filepath.Join(evidence, "frame-time.json"), []byte(stats), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("orbit frame intervals: %s", stats)
	waitSceneIdle(t, page)
	orbited := view("5-orbited")
	if d := imageDistance(t, before, orbited); d < 0.02 {
		t.Fatalf("orbit left the view unchanged (distance %.4f)", d)
	}

	// A reload opens the same view.
	if _, err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	WaitForApp(t, page)
	waitSceneShown(t, page)
	waitSceneIdle(t, page)
	visible(button("Place"), "the creator's Place after a reload")
	reloaded := view("6-reloaded")
	d := imageDistance(t, orbited, reloaded)
	t.Logf("view distance after reload: %.4f, orbit moved it %.4f", d, imageDistance(t, before, orbited))
	if d > 0.01 {
		t.Fatalf("reload changed the view (distance %.4f)", d)
	}

	// The reloads closed the page's resource connection, so connect and
	// mount the Space again for the writes below.
	remount := func() {
		t.Helper()
		mounted.Release()
		if err := sess.ConnectResources(ctx); err != nil {
			t.Fatal(err)
		}
		mounted = sess.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
	}
	remount()

	// A multi-level splat tileset draws the tiles in view. A Scene showing a
	// splat offers no other, so the tileset opens in a second Scene, and the
	// steps below return to the first.
	if tileset != "" {
		NavigateHash(t, h, page, spaceHash)
		click(page.GetByLabel("Create new object", playwright.PageGetByLabelOptions{Exact: new(true)}))
		click(page.GetByRole("option").Filter(playwright.LocatorFilterOptions{HasText: "A 3D view of a room splat"}))
		waitText("This Scene has no splat yet")
		click(button("Choose splat"))
		click(page.GetByRole("button", playwright.PageGetByRoleOptions{Name: "splats/playroom/tileset.json"}))
		waitSceneShown(t, page)
		waitSceneIdle(t, page)
		if d := imageDistance(t, reloaded, view("9-tileset")); d < 0.002 {
			t.Fatalf("the tileset drew the same view as the room splat (distance %.4f)", d)
		}
		NavigateHash(t, h, page, spaceHash+sceneKey)
		waitSceneShown(t, page)
		waitSceneIdle(t, page)
	}

	// A tag placed a metre in front of the room's origin gives the zoom a
	// marker to hold still. Anchoring the root frame then puts the room on
	// the Earth. This session has no Spacewave Cloud account, so the ground
	// says why it draws no globe.
	now := timestamppb.Now()
	applySceneOps(t, ctx, mounted.eng, sender,
		&s4wave_scene.CreateSpatialTagOp{ObjectKey: "tag/still", Family: s4wave_scene.SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11, TagId: 5, Size: 0.1, Timestamp: now},
		&s4wave_scene.PlaceSpatialFrameOp{
			FrameKey:  "frame/still",
			ParentKey: s4wave_scene.RootFrameKey(sceneKey),
			ObjectKey: "tag/still",
			Transform: &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 0.3, Y: 0.2, Z: -1}, Scale: 1},
			Timestamp: now,
		},
		&s4wave_scene.AnchorSpatialFrameOp{
			FrameKey: s4wave_scene.RootFrameKey(sceneKey),
			Anchor:   &s4wave_scene.GeodeticAnchor{Latitude: 37.7749, Longitude: -122.4194, Height: 10, Heading: 30},
		},
	)
	if err := page.Locator("[data-ground='none']").WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(60000)}); err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("anchored Scene never refused the globe: %v\n%s", err, body)
	}
	waitSceneIdle(t, page)
	anchored := view("10-anchored")
	still := waitSceneMarker(t, page, "frame/still")

	// Zoom out from the room to the whole ellipsoid, then back in at the
	// room's pin, which returns to the room.
	zoom := func(x, y, deltaY float64, steps int) {
		t.Helper()
		if err := mouse.Move(x, y); err != nil {
			t.Fatal(err)
		}
		for range steps {
			if err := mouse.Wheel(0, deltaY); err != nil {
				t.Fatal(err)
			}
			if _, err := page.Evaluate(`() => new Promise((done) => requestAnimationFrame(() => done()))`); err != nil {
				t.Fatal(err)
			}
		}
		waitSceneIdle(t, page)
	}
	zoom(cx, cy, 1000, 60)
	globe := view("11-globe")
	if d := imageDistance(t, anchored, globe); d < 0.02 {
		t.Fatalf("zooming out left the room in view (distance %.4f)", d)
	}
	px, py, ok := findRoomPin(t, globe)
	if !ok {
		t.Fatal("the globe view shows no room pin")
	}
	zoom(box.X+px*box.Width, box.Y+py*box.Height, -1000, 60)
	room := view("12-room")
	if d := imageDistance(t, globe, room); d < 0.02 {
		t.Fatalf("zooming back in did not return to the room (distance %.4f)", d)
	}
	t.Logf("anchored view distance: globe %.4f, back at the room %.4f",
		imageDistance(t, anchored, globe), imageDistance(t, anchored, room))

	// Back at the room, the marker sits where it did before the round trip,
	// and the GPU's 32-bit copy of its place before the camera differs from
	// the 64-bit one by under a millimetre, so it does not shake.
	returned := waitSceneMarker(t, page, "frame/still")
	for _, m := range []sceneMarker{still, returned} {
		if d := m.View.distance(m.View32); d > 1e-3 {
			t.Fatalf("the marker's 32-bit view position is %.6f m off its 64-bit one: %+v", d, m)
		}
	}
	if d := still.World.distance(returned.World); d > 1e-3 {
		t.Fatalf("the round trip moved the marker %.6f m: %v to %v", d, still.World, returned.World)
	}
	t.Logf("marker after the round trip: moved %.3g m, 32-bit view error %.3g m",
		still.World.distance(returned.World), returned.View.distance(returned.View32))

	// A browser without WebGL 2 says so instead of drawing.
	if err := page.AddInitScript(playwright.Script{Content: new(sceneNoWebGL)}); err != nil {
		t.Fatal(err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatal(err)
	}
	WaitForApp(t, page)
	waitText("This browser cannot draw 3D")
	capture("7-no-3d")

	// Deleting the Scene shows the object viewer's not-found state.
	remount()
	tx, err := mounted.eng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.DeleteObject(ctx, sceneKey); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitText("is no longer available")
	capture("8-deleted")

	// Make a splat on a Drive video lists the Space's Devices with a
	// graphics card; this Space has none, and the dialog says what to add.
	NavigateHash(t, h, page, spaceHash+"splats")
	openDriveEntryContextMenu(t, page, "capture.mp4")
	clickDropdownMenuItem(t, page, "Make a splat")
	waitText("No Device in this Space offers a graphics card")
	capture("13-make-splat")
}

// applySceneOps applies ops as sender, each in a transaction of its own.
func applySceneOps(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, ops ...world.Operation) {
	t.Helper()
	for _, op := range ops {
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := tx.ApplyWorldOp(ctx, op, sender); err != nil {
			tx.Discard()
			t.Fatalf("apply %s: %v", op.TypeID(), err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// sceneVec is a point in meters.
type sceneVec [3]float64

// distance returns the distance from v to w.
func (v sceneVec) distance(w sceneVec) float64 {
	return math.Sqrt((v[0]-w[0])*(v[0]-w[0]) + (v[1]-w[1])*(v[1]-w[1]) + (v[2]-w[2])*(v[2]-w[2]))
}

// sceneMarker is a drawn marker as the page's scene probe reads it: its
// world position, and its position before the camera in 64-bit floats and
// as the GPU holds it in 32 bits.
type sceneMarker struct {
	World, View, View32 sceneVec
}

// waitSceneMarker waits for the probe to report the marker of frameKey and
// returns it.
func waitSceneMarker(t *testing.T, page playwright.Page, frameKey string) sceneMarker {
	t.Helper()
	handle, err := page.WaitForFunction(`(key) => {
		const m = globalThis.__swSceneProbe?.markers?.().find((m) => m.frameKey === key)
		return m && [...m.world, ...m.view, ...m.view32]
	}`, frameKey, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(60000)})
	if err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("no marker for %s: %v\n%s", frameKey, err, body)
	}
	value, err := handle.JSONValue()
	if err != nil {
		t.Fatal(err)
	}
	list, _ := value.([]any)
	var v [9]float64
	if len(list) != len(v) {
		t.Fatalf("marker for %s reads %v, want 9 numbers", frameKey, value)
	}
	for i, n := range list {
		switch n := n.(type) {
		case float64:
			v[i] = n
		case int:
			v[i] = float64(n)
		default:
			t.Fatalf("marker for %s reads %v, want numbers", frameKey, value)
		}
	}
	return sceneMarker{World: sceneVec(v[0:3]), View: sceneVec(v[3:6]), View32: sceneVec(v[6:9])}
}

// sceneSessionPeer returns the peer that signs the Session's World writes.
func sceneSessionPeer(t *testing.T, ctx context.Context, sess *TestSession, idx uint32) peer.ID {
	t.Helper()
	session, err := sess.MountSessionByIdx(ctx, idx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	info, err := session.GetSessionInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := peer.IDB58Decode(info.GetPeerId())
	if err != nil {
		t.Fatal(err)
	}
	return sender
}

// readSceneTileset adds each file under dir to files, at its slash path
// below prefix.
func readSceneTileset(t *testing.T, dir, prefix string, files map[string][]byte) {
	t.Helper()
	err := filepath.WalkDir(dir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		files[prefix+"/"+filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// seedSceneFiles stores the files, named by slash paths, in a UnixFS object
// named splats. It writes through the engine's WorldState, as the app's UnixFS
// resource does: each file's blob builds in a stage that holds no writer, and
// each op commits in a short transaction of its own. A transaction held open
// around every build would outlast the writer lease the host puts on a remote
// client's write, and the engine would discard it.
func seedSceneFiles(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, files map[string][]byte) {
	t.Helper()
	const key = "splats"
	now := time.Now()
	ws := world.NewEngineWorldState(engine, true)
	if _, _, err := unixfs_world.FsInit(ctx, ws, sender, key, unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
		t.Fatal(err)
	}
	object, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)

	// Make each directory, parents before children.
	var dirs []string
	for name := range files {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	if len(dirs) != 0 {
		paths := make([][]string, len(dirs))
		for i, dir := range dirs {
			paths[i] = strings.Split(dir, "/")
		}
		_, _, err := unixfs_world.FsMknod(ctx, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			paths, unixfs.NewFSCursorNodeType_Dir(), 0o755, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		_, _, err := unixfs_world.FsMknodWithContent(ctx, ws, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			strings.Split(name, "/"), unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, now)
		if err != nil {
			t.Fatal(err)
		}
	}
}

// waitSceneShown waits until the splat layer is drawn.
func waitSceneShown(t *testing.T, page playwright.Page) {
	t.Helper()
	err := page.Locator("[data-layer='shown']").WaitFor(playwright.LocatorWaitForOptions{Timeout: playwright.Float(300000)})
	if err != nil {
		body, _ := page.Locator("body").InnerText()
		t.Fatalf("splat not shown: %v\n%s", err, body)
	}
}

// waitSceneIdle waits until a full second passes with no frame drawn, as the
// splat's sort settles after the camera stops.
func waitSceneIdle(t *testing.T, page playwright.Page) {
	t.Helper()
	_, err := page.WaitForFunction(`() => {
		const s = globalThis.__sceneDraws
		const last = s.frames.length ? s.frames[s.frames.length - 1] : 0
		return s.frames.length > 0 && performance.now() - last > 1000
	}`, nil, playwright.PageWaitForFunctionOptions{Timeout: playwright.Float(120000)})
	if err != nil {
		t.Fatalf("Scene did not settle: %v", err)
	}
}

// sceneFrames returns how many animation frames have drawn.
func sceneFrames(t *testing.T, page playwright.Page) int {
	t.Helper()
	return evalSceneInt(t, page, `() => globalThis.__sceneDraws.frames.length`)
}

// sceneFramesOver counts the animation frames drawn during the next ms
// milliseconds, timed inside the page.
func sceneFramesOver(t *testing.T, page playwright.Page, ms int) int {
	t.Helper()
	return evalSceneInt(t, page, `(ms) => {
		const start = globalThis.__sceneDraws.frames.length
		return new Promise((done) =>
			setTimeout(() => done(globalThis.__sceneDraws.frames.length - start), ms))
	}`, ms)
}

// evalSceneInt evaluates expr in the page and returns its number result.
func evalSceneInt(t *testing.T, page playwright.Page, expr string, arg ...any) int {
	t.Helper()
	n, err := page.Evaluate(expr, arg...)
	if err != nil {
		t.Fatal(err)
	}
	switch v := n.(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	t.Fatalf("page returned %T, not a number", n)
	return 0
}

// sceneFrameStats summarizes, as indented JSON, the intervals between frames
// drawn after the first'th frame.
func sceneFrameStats(t *testing.T, page playwright.Page, first int, browser string) string {
	t.Helper()
	raw, err := page.Evaluate(`([first, browser]) => {
		const s = globalThis.__sceneDraws.frames.slice(first)
		if (s.length < 3) return ''
		const gaps = []
		for (let i = 1; i < s.length; i++) gaps.push(s[i] - s[i - 1])
		gaps.sort((a, b) => a - b)
		const at = (q) => gaps[Math.floor(q * (gaps.length - 1))]
		return JSON.stringify({
			browser,
			frames: s.length,
			median_ms: at(0.5),
			p95_ms: at(0.95),
			max_ms: gaps[gaps.length - 1],
			duration_ms: s[s.length - 1] - s[0],
		}, null, 2)
	}`, []any{first, browser})
	if err != nil {
		t.Fatal(err)
	}
	stats, _ := raw.(string)
	if stats == "" {
		t.Fatal("orbit drew fewer than 3 frames")
	}
	return stats
}

// findRoomPin returns the center of the amber room pin in a PNG view, as
// fractions of the view's width and height, so it holds at any device scale.
func findRoomPin(t *testing.T, view []byte) (x, y float64, ok bool) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(view))
	if err != nil {
		t.Fatal(err)
	}
	var sx, sy, n float64
	b := img.Bounds()
	for py := b.Min.Y; py < b.Max.Y; py++ {
		for px := b.Min.X; px < b.Max.X; px++ {
			r, g, bl, _ := img.At(px, py).RGBA()
			if r>>8 > 220 && g>>8 > 130 && g>>8 < 200 && bl>>8 < 90 {
				sx, sy, n = sx+float64(px-b.Min.X), sy+float64(py-b.Min.Y), n+1
			}
		}
	}
	if n == 0 {
		return 0, 0, false
	}
	return (sx/n + 0.5) / float64(b.Dx()), (sy/n + 0.5) / float64(b.Dy()), true
}

// imageDistance is the mean absolute difference of two PNG captures' RGB
// channels, from 0 for equal images to 1.
func imageDistance(t *testing.T, a, b []byte) float64 {
	t.Helper()
	ia, err := png.Decode(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	ib, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r := ia.Bounds().Intersect(ib.Bounds())
	var sum, n float64
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			sum += pixelDistance(ia, ib, x, y)
			n += 3
		}
	}
	return sum / n / 0xffff
}

func pixelDistance(a, b image.Image, x, y int) float64 {
	ar, ag, ab, _ := a.At(x, y).RGBA()
	br, bg, bb, _ := b.At(x, y).RGBA()
	abs := func(p, q uint32) float64 {
		if p > q {
			return float64(p - q)
		}
		return float64(q - p)
	}
	return abs(ar, br) + abs(ag, bg) + abs(ab, bb)
}
