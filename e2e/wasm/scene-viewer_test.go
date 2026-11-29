//go:build !skip_e2e && !js

package wasm

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	playwright "github.com/mxschmitt/playwright-go"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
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

// sceneNoWebGL makes the page a browser without WebGL 2.
const sceneNoWebGL = `(() => {
	const get = HTMLCanvasElement.prototype.getContext
	HTMLCanvasElement.prototype.getContext = function (kind, ...rest) {
		return kind === 'webgl2' ? null : get.call(this, kind, ...rest)
	}
})()`

// TestSceneOpensRoomSplat adds the Scenes plugin to a Space, creates a Scene,
// points it at a room splat stored in the Space, orbits it and reloads. It
// captures each SceneViewer.tla state, checks that an idle Scene draws no
// frames, and logs frame time while orbiting.
//
// SPACEWAVE_SCENE_SPLAT names a splat GLB with KHR_gaussian_splatting, and
// SPACEWAVE_SCENE_EVIDENCE the directory for captures and measurements.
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
	seedSceneFiles(t, ctx, mounted.eng, sender, map[string][]byte{
		"room.glb":   splat,
		"broken.glb": []byte("not a glTF file"),
	})
	if err := h.SettleProjectManifest("spacewave-scene"); err != nil {
		t.Fatal(err)
	}
	hooks := []string{sceneDrawHook}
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
	reloaded := view("6-reloaded")
	d := imageDistance(t, orbited, reloaded)
	t.Logf("view distance after reload: %.4f, orbit moved it %.4f", d, imageDistance(t, before, orbited))
	if d > 0.01 {
		t.Fatalf("reload changed the view (distance %.4f)", d)
	}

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

	// Deleting the Scene shows the object viewer's not-found state. The
	// reloads closed the page's resource connection, so connect and mount the
	// Space again.
	mounted.Release()
	if err := sess.ConnectResources(ctx); err != nil {
		t.Fatal(err)
	}
	mounted = sess.mountForgeSpace(ctx, t, scenario.sessionIndex, scenario.spaceID)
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

// seedSceneFiles stores the files in a UnixFS object named splats.
func seedSceneFiles(t *testing.T, ctx context.Context, engine world.Engine, sender peer.ID, files map[string][]byte) {
	t.Helper()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	const key = "splats"
	now := time.Now()
	if _, _, err := unixfs_world.FsInit(ctx, tx, sender, key, unixfs_world.FSType_FSType_FS_NODE, nil, false, now); err != nil {
		t.Fatal(err)
	}
	object, err := world.MustGetObject(ctx, tx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(object)
	for name, data := range files {
		_, _, err := unixfs_world.FsMknodWithContent(ctx, tx, object, sender, unixfs_world.FSType_FSType_FS_NODE,
			[]string{name}, unixfs.NewFSCursorNodeType_File(), int64(len(data)), bytes.NewReader(data), 0o644, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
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
