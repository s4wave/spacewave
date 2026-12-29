//go:build linux && !tinygo

package forge_worker_runtime

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/net/peer"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	"github.com/s4wave/spacewave/os/devimage/devimagetest"
	os_devimage_publish "github.com/s4wave/spacewave/os/devimage/publish"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/sirupsen/logrus"
)

// TestDevImagePublish runs the Flowgraph that builds, signs and publishes a
// development image on a real Worker. A Sandbox root opened after each run must
// hold that run's image, an open root must keep its own, and an unchanged image
// must not build again.
func TestDevImagePublish(t *testing.T) {
	// Start a Worker that serves the image Steps with the fixtures' downloads.
	h := newWorkerHarnessWithOptions(t, workerHarnessOptions{timeout: 2 * time.Minute, memoryBytes: 1 << 30})
	images := map[string]*devimagetest.Fixture{"1": devimagetest.New(t, "1"), "2": devimagetest.New(t, "2")}
	current := images["1"]
	h.tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(h.tb.Bus))
	h.tb.StaticResolver.AddFactory(os_devimage_build.NewFetchFactory(current.Fetch))
	h.tb.StaticResolver.AddFactory(os_image_name.NewFactory())
	h.tb.StaticResolver.AddFactory(os_image_sign.NewFactory(h.tb.Bus))
	h.tb.StaticResolver.AddFactory(os_release_publish.NewFactory())
	stopWorker := h.startWorker(h.newAdmission("devimage"), make(chan *s4wave_device.ForgeWorkerDeclaration, 1))
	t.Cleanup(func() {
		if err := stopWorker(); !errors.Is(err, context.Canceled) {
			t.Errorf("Worker stop: %v", err)
		}
	})
	f := &flowgraphFixture{workerHarness: h, t: t}
	f.storeTree("os/dev-tools", devimagetest.Tools())

	// Publish a version and open the release as a Sandbox root.
	resolver := sandbox_reconciler.NewMountResolver(logrus.NewEntry(logrus.New()), h.tb.WorldState, h.workerPeerID)
	resolver.SetImageSigners([]peer.ID{h.workerPeerID})
	publish := func(run, version string) (string, unixfs.FSCursor) {
		// Start the run and wait for its last Step.
		*current = *images[version]
		publication := &os_devimage_publish.Publication{ReleaseKey: "os/dev", ToolsKey: "os/dev-tools", Lock: images[version].Lock}
		f.transact(func(ctx context.Context, ws world.WorldState) error {
			return publication.StartRun(ctx, ws, f.sender, run, harnessClusterKey, nil)
		})
		f.attachRun(run)
		f.waitTask(run, "publish", true)
		f.wait("release", func() bool {
			return f.readRun(run).GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
		})

		// Resolve the release as the Worker does for a Sandbox.
		mounts, err := resolver.ResolveMounts(f.ctx, &forge_sandbox.SandboxSpec{Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_OsRelease{OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/dev"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(mounts.Release)
		return f.waitTask(run, "build", true), mounts.Root
	}
	_, first := publish("flowgraph-run/dev-1", "1")
	requireVersion(t, first, "1")

	// Move the release. The root that was open keeps its image.
	secondTask, second := publish("flowgraph-run/dev-2", "2")
	requireVersion(t, second, "2")
	requireVersion(t, first, "1")

	// Publish the same image again, which reuses the build.
	thirdTask, third := publish("flowgraph-run/dev-3", "2")
	requireVersion(t, third, "2")
	if cached, err := forge_task.LookupTaskCached(f.ctx, f.tb.WorldState, thirdTask); err != nil || cached != secondTask {
		t.Errorf("third build reused %q, %v; want %q", cached, err, secondTask)
	}

	// The image's tree is an object of its own, which keeps its blocks.
	system, found, err := h.tb.WorldState.GetObject(f.ctx, "os/dev-system")
	world.ReleaseObjectState(system)
	if err != nil || !found {
		t.Errorf("system object found = %v, %v", found, err)
	}
}

// requireVersion checks the version, a link and the mode of an executable in the
// image at root.
func requireVersion(t *testing.T, root unixfs.FSCursor, want string) {
	// Borrow the root, which a handle would release with itself.
	t.Helper()
	proxy, err := root.GetProxyCursor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	handle, err := unixfs.NewFSHandle(proxy)
	if err != nil {
		t.Fatal(err)
	}
	image := unixfs_iofs.NewFS(t.Context(), handle)

	// Read a file and its properties.
	if data, err := fs.ReadFile(image, "usr/share/version"); err != nil || string(data) != want {
		t.Errorf("version = %q, %v, want %q", data, err, want)
	}
	if info, err := fs.Stat(image, "usr/bin/git"); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("git = %v, %v", info, err)
	}
	link, _, err := handle.LookupPath(t.Context(), "usr/local/bin/blood")
	if err != nil {
		t.Fatal(err)
	}
	defer link.Release()
	if parts, absolute, err := link.Readlink(t.Context(), ""); err != nil || !absolute || len(parts) != 3 {
		t.Errorf("blood link = %v, %v, %v", parts, absolute, err)
	}
}
