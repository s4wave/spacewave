//go:build !js

package bldr_project_controller

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	manifest_builder_controller "github.com/s4wave/spacewave/bldr/manifest/builder/controller"
	bldr_manifest_pack "github.com/s4wave/spacewave/bldr/manifest/pack"
	js_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler/js"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/bldr/testbed"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

const (
	graphPlatform = "desktop/linux/amd64"
	graphRemote   = "devtool"
)

// graphProject is a project whose manifests build from one text file each. The
// first word of <manifest>.txt is its content, and each further word names a
// manifest that the build resolves first. The content "broken" fails.
type graphProject struct {
	t      *testing.T
	source string
	conf   *bldr_project.ProjectConfig
	tb     *testbed.Testbed
	ctrl   *Controller
	stop   func()

	// mtx guards the fields below.
	mtx sync.Mutex
	// log lists the builds started and ended, in order.
	log []string
	// hold makes the next build of a manifest close it, then wait for its end.
	hold map[string]chan struct{}
}

// newGraphProject writes the files and declares their manifests.
func newGraphProject(t *testing.T, files map[string]string) *graphProject {
	// Give every manifest the same builder.
	t.Helper()
	g := &graphProject{t: t, source: t.TempDir(), hold: make(map[string]chan struct{})}
	g.conf = &bldr_project.ProjectConfig{Id: "graph", Manifests: make(map[string]*bldr_project.ManifestConfig)}
	for name, text := range files {
		g.conf.Manifests[name] = makeJSManifestConfig(t, nil)
		g.write(name, text)
	}

	// Open the World that keeps the results.
	log := logrus.New()
	log.SetLevel(logrus.PanicLevel)
	var err error
	g.tb, err = testbed.BuildTestbed(t.Context(), logrus.NewEntry(log))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.tb.Release)
	g.conf.Remotes = map[string]*bldr_project.RemoteConfig{graphRemote: {
		EngineId: g.tb.GetWorldEngineID(), ObjectKey: g.tb.GetPluginHostObjKey(), PeerId: g.tb.GetVolume().GetPeerID().String(),
	}}
	g.tb.AddFactory(manifest_builder_controller.NewFactory(g.tb.GetBus()))
	g.tb.AddFactory(bus.NewBusControllerFactory(
		g.tb.GetBus(), js_compiler.ConfigID, js_compiler.ConfigID,
		controller.MustParseVersion("0.0.1"), "test graph builder",
		func() *js_compiler.Config { return &js_compiler.Config{} },
		func(base *bus.BusController[*js_compiler.Config]) (*graphBuilder, error) {
			return &graphBuilder{BusController: base, g: g}, nil
		},
	))
	return g
}

// start runs a new project controller on the World.
func (g *graphProject) start(watch bool) {
	g.t.Helper()
	conf := NewConfig(g.source, g.source, g.conf, watch, false)
	conf.FetchManifestRemote = graphRemote
	g.ctrl = NewController(g.tb.GetLogger(), g.tb.GetBus(), conf)
	stop, err := g.tb.AddController(g.t.Context(), g.ctrl, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	g.stop = sync.OnceFunc(stop)
	g.t.Cleanup(g.stop)
}

// write replaces the file of a manifest in one step.
func (g *graphProject) write(name, text string) {
	g.t.Helper()
	tmp := filepath.Join(g.t.TempDir(), name)
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
	settled := time.Now().Add(-time.Minute)
	if err := os.Chtimes(tmp, settled, settled); err != nil {
		g.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(g.source, name+".txt")); err != nil {
		g.t.Fatal(err)
	}
}

// read returns the words of a manifest's file, and the files it and all of its
// dependencies are built from.
func (g *graphProject) read(name string) (words, files []string, err error) {
	data, err := os.ReadFile(filepath.Join(g.source, name+".txt"))
	if err != nil {
		return nil, nil, err
	}
	words, files = strings.Fields(string(data)), []string{name + ".txt"}
	for _, dep := range words[1:] {
		_, depFiles, err := g.read(dep)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, depFiles...)
	}
	slices.Sort(files)
	return words, slices.Compact(files), nil
}

// record appends to the log.
func (g *graphProject) record(event string) {
	g.mtx.Lock()
	g.log = append(g.log, event)
	g.mtx.Unlock()
}

// takeLog returns the log and clears it.
func (g *graphProject) takeLog() []string {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	log := g.log
	g.log = nil
	return log
}

// holdNext makes the next build of name wait until it is canceled, and returns
// a channel that closes once it waits.
func (g *graphProject) holdNext(name string) <-chan struct{} {
	held := make(chan struct{})
	g.mtx.Lock()
	g.hold[name] = held
	g.mtx.Unlock()
	return held
}

// builderConf names a build of one manifest.
func (g *graphProject) builderConf(name string) *ManifestBuilderConfig {
	return NewManifestBuilderConfig(name, string(bldr_manifest.BuildType_DEV), graphPlatform, graphRemote)
}

// waitReleased waits until no build and no remote is retained.
func (g *graphProject) waitReleased() {
	g.t.Helper()
	for range 500 {
		if len(g.ctrl.manifestBuilders.GetKeys()) == 0 && len(g.ctrl.remotes.GetKeys()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	g.t.Fatalf("still retained: %d builds, remotes %v", len(g.ctrl.manifestBuilders.GetKeys()), g.ctrl.remotes.GetKeys())
}

// graphBuilder builds the manifests of a graphProject.
type graphBuilder struct {
	*bus.BusController[*js_compiler.Config]
	g *graphProject
}

// Execute does nothing.
func (b *graphBuilder) Execute(context.Context) error { return nil }

// SupportsStartupManifestCache allows reusing results.
func (b *graphBuilder) SupportsStartupManifestCache() bool { return true }

// GetSupportedPlatforms supports every platform.
func (b *graphBuilder) GetSupportedPlatforms() []string { return nil }

// BuildManifest resolves the dependencies, then commits a manifest that says
// what it was built from.
func (b *graphBuilder) BuildManifest(
	ctx context.Context,
	args *bldr_manifest_builder.BuildManifestArgs,
	_ bldr_manifest_builder.BuildManifestHost,
) (_ *bldr_manifest_builder.BuilderResult, err error) {
	// Record the start and the end.
	conf := args.GetBuilderConfig()
	meta := conf.GetManifestMeta().CloneVT()
	name := meta.GetManifestId()
	b.g.record("start " + name)
	defer func() {
		switch {
		case ctx.Err() != nil:
			b.g.record("canceled " + name)
		case err != nil:
			b.g.record("failed " + name)
		default:
			b.g.record("built " + name)
		}
	}()

	// Wait if the test holds this build.
	b.g.mtx.Lock()
	held := b.g.hold[name]
	delete(b.g.hold, name)
	b.g.mtx.Unlock()
	if held != nil {
		close(held)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	// Read the content and resolve the dependencies in parallel.
	words, inputs, err := b.g.read(name)
	if err != nil {
		return nil, err
	}
	deps := make([]error, len(words))
	var wg sync.WaitGroup
	for i, dep := range words[1:] {
		wg.Go(func() {
			_, deps[i] = bldr_manifest_pack.ResolveManifestTuple(ctx, b.g.tb.GetBus(), &bldr_manifest_pack.ManifestTuple{
				ManifestId: dep, PlatformId: meta.GetPlatformId(), ObjectKey: dep, LinkObjectKeys: []string{name},
			}, meta.GetBuildType())
		})
	}
	wg.Wait()
	for _, err := range deps {
		if err != nil {
			return nil, err
		}
	}
	if words[0] == "broken" {
		return nil, errors.Errorf("%s is broken", name)
	}

	// Commit the manifest with an entrypoint named after the content.
	distDir := filepath.Join(conf.GetWorkingPath(), "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(distDir, words[0]), nil, 0o755); err != nil {
		return nil, err
	}
	manifest, ref, err := conf.CommitManifestWithPaths(ctx, b.GetLogger(), b.g.tb.GetWorldState(), meta, words[0], distDir, "")
	if err != nil {
		return nil, err
	}

	// Only this manifest's own file wakes a watching build. The files of what it
	// was built from count when its result is reused.
	files := bldr_manifest_builder.NewInputManifest(inputs, nil)
	for _, file := range files.GetFiles() {
		file.StartupOnly = file.GetPath() != name+".txt"
	}
	return bldr_manifest_builder.NewBuilderResult(manifest, ref, files), nil
}

// diamond is an app over two libraries that share a base.
func diamond() map[string]string {
	return map[string]string{"app": "app1 left right", "left": "left1 base", "right": "right1 base", "base": "base1"}
}

// counts counts each event of the log.
func counts(log []string) map[string]int {
	out := make(map[string]int)
	for _, event := range log {
		out[event]++
	}
	return out
}

// built is what one observer of a build got.
type built struct {
	refs    []*bldr_manifest.ManifestRef
	release func()
	err     error
}

// build builds and retains the named manifests for one observer.
func (g *graphProject) build(ctx context.Context, names ...string) <-chan built {
	out := make(chan built, 1)
	confs := make([]*ManifestBuilderConfig, len(names))
	for i, name := range names {
		confs[i] = g.builderConf(name)
	}
	go func() {
		refs, _, release, err := g.ctrl.BuildAndRetainManifestBuilderConfigs(ctx, confs)
		out <- built{refs, release, err}
	}()
	return out
}

// wait returns what the observer got, and fails if it still waits.
func (g *graphProject) wait(out <-chan built) built {
	g.t.Helper()
	select {
	case got := <-out:
		return got
	case <-time.After(10 * time.Second):
		g.t.Fatalf("the observer still waits: %v", g.takeLog())
		return built{}
	}
}

// TestDiamondBuildsOnce builds a target with a diamond dependency for two
// observers. The shared base builds once and before what needs it, and the last
// observer to leave releases every build, also after an error, a cancel, or the
// end of the controller.
func TestDiamondBuildsOnce(t *testing.T) {
	g := newGraphProject(t, diamond())
	g.start(false)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Build for both observers.
	one, two := g.wait(g.build(ctx, "app")), g.wait(g.build(ctx, "base", "app"))
	if one.err != nil || two.err != nil {
		t.Fatalf("%+v", one.err)
	}
	if !one.refs[0].EqualVT(two.refs[1]) || two.refs[0].GetMeta().GetManifestId() != "base" {
		t.Fatalf("observers got %v and %v", one.refs, two.refs)
	}

	// Check the order.
	log := g.takeLog()
	for name := range diamond() {
		if n := counts(log)["start "+name]; n != 1 {
			t.Errorf("%s built %d times: %v", name, n, log)
		}
	}
	for _, order := range [][2]string{{"base", "left"}, {"base", "right"}, {"left", "app"}, {"right", "app"}} {
		if slices.Index(log, "built "+order[0]) > slices.Index(log, "built "+order[1]) {
			t.Errorf("%s ended after %s: %v", order[0], order[1], log)
		}
	}
	one.release()
	if n := len(g.ctrl.manifestBuilders.GetKeys()); n == 0 {
		t.Error("the first observer released the builds of the second")
	}
	two.release()
	g.waitReleased()

	// Fail the base for both observers.
	g.write("base", "broken")
	oneCh, twoCh := g.build(ctx, "app"), g.build(ctx, "app")
	for _, got := range []built{g.wait(oneCh), g.wait(twoCh)} {
		if got.err == nil || !strings.Contains(got.err.Error(), "base is broken") {
			t.Errorf("error = %v, want the broken base", got.err)
		}
	}
	g.waitReleased()

	// Cancel one observer while the base builds, then the other.
	g.write("base", "base2")
	held := g.holdNext("base")
	oneCtx, oneCancel := context.WithCancel(ctx)
	twoCtx, twoCancel := context.WithCancel(ctx)
	oneCh, twoCh = g.build(oneCtx, "app"), g.build(twoCtx, "app")
	<-held
	oneCancel()
	if got := g.wait(oneCh); got.err != context.Canceled {
		t.Errorf("canceled observer got %v", got.err)
	}
	if n := len(g.ctrl.manifestBuilders.GetKeys()); n == 0 {
		t.Error("the canceled observer released the builds of the other")
	}
	twoCancel()
	if got := g.wait(twoCh); got.err != context.Canceled {
		t.Errorf("canceled observer got %v", got.err)
	}
	g.waitReleased()
}

// TestDiamondBreakAndCorrect watches a target with a diamond dependency for two
// observers, breaks an input, and corrects it. Each observer sees every state in
// order, also after the other left, and the last one releases every build.
func TestDiamondBreakAndCorrect(t *testing.T) {
	// Watch a target whose shared base is broken.
	files := diamond()
	files["base"] = "broken"
	g := newGraphProject(t, files)
	g.start(true)
	observe := func() (func(want string), func()) {
		ref, err := g.ctrl.AddManifestBuilderRef(g.builderConf("app"))
		if err != nil {
			t.Fatal(err)
		}
		results := ref.GetResultPromiseContainer()
		return func(want string) {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			var last string
			for {
				prom, changed := results.GetPromise()
				if prom != nil {
					result, err := prom.AwaitWithCancelCh(ctx, changed)
					switch {
					case err != nil && ctx.Err() == nil:
						last = err.Error()
					case result != nil:
						last = result.GetBuilderResult().GetManifest().GetEntrypoint()
					}
					if strings.Contains(last, want) {
						return
					}
				}
				select {
				case <-changed:
				case <-ctx.Done():
					t.Fatalf("observer got %q last, want %q: %v", last, want, g.takeLog())
				}
			}
		}, ref.Release
	}
	oneSees, oneLeaves := observe()
	twoSees, twoLeaves := observe()
	oneSees("base is broken")
	twoSees("base is broken")

	// Correct the base, then break and correct the target itself.
	g.write("base", "base2")
	oneSees("app1")
	twoSees("app1")
	g.write("app", "broken left right")
	oneSees("app is broken")
	twoSees("app is broken")
	oneLeaves()
	g.write("app", "app2 left right")
	twoSees("app2")
	twoLeaves()
	g.waitReleased()

	// The base always ended before what needs it.
	log := g.takeLog()
	if slices.Index(log, "built base") > slices.Index(log, "built left") || slices.Index(log, "built right") > slices.Index(log, "built app") {
		t.Errorf("builds out of order: %v", log)
	}
}

// TestWarmDiamondBuildCounts builds a target with a diamond dependency again in a
// new controller. An unchanged target expands and builds nothing below it, and a
// change expands what it reaches and builds only what it invalidated.
func TestWarmDiamondBuildCounts(t *testing.T) {
	// Build once with an empty cache, then after each change.
	g := newGraphProject(t, diamond())
	for _, step := range []struct {
		name, file, text   string
		expansions, builds int
	}{
		{name: "cold", expansions: 4, builds: 4},
		{name: "warm", expansions: 1, builds: 0},
		{name: "base changed", file: "base", text: "base2", expansions: 4, builds: 4},
		{name: "left changed", file: "left", text: "left2 base", expansions: 4, builds: 2},
		{name: "app changed", file: "app", text: "app2 left right", expansions: 3, builds: 1},
		{name: "warm again", expansions: 1, builds: 0},
	} {
		// Build with a new controller and count what it started.
		if step.file != "" {
			g.write(step.file, step.text)
		}
		g.start(false)
		sink := &expansionSink{seen: make(map[string]struct{})}
		g.ctrl.SetManifestBuilderStatusSink(sink)
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got := g.wait(g.build(t.Context(), "app"))
		runtime.ReadMemStats(&after)
		if got.err != nil {
			t.Fatal(got.err)
		}
		builds := 0
		for event, n := range counts(g.takeLog()) {
			if strings.HasPrefix(event, "start ") {
				builds += n
			}
		}
		n := sink.count()
		if n != step.expansions || builds != step.builds {
			t.Errorf("%s: %d expansions and %d builds, want %d and %d", step.name, n, builds, step.expansions, step.builds)
		}

		// What was expanded stays retained for a while, and nothing once released.
		held, directives := len(g.ctrl.manifestBuilders.GetKeys()), g.directives()
		if held < 1 || held > step.expansions {
			t.Errorf("%s: %d builds retained, want at most %d", step.name, held, step.expansions)
		}
		t.Logf("%s: %d expansions, %d builds, %d retained builds, %d retained directives, %d allocations, %d KiB",
			step.name, n, builds, held, directives, after.Mallocs-before.Mallocs, (after.TotalAlloc-before.TotalAlloc)/1024)
		got.release()
		g.waitReleased()
		g.stop()
		for range 500 {
			if g.directives() == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n := g.directives(); n != 0 {
			t.Errorf("%s: %d directives remain", step.name, n)
		}
	}
}

// directives counts the directives on the bus that serve builds.
func (g *graphProject) directives() int {
	n := 0
	for _, instance := range g.tb.GetBus().GetDirectives() {
		ident := instance.GetDirectiveIdent()
		if strings.Contains(ident, "anifest") || strings.Contains(ident, js_compiler.ConfigID) {
			n++
		}
	}
	return n
}

// expansionSink records the manifests that a controller resolved a build of.
type expansionSink struct {
	mtx  sync.Mutex
	seen map[string]struct{}
}

// SetManifestBuilderStatus records the manifest. A status may repeat.
func (s *expansionSink) SetManifestBuilderStatus(status ManifestBuilderStatus) {
	s.mtx.Lock()
	s.seen[status.ManifestID] = struct{}{}
	s.mtx.Unlock()
}

// count returns how many manifests were resolved.
func (s *expansionSink) count() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return len(s.seen)
}

// TestPublishFailureReleasesRemote publishes to a remote that refuses writes.
func TestPublishFailureReleasesRemote(t *testing.T) {
	// Build the manifest to publish.
	g := newGraphProject(t, map[string]string{"app": "app1"})
	remote := g.conf.Remotes[graphRemote].CloneVT()
	remote.EngineId, remote.ObjectKey = "refusing", "store"
	g.conf.Remotes["refusing"] = remote
	g.conf.Publish = map[string]*bldr_project.PublishConfig{"release": {Manifests: []string{"app"}, Remotes: []string{"refusing"}}}
	g.start(false)
	stop, err := g.tb.AddController(t.Context(), world.NewEngineController("refusing", &refusingEngine{Engine: g.tb.GetWorldEngine()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	app := g.wait(g.build(t.Context(), "app"))
	if app.err != nil {
		t.Fatal(app.err)
	}
	app.release()

	// Fail to publish it.
	if err := g.ctrl.PublishTargets(t.Context(), graphRemote, []string{"release"}, bldr_manifest.BuildType_DEV); !errors.Is(err, errRefused) {
		t.Fatalf("error = %v, want the refused write", err)
	}
	g.waitReleased()
}

// errRefused is what a refusingEngine returns.
var errRefused = errors.New("writes are refused")

// refusingEngine refuses to write.
type refusingEngine struct {
	world.Engine
}

// NewTransaction opens transactions for reading only.
func (e *refusingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if write {
		return nil, errRefused
	}
	return e.Engine.NewTransaction(ctx, write)
}

// TestWaitingBuildsEnd ends builds before they reach their builder. Every
// observer must get the error instead of waiting on.
func TestWaitingBuildsEnd(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(g *graphProject) (left *ManifestBuilderConfig, end func())
	}{
		{"cycle", "cycle", func(g *graphProject) (*ManifestBuilderConfig, func()) {
			g.conf.Manifests["left"] = makeJSManifestConfig(t, []*bldr_web_bundler.WebPkgRefConfig{{Id: "@pkg/left"}, {Id: "@pkg/right", Exclude: true}})
			g.conf.Manifests["right"] = makeJSManifestConfig(t, []*bldr_web_bundler.WebPkgRefConfig{{Id: "@pkg/right"}, {Id: "@pkg/left", Exclude: true}})
			return g.builderConf("left"), func() {}
		}},
		{"platform", "does not support platform", func(g *graphProject) (*ManifestBuilderConfig, func()) {
			g.conf.Manifests["left"].PlatformIds = []string{"web/js/wasm"}
			return g.builderConf("left"), func() {}
		}},
		{"closed", errControllerClosed.Error(), func(g *graphProject) (*ManifestBuilderConfig, func()) {
			held := g.holdNext("base")
			return g.builderConf("left"), func() { <-held; g.stop() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGraphProject(t, diamond())
			conf, end := tc.setup(g)
			g.start(false)
			var refs []*ManifestBuilderRef
			for range 2 {
				ref, err := g.ctrl.AddManifestBuilderRef(conf)
				if err != nil {
					t.Fatal(err)
				}
				refs = append(refs, ref)
			}
			end()
			for _, ref := range refs {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				_, err := ref.GetResultPromiseContainer().Await(ctx)
				if ctx.Err() != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("observer got %v, want %q", err, tc.want)
				}
				cancel()
				ref.Release()
			}
			g.waitReleased()
		})
	}
}

// TestOverlappingTargetsBuildOnce builds two targets that share a manifest and a
// platform, beside a platform only one of them has.
func TestOverlappingTargetsBuildOnce(t *testing.T) {
	// Build both targets.
	const other = "web/js/wasm"
	g := newGraphProject(t, map[string]string{"app": "app1"})
	g.conf.Build = map[string]*bldr_project.BuildConfig{
		"desktop": {Manifests: []string{"app"}, PlatformIds: []string{graphPlatform}},
		"all":     {Manifests: []string{"app"}, PlatformIds: []string{graphPlatform, other}},
	}
	sink := &buildTargetSink{targets: make(map[string][]string)}
	g.start(false)
	g.ctrl.SetManifestBuilderStatusSink(sink)
	var held []*ManifestBuilderConfig
	if err := g.ctrl.BuildTargets(t.Context(), graphRemote, []string{"desktop", "all"}, bldr_manifest.BuildType_DEV, nil, nil, 0, func(_ context.Context, built []*ManifestBuilderConfig) error {
		held = built
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Expect one build for each platform, credited to its targets.
	if n := counts(g.takeLog())["start app"]; n != 2 || len(held) != 3 {
		t.Fatalf("%d builds and %d held, want 2 and 3", n, len(held))
	}
	sink.mtx.Lock()
	if got := sink.targets[graphPlatform]; !slices.Equal(got, []string{"desktop", "all"}) {
		t.Errorf("%s serves %v", graphPlatform, got)
	}
	if got := sink.targets[other]; !slices.Equal(got, []string{"all"}) {
		t.Errorf("%s serves %v", other, got)
	}
	sink.mtx.Unlock()
	g.waitReleased()
}

// buildTargetSink records the targets that the build of each platform serves.
type buildTargetSink struct {
	mtx     sync.Mutex
	targets map[string][]string
}

// SetManifestBuilderStatus records the targets.
func (s *buildTargetSink) SetManifestBuilderStatus(status ManifestBuilderStatus) {
	s.mtx.Lock()
	s.targets[status.PlatformID] = status.BuildTargetIDs
	s.mtx.Unlock()
}

// TestConfigUpdateRestartsChangedBuilds changes the project configuration under
// a build with an override. Only a change to its inputs, here the manifest that
// provides a web package it uses, may restart it.
func TestConfigUpdateRestartsChangedBuilds(t *testing.T) {
	// Build the app, which takes a package from left.
	shared := []*bldr_web_bundler.WebPkgRefConfig{{Id: "@pkg/shared"}}
	g := newGraphProject(t, map[string]string{"app": "app1", "left": "left1", "right": "right1"})
	g.conf.Manifests["app"] = makeJSManifestConfig(t, []*bldr_web_bundler.WebPkgRefConfig{{Id: "@pkg/shared", Exclude: true}})
	g.conf.Manifests["left"] = makeJSManifestConfig(t, shared)
	g.start(true)
	conf := g.builderConf("app")
	conf.BuilderConfigOverride = g.conf.Manifests["app"].GetBuilder().CloneVT()
	conf.BuilderConfigOverride.Rev = 7
	ref, err := g.ctrl.AddManifestBuilderRef(conf)
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	deps := func() []string {
		t.Helper()
		result, err := ref.GetResultPromiseContainer().Await(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return result.GetBuilderResult().GetManifest().GetDeps()
	}
	if got := deps(); !slices.Equal(got, []string{"left"}) {
		t.Fatalf("deps = %v, want left", got)
	}

	// Change a manifest that the app does not use.
	_, changed := ref.GetResultPromiseContainer().GetPromise()
	next := g.conf.CloneVT()
	next.Manifests["right"].Description = "changed"
	if err := g.ctrl.UpdateProjectConfig(next); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
		t.Error("an unrelated change restarted the build")
	case <-time.After(300 * time.Millisecond):
	}

	// Let right provide the package.
	_, changed = ref.GetResultPromiseContainer().GetPromise()
	next = next.CloneVT()
	next.Manifests["left"], next.Manifests["right"] = makeJSManifestConfig(t, nil), makeJSManifestConfig(t, shared)
	if err := g.ctrl.UpdateProjectConfig(next); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("the build kept its old provider")
	}
	if got := deps(); !slices.Equal(got, []string{"right"}) {
		t.Fatalf("deps = %v, want right", got)
	}
}
