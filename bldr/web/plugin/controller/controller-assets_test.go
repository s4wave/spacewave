package bldr_web_plugin_controller

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/go-git/go-billy/v6/memfs"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
	web_view "github.com/s4wave/spacewave/bldr/web/view"
	web_view_handler "github.com/s4wave/spacewave/bldr/web/view/handler"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// pinnedFiles serves one assets filesystem and counts the open handles.
type pinnedFiles struct {
	// fsID is the only filesystem served.
	fsID string
	// held counts the handles opened on fsID and not yet released.
	held atomic.Int32
	// released receives a signal when a handle on fsID is released.
	released chan struct{}
}

// GetControllerInfo returns information about the controller.
func (f *pinnedFiles) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/pinned-files", Version, "pinned files")
}

// Execute waits for the context to end.
func (f *pinnedFiles) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// HandleDirective resolves AccessUnixFS for fsID with a counting access func.
func (f *pinnedFiles) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	access, ok := inst.GetDirective().(unixfs_access.AccessUnixFS)
	if !ok || access.AccessUnixFSID() != f.fsID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]unixfs_access.AccessUnixFSValue{
		func(context.Context, func()) (*unixfs.FSHandle, func(), error) {
			files, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(memfs.New(), ""))
			if err != nil {
				return nil, nil, err
			}
			f.held.Add(1)
			return files, func() {
				files.Release()
				f.held.Add(-1)
				f.released <- struct{}{}
			}, nil
		},
	}), nil)
}

// Close releases the controller.
func (f *pinnedFiles) Close() error {
	return nil
}

// loadRecorder records the LoadPlugin directives added to the bus.
type loadRecorder struct {
	// loads receives each LoadPlugin directive.
	loads chan bldr_plugin.LoadPlugin
}

// GetControllerInfo returns information about the controller.
func (r *loadRecorder) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/load-recorder", Version, "load recorder")
}

// Execute waits for the context to end.
func (r *loadRecorder) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// HandleDirective records LoadPlugin and resolves nothing.
func (r *loadRecorder) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	if load, ok := inst.GetDirective().(bldr_plugin.LoadPlugin); ok {
		r.loads <- load
	}
	return nil, nil
}

// Close releases the controller.
func (r *loadRecorder) Close() error {
	return nil
}

// mountScheduler stands in for the plugin scheduler: it resolves AccessUnixFS
// for pinned plugin files with the host's PluginFilesResolver and mounts
// files, publishing them once publish closes.
type mountScheduler struct {
	// PluginHostScheduler is nil: the resolver calls only AddAssetsPluginReference.
	plugin_host.PluginHostScheduler
	// b is the bus the mounted files are published on.
	b bus.Bus
	// files are the mounted files.
	files *pinnedFiles
	// publish closes to let a mount publish its files.
	publish chan struct{}
	// mounts receives the manifest root of each mount.
	mounts chan string
	// unmounted receives a signal when a mount is released.
	unmounted chan struct{}
}

// mountRef reports the load state of one mount.
type mountRef struct {
	// RunningPluginRef is nil: the resolver reads only the load state.
	bldr_plugin.RunningPluginRef
	// state carries the mounted manifest root once the files are published.
	state *ccontainer.CContainer[bldr_plugin.PluginLoadState]
}

// GetPluginLoadStateCtr returns the mount's load state.
func (r *mountRef) GetPluginLoadStateCtr() ccontainer.Watchable[bldr_plugin.PluginLoadState] {
	return r.state
}

// GetControllerInfo returns information about the controller.
func (s *mountScheduler) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/mount-scheduler", Version, "mount scheduler")
}

// Execute waits for the context to end.
func (s *mountScheduler) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// HandleDirective mounts the pinned plugin files an AccessUnixFS names.
func (s *mountScheduler) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	access, ok := inst.GetDirective().(unixfs_access.AccessUnixFS)
	if !ok {
		return nil, nil
	}
	res := plugin_host.ResolveAccessPluginFiles(s, access, "")
	if res == nil {
		return nil, nil
	}
	return directive.R(res, nil)
}

// AddAssetsPluginReference mounts the files of manifestRoot until the release.
func (s *mountScheduler) AddAssetsPluginReference(pluginID, instanceKey, manifestRoot string) (bldr_plugin.RunningPluginRef, func()) {
	// Report the mount before its files are published.
	s.mounts <- manifestRoot
	ref := &mountRef{state: ccontainer.NewCContainer(bldr_plugin.NewPluginLoadState(nil, bldr_plugin.InitialCapabilityRegistrationPending))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	// Publish the files once allowed, until the release.
	go func() {
		defer close(done)
		select {
		case <-s.publish:
		case <-ctx.Done():
			return
		}
		release, err := s.b.AddController(ctx, s.files, nil)
		if err != nil {
			return
		}
		ref.state.SetValue(ref.state.GetValue().WithManifestRoot(manifestRoot))
		<-ctx.Done()
		release()
	}()
	return ref, func() {
		cancel()
		<-done
		s.unmounted <- struct{}{}
	}
}

// Close releases the controller.
func (s *mountScheduler) Close() error {
	return nil
}

// TestBindHandlerAssetsHoldsPinnedFiles checks that the plugin files selected
// by handler URLs stay open until release, once per manifest, while unpinned
// URLs open nothing, and that the binding mounts the exact manifest beside the
// execution that publishes its files, so a fetch in the instant that execution
// ends waits for the mount instead of missing the files.
func TestBindHandlerAssetsHoldsPinnedFiles(t *testing.T) {
	// Run a real bus.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	// Serve one pinned assets filesystem on it from an execution.
	root, err := hash.Sum(hash.RecommendedHashType, []byte("release"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := bldr_plugin.PluginArtifactID("spacewave-app", root.MarshalString())
	fsID := bldr_plugin.PluginAssetsFsId(artifact)
	files := &pinnedFiles{fsID: fsID, released: make(chan struct{}, 1)}
	releaseFiles, err := b.AddController(ctx, files, nil)
	if err != nil {
		t.Fatal(err)
	}
	loads := &loadRecorder{loads: make(chan bldr_plugin.LoadPlugin, 4)}
	releaseLoads, err := b.AddController(ctx, loads, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLoads()

	// Mount the same files on demand, holding their publication back.
	mounts := &mountScheduler{
		b:         b,
		files:     &pinnedFiles{fsID: fsID, released: make(chan struct{}, 1)},
		publish:   make(chan struct{}),
		mounts:    make(chan string, 4),
		unmounted: make(chan struct{}, 4),
	}
	releaseMounts, err := b.AddController(ctx, mounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseMounts()

	// Publish the pinned entry, its package prefix, and its stylesheet, with
	// an unpinned package that must not be requested.
	prefix := bldr_plugin.PluginAssetsHttpPrefix + artifact
	handlers := &web_view_handler.WebViewHandlersConfig{Handlers: []*web_view_handler.WebViewHandlerConfig{
		{Handler: &web_view_handler.WebViewHandlerConfig_SetRenderMode{SetRenderMode: &web_view.SetRenderModeRequest{
			ScriptPath: prefix + "/v/b/fe/app/App.mjs?bldr_content=1",
			WebPkgPaths: map[string]string{
				"react": prefix + "/bldr-web-pkgs/react/",
				"other": bldr_plugin.PluginAssetsHttpPrefix + "spacewave-web/bldr-web-pkgs/other/",
			},
		}}},
		{Handler: &web_view_handler.WebViewHandlerConfig_SetHtmlLinks{SetHtmlLinks: &web_view.SetHtmlLinksRequest{
			SetLinks: map[string]*web_view.HtmlLink{"app.css": {Href: prefix + "/v/b/fe/app.css", Rel: "stylesheet"}},
		}}},
	}}

	// Bind the URLs and check one handle holds the execution's files.
	release, err := NewController(le, b, nil).bindHandlerAssets(ctx, handlers)
	if err != nil {
		t.Fatal(err)
	}
	if held := files.held.Load(); held != 1 {
		t.Fatalf("held %d pinned filesystems, want 1", held)
	}

	// The binding mounts the exact manifest before the execution ends.
	select {
	case mounted := <-mounts.mounts:
		if mounted != root.MarshalString() {
			t.Fatalf("mounted %q, want the pinned root", mounted)
		}
	case <-ctx.Done():
		t.Fatal("the pinned files were not mounted while their execution published them")
	}

	// End the execution and fetch in the same instant, as a document's
	// request does, before the mount first publishes.
	releaseFiles()
	fetched := make(chan unixfs_access.AccessUnixFSValue, 1)
	go func() {
		val, ref, err := unixfs_access.ExAccessUnixFS(ctx, b, fsID, true, nil)
		if err != nil {
			t.Error(err)
		}
		if ref != nil {
			defer ref.Release()
		}
		fetched <- val
	}()

	// The fetch waits for the mount and reads its files.
	close(mounts.publish)
	val := <-fetched
	if val == nil {
		t.Fatal("the fetch missed the files between the execution and the mount")
	}
	handle, releaseHandle, err := val(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handle.GetNodeType(ctx); err != nil {
		t.Fatal(err)
	}
	if held := mounts.files.held.Load(); held != 1 {
		t.Fatalf("fetch held %d mounted filesystems, want 1", held)
	}
	releaseHandle()

	// Nothing ran the plugin.
	select {
	case load := <-loads.loads:
		t.Fatalf("loaded %s to serve its files", load.LoadPluginID())
	default:
	}

	// Releasing the binding closes its handle and the mount.
	release()
	select {
	case <-files.released:
	case <-ctx.Done():
		t.Fatal("pinned files stayed open after release")
	}
	select {
	case <-mounts.unmounted:
	case <-ctx.Done():
		t.Fatal("the mount outlived the binding")
	}
}
