package plugin_host

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_access "github.com/s4wave/spacewave/db/unixfs/access"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// TestMissingPluginFilesFailsWithoutWaitingForCaller protects the worker startup
// path: exact manifest failure must settle even though no filesystem arrives.
func TestMissingPluginFilesFailsWithoutWaitingForCaller(t *testing.T) {
	// Bound the test with a three second timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Start a bus and build the tracker for a missing artifact.
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	root, err := hash.Sum(hash.RecommendedHashType, []byte("missing"))
	if err != nil {
		t.Fatal(err)
	}
	server := &PluginHostServer{b: b, pluginID: "caller"}
	run, tracker := server.newPluginHostServerFsTracker(plugin.PluginArtifactID("colors", root.MarshalString()))

	// The execution must fail without waiting for a caller.
	if err := run(ctx); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("missing plugin files: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("missing artifact waited for the caller timeout")
	}

	// The retained failure must stay available to later waiters.
	if _, err := tracker.resultPromiseCtr.Await(ctx); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("retained failure: %v", err)
	}
}

// TestPublishedPluginFilesServedWithoutLoad protects pinned asset reads of the
// current execution: its published files serve the root without a second
// execution, and withdrawing them ends the tracked execution.
func TestPublishedPluginFilesServedWithoutLoad(t *testing.T) {
	// Bound the test with a three second timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}

	// Publish the files of the current execution under the artifact ID.
	root, err := hash.Sum(hash.RecommendedHashType, []byte("current"))
	if err != nil {
		t.Fatal(err)
	}
	artifactID := plugin.PluginArtifactID("colors", root.MarshalString())
	assetsID := plugin.PluginAssetsFsId(artifactID)
	files := unixfs_access.NewController(le, b,
		controller.NewInfo("test/"+assetsID, controller.MustParseVersion("0.0.1"), "published plugin files"),
		[]string{assetsID}, func(context.Context, func()) (*unixfs.FSHandle, func(), error) {
			return nil, nil, errors.New("unused")
		})
	releaseFiles, err := b.AddController(ctx, files, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The tracker must publish its services without loading the plugin.
	server := &PluginHostServer{b: b, pluginID: "caller"}
	run, tracker := server.newPluginHostServerFsTracker(artifactID)
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	if _, err := tracker.resultPromiseCtr.Await(ctx); err != nil {
		t.Fatalf("published plugin files: %v", err)
	}

	// Withdrawing the published files must end the execution.
	releaseFiles()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "released") {
			t.Fatalf("withdrawn plugin files: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("tracker outlived the published plugin files")
	}
}

// TestPluginFilesCanceledWithExecution joins a blocked filesystem lookup when
// the load owner reports failure, including its cause and release callback.
func TestPluginFilesCanceledWithExecution(t *testing.T) {
	// Bound the test with a three second timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	b, _, err := core.NewCoreBus(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}

	// Start a blocked filesystem lookup tied to a cancellable lifetime.
	tracker := &pluginHostServerFsTracker{s: &PluginHostServer{b: b}}
	lifetime, fail := context.WithCancelCause(ctx)
	defer fail(context.Canceled)
	failure := errors.New("module startup failed")
	done := make(chan error, 1)
	released := make(chan struct{})
	started := make(chan struct{})
	go func() {
		access := tracker.accessFiles(lifetime, "missing-files")
		_, release, err := access(&startedContext{Context: ctx, started: started}, func() { close(released) })
		if release != nil {
			release()
		}
		done <- err
	}()

	// The lookup must fail with the lifetime's cause once it is bound.
	<-started
	fail(failure)
	select {
	case err := <-done:
		if !errors.Is(err, failure) {
			t.Fatalf("file lookup lost load failure: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("file lookup did not follow the execution lifetime")
	}

	// The release callback must run when the lifetime fails.
	select {
	case <-released:
	case <-ctx.Done():
		t.Fatal("cursor release was not reported")
	}
}

// TestPinnedPluginAssetsMountedWithoutExecution verifies that a pinned
// manifest root requests serveAssets-only mounting rather than full plugin
// execution when its assets are not already published on the bus.
func TestPinnedPluginAssetsMountedWithoutExecution(t *testing.T) {
	// Bound the test with a three second timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}

	// Capture the LoadPlugin directive issued by the tracker.
	captured := make(chan plugin.LoadPlugin, 1)
	probe := &captureLoadPluginController{captured: captured}
	releaseProbe, err := b.AddController(ctx, probe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseProbe()

	// Start a tracker for an unpublished pinned manifest root.
	root, err := hash.Sum(hash.RecommendedHashType, []byte("pinned-static"))
	if err != nil {
		t.Fatal(err)
	}
	artifactID := plugin.PluginArtifactID("spacewave-code", root.MarshalString())
	server := &PluginHostServer{b: b, pluginID: "caller"}
	run, _ := server.newPluginHostServerFsTracker(artifactID)
	go func() { _ = run(ctx) }()

	// Confirm the directive asks to mount assets only, not execute the plugin.
	select {
	case dir := <-captured:
		if !dir.LoadPluginServeAssets() {
			t.Fatal("expected ServeAssets=true for pinned manifest root")
		}
		if dir.LoadPluginManifestRoot() != root.MarshalString() {
			t.Fatalf("unexpected manifest root %q", dir.LoadPluginManifestRoot())
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for LoadPlugin directive")
	}
}

type captureLoadPluginController struct {
	captured chan plugin.LoadPlugin
}

func (c *captureLoadPluginController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/capture-load-plugin", controller.MustParseVersion("0.0.1"), "capture load plugin")
}

func (c *captureLoadPluginController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (c *captureLoadPluginController) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if dir, ok := di.GetDirective().(plugin.LoadPlugin); ok {
		select {
		case c.captured <- dir:
		default:
		}
	}
	return nil, nil
}

func (c *captureLoadPluginController) Close() error { return nil }

// startedContext closes started when the lookup first observes its context.
type startedContext struct {
	context.Context

	started chan struct{}
	once    sync.Once
}

func (c *startedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.started) })
	return c.Context.Done()
}
