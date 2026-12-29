//go:build linux && !tinygo

package forge_worker_runtime

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	git_world "github.com/s4wave/spacewave/db/git/world"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/net/peer"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	os_devimage_publish "github.com/s4wave/spacewave/os/devimage/publish"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_sandbox_devcache "github.com/s4wave/spacewave/sdk/sandbox/devcache"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// The packages of the live Workdir. Go, Bun and Cargo each depend on one small
// package, which only the cache fill can download.
var liveWorkdir = fstest.MapFS{
	"go.mod":  {Data: []byte("module example.com/app\n\ngo 1.27\n\nrequire github.com/pkg/errors v0.9.1\n")},
	"go.sum":  {Data: []byte("github.com/pkg/errors v0.9.1 h1:FEBLx1zS214owpjy7qsBeixbURkuhQAwrK5UwLGTwt4=\ngithub.com/pkg/errors v0.9.1/go.mod h1:bwawxfHBFNV+L2hUp1rHADufV3IMtnDRdf1r5NINEl0=\n")},
	"main.go": {Data: []byte("package main\n\nimport \"github.com/pkg/errors\"\n\nfunc main() { println(errors.New(\"go ok\").Error()) }\n")},

	"package.json": {Data: []byte("{\"name\":\"app\",\"private\":true,\"dependencies\":{\"is-number\":\"7.0.0\"}}\n")},
	"bun.lock": {Data: []byte(`{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "app",
      "dependencies": {
        "is-number": "7.0.0",
      },
    },
  },
  "packages": {
    "is-number": ["is-number@7.0.0", "", {}, "sha512-41Cifkg6e8TylSpdtTpeLVMqvSBEVzTttHvERD741+pnZ8ANv0004MRL43QKPDlK9cGvNp6NZWZUBlbGXYxxng=="],
  }
}
`)},
	"index.ts": {Data: []byte("import isNumber from 'is-number'\nconsole.log('bun', isNumber(7))\n")},

	"Cargo.toml": {Data: []byte("[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2024\"\n\n[dependencies]\nitoa = \"=1.0.15\"\n")},
	"Cargo.lock": {Data: []byte(`version = 4

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "itoa",
]

[[package]]
name = "itoa"
version = "1.0.15"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "4a5f13b858c8d314ee3e8f639011f7ccefe71f97f96e50151fb991f267928e2c"
`)},
	"src/main.rs": {Data: []byte("fn main() {\n    println!(\"rust {}\", itoa::Buffer::new().format(7));\n}\n")},

	"package.blood": {Data: []byte("Package {\n    name: \"app\"\n    version: \"0.1.0\"\n    entry: \"app.main\"\n}\n")},
	"main.blood": {Data: []byte(`namespace app

pub fn greet() -> str {
    "blood ok\n"
}

pub fn main() needs { std.sys.Stdio } fails { std.sys.IoError } {
    std.sys.Stdio.write_out(greet())?
}

test "greets" {
    assert greet() == "blood ok\n"
}
`)},
}

// TestDevImageSandboxLive builds and publishes the real development image, starts
// an offline s4fs-ns Sandbox from it, fills its caches over the network and builds
// there. It then moves the release and checks that only a new Sandbox follows.
//
// It downloads some 1.4 GB and needs about 20 GB in TMPDIR, so it runs only when
// DEVIMAGE_TOOLS names the tools directory, on a host that can run s4fs-ns.
func TestDevImageSandboxLive(t *testing.T) {
	// Skip where this process cannot run the image.
	tools := os.Getenv("DEVIMAGE_TOOLS")
	if tools == "" {
		t.Skip("set DEVIMAGE_TOOLS to run the real image")
	}
	if err := sandbox_s4fsns.NewRuntime(t.TempDir(), nil).CheckHost(t.Context(), nil); err != nil {
		t.Skip(err)
	}

	// Start a Worker with a World on disk.
	h := newWorkerHarnessWithOptions(t, workerHarnessOptions{
		timeout:       50 * time.Minute,
		milliCpu:      4000,
		memoryBytes:   6 << 30,
		backends:      []string{forge_sandbox.BackendS4fsNs},
		enableSandbox: true,
		storage:       []db_testbed.Option{db_testbed.WithVolumeConfig(&volume_s4db.Config{Path: filepath.Join(t.TempDir(), "world.s4wave")})},
	})
	f := &liveDevImage{flowgraphFixture: &flowgraphFixture{workerHarness: h, t: t}}
	admission := h.newAdmission("devimage-live")

	// Reconcile Sandboxes beside it. Forge tasks share the caches and signers.
	f.reconciler = sandbox_reconciler.New(
		logrus.NewEntry(logrus.New()), h.tb.Bus, h.tb.Engine, h.tb.WorldState, h.workerPeerID,
		harnessWorkerKey, "device/host", h.sandboxRegistry, h.sandboxConsent,
	)
	f.reconciler.SetSpaceID(liveSpaceID)
	f.reconciler.Mounts().SetCacheRoot(t.TempDir())
	f.reconciler.Mounts().SetImageSigners([]peer.ID{h.workerPeerID})
	sandboxes := forge_lib_sandbox.NewWorkerFactory(h.tb.Bus, admission.SandboxAdmission(), h.sandboxRegistry, h.sandboxConsent)
	sandboxes.SetMountResolver(f.reconciler.Mounts())

	// Serve the Steps of the publishing and cache fill Flowgraphs.
	h.tb.StaticResolver.AddFactory(sandboxes)
	h.tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(h.tb.Bus))
	h.tb.StaticResolver.AddFactory(os_devimage_build.NewFetchFactory(os_devimage.NewFetcher()))
	h.tb.StaticResolver.AddFactory(os_image_name.NewFactory())
	h.tb.StaticResolver.AddFactory(os_image_sign.NewFactory(h.tb.Bus))
	h.tb.StaticResolver.AddFactory(os_release_publish.NewFactory())
	stopWorker := h.startWorker(admission, make(chan *s4wave_device.ForgeWorkerDeclaration, 1))
	t.Cleanup(func() {
		if err := stopWorker(); !errors.Is(err, context.Canceled) {
			t.Errorf("Worker stop: %v", err)
		}
	})
	t.Cleanup(func() { f.reconciler.Close(context.Background()) })

	// Let the Sandboxes write to their Workdir, as a daemon does.
	releaseOps, err := h.tb.Bus.AddController(f.ctx, world.NewLookupOpController("unixfs-ops", h.tb.EngineID, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)

	// Store the tools, a repository and a Workdir, and publish the image.
	f.storeTree("os/dev-tools", os.DirFS(tools))
	f.syncWorkdir("fs/app")
	if _, _, err := h.tb.WorldState.ApplyWorldOp(f.ctx, git_world.NewGitInitOp("repo/app", nil, true, nil, nil), ""); err != nil {
		t.Fatal(err)
	}
	lock, err := os_devimage.DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	f.publish("flowgraph-run/image-1", lock)

	// Boot from the release. Every tool runs, with no network but loopback.
	first := f.boot("sandbox/first")
	f.run(first, "go version; bun --version; node --version; rustc --version; blood --version; rg --version; git --version; test -x /usr/bin/spacewave-guestbridge")
	f.run(first, "test \"$(tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' ')\" = lo")
	f.fail(first, "curl -sS --max-time 5 https://proxy.golang.org/")

	// The caches start empty, so nothing with a dependency builds yet.
	f.fail(first, "go build -o /tmp/app .")
	f.fail(first, "bun run index.ts")
	f.fail(first, "cargo build --offline --locked")

	// Fill them over the network.
	const fill = "flowgraph-run/fill-1"
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		return s4wave_sandbox_devcache.StartFill(ctx, ws, f.sender, fill, "sandbox/first", liveSpaceID, harnessClusterKey, nil)
	})
	t.Cleanup(func() {
		if t.Failed() {
			f.logTask(fill)
		}
	})
	f.attachRun(fill)
	f.waitTask(fill, "fill", true)
	f.logTask(fill)

	// Build offline with each tool.
	build := func(runtimeID string) {
		f.fail(runtimeID, "curl -sS --max-time 5 https://proxy.golang.org/")
		f.want(runtimeID, "go build -o /tmp/app . && /tmp/app", "go ok")
		f.want(runtimeID, "bun run index.ts", "bun true")
		f.want(runtimeID, "cargo run --offline --locked", "rust 7")
		f.want(runtimeID, "blood check && blood test && blood run", "blood ok")
	}
	build(first)

	// Move the release to an image without jq. Only a new Sandbox follows.
	next := lock.CloneVT()
	next.Artifacts = slices.DeleteFunc(next.Artifacts, func(a *os_devimage.Artifact) bool { return a.GetName() == "jq" })
	f.publish("flowgraph-run/image-2", next)
	second := f.boot("sandbox/second")
	f.fail(second, "test -e /usr/bin/jq")
	f.run(first, "jq --version")
	build(second)
}

// liveSpaceID is the Space of the live test.
const liveSpaceID = "space-live"

// liveDevImage runs Sandboxes on the real development image.
type liveDevImage struct {
	*flowgraphFixture
	// reconciler starts the Sandboxes.
	reconciler *sandbox_reconciler.Reconciler
	// commands counts the commands run, which names each.
	commands int
}

// syncWorkdir stores liveWorkdir as the UnixFS object key, as spacewave fs sync
// does.
func (f *liveDevImage) syncWorkdir(key string) {
	// Write the files to a directory.
	f.t.Helper()
	dir := f.t.TempDir()
	if err := os.CopyFS(dir, liveWorkdir); err != nil {
		f.t.Fatal(err)
	}

	// Copy them into a new object.
	if _, _, err := unixfs_world.FsInit(f.ctx, f.tb.WorldState, f.sender, key, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now()); err != nil {
		f.t.Fatal(err)
	}
	cursor, _ := unixfs_world.NewFSCursorWithWriter(f.ctx, f.le, f.tb.WorldState, key, unixfs_world.FSType_FSType_FS_NODE, f.sender)
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		f.t.Fatal(err)
	}
	defer handle.Release()
	if err := unixfs_sync.SyncFromDisk(f.ctx, handle, dir, unixfs_sync.DeleteMode_DeleteMode_NONE, nil); err != nil {
		f.t.Fatal(err)
	}
}

// publish publishes the image of lock as os/dev and waits for the release.
func (f *liveDevImage) publish(run string, lock *os_devimage.Lock) {
	// Start the run.
	f.t.Helper()
	start := time.Now()
	publication := &os_devimage_publish.Publication{ReleaseKey: "os/dev", ToolsKey: "os/dev-tools", Lock: lock}
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		return publication.StartRun(ctx, ws, f.sender, run, harnessClusterKey, nil)
	})
	f.attachRun(run)

	// Wait for its object sinks too, which follow the last Step.
	f.waitTask(run, "publish", true)
	f.wait("release", func() bool {
		return f.readRun(run).GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
	})
	f.t.Logf("published %d artifacts in %s", len(lock.GetArtifacts()), time.Since(start).Round(time.Second))
}

// logTask logs what the Tasks of the run printed.
func (f *liveDevImage) logTask(runKey string) {
	// Read the log of each Execution. A failed test has ended f.ctx's users, not it.
	f.t.Helper()
	for _, activation := range f.readRun(runKey).GetActivations() {
		passes, err := forge_task.ListTaskPasses(f.ctx, f.tb.WorldState, activation.GetTaskKey())
		if err != nil {
			f.t.Error(err)
			return
		}
		executions, err := forge_pass.ListPassExecutions(f.ctx, f.tb.WorldState, passes...)
		if err != nil {
			f.t.Error(err)
			return
		}
		for _, key := range executions {
			execution, obj, err := forge_execution.LookupExecution(f.ctx, f.tb.WorldState, key)
			world.ReleaseObjectState(obj)
			if err != nil {
				f.t.Error(err)
				return
			}
			for _, entry := range execution.GetLogEntries() {
				f.t.Logf("%s: %s", runKey, entry.GetMessage())
			}
		}
	}
}

// boot creates and starts the offline development Sandbox key, and returns its
// runtime ID.
func (f *liveDevImage) boot(key string) string {
	// Describe it as spacewave sandbox create does.
	f.t.Helper()
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_OsRelease{
			OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/dev"},
		}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Backend:        &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
		Entrypoint:     []string{"/usr/bin/spacewave-guestbridge", "--unix-socket", sandbox_s4fsns.GuestBridgeRunDir + "/" + sandbox_s4fsns.GuestBridgeSocketName},
		MilliCpu:       4000,
		MemoryBytes:    4 << 30,
		Mounts:         []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"}},
	}
	if err := s4wave_sandbox_devcache.AddMounts(spec, "repo/app", "fs/app", "/work", []string{"node_modules", ".blood"}); err != nil {
		f.t.Fatal(err)
	}

	// Create it, and let the reconciler start it.
	now := time.Now().UTC()
	for _, op := range []world.Operation{
		s4wave_sandbox.NewCreateSandboxOp(key, key, spec, "", now),
		s4wave_sandbox.NewSetSandboxStateOp(key, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now),
	} {
		if _, _, err := f.tb.WorldState.ApplyWorldOp(f.ctx, op, ""); err != nil {
			f.t.Fatal(err)
		}
	}
	if _, err := f.reconciler.ReconcilePass(f.ctx); err != nil {
		f.t.Fatal(err)
	}

	// Require it to run.
	sandbox := f.sandbox(key)
	if sandbox.GetObservedState() != s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		f.t.Fatalf("%s is %s: %s", key, sandbox.GetObservedState(), sandbox.GetErrorMessage())
	}
	return strings.ReplaceAll(key, "/", "-") + "-g" + strconv.FormatUint(sandbox.GetRunGeneration(), 10)
}

// sandbox reads the Sandbox object key.
func (f *liveDevImage) sandbox(key string) *s4wave_sandbox.Sandbox {
	// Decode its current revision.
	f.t.Helper()
	obj, err := world.MustGetObject(f.ctx, f.tb.WorldState, key)
	if err != nil {
		f.t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	sandbox, err := s4wave_world.ReadWorldBlock[s4wave_sandbox.Sandbox](f.ctx, obj)
	if err != nil {
		f.t.Fatal(err)
	}
	return sandbox
}

// run requires script to succeed in the Sandbox runtimeID.
func (f *liveDevImage) run(runtimeID, script string) {
	f.t.Helper()
	if out, code := f.exec(runtimeID, script); code != 0 {
		f.t.Fatalf("%s: %s\nexit %d: %s", runtimeID, script, code, out)
	}
}

// fail requires script to fail in the Sandbox runtimeID.
func (f *liveDevImage) fail(runtimeID, script string) {
	f.t.Helper()
	if out, code := f.exec(runtimeID, script); code == 0 {
		f.t.Fatalf("%s: %s\nsucceeded: %s", runtimeID, script, out)
	}
}

// want requires script to succeed and print want in the Sandbox runtimeID.
func (f *liveDevImage) want(runtimeID, script, want string) {
	f.t.Helper()
	if out, code := f.exec(runtimeID, script); code != 0 || !strings.Contains(out, want) {
		f.t.Fatalf("%s: %s\nexit %d without %q: %s", runtimeID, script, code, want, out)
	}
}

// exec runs script in the Sandbox runtimeID through its GuestBridge, as an agent
// does, and returns its output and exit code.
func (f *liveDevImage) exec(runtimeID, script string) (string, int32) {
	// Start the command.
	f.t.Helper()
	start := time.Now()
	f.commands++
	id := "command-" + strconv.Itoa(f.commands)
	commands := f.attach(runtimeID)
	if _, err := commands.StartCommand(f.ctx, &sandbox_command.StartCommandRequest{
		CommandId: id, Argv: []string{"/bin/sh", "-ec", script},
	}); err != nil {
		f.t.Fatal(err)
	}
	events, err := commands.AwaitCommand(f.ctx, &sandbox_command.AwaitCommandRequest{CommandId: id})
	if err != nil {
		f.t.Fatal(err)
	}
	defer events.Close()

	// Follow it to its exit.
	var out strings.Builder
	for {
		event, err := events.Recv()
		if errors.Is(err, io.EOF) {
			f.t.Fatalf("%s: %s ended without an exit code", runtimeID, script)
		}
		if err != nil {
			f.t.Fatal(err)
		}
		out.Write(event.GetOutput().GetData())
		if exited, ok := event.GetEvent().(*sandbox_command.CommandEvent_Exited); ok {
			code := exited.Exited.GetExitCode()
			f.t.Logf("%s (%s) $ %s\nexit %d\n%s", runtimeID, time.Since(start).Round(time.Millisecond), script, code, out.String())
			return out.String(), code
		}
	}
}

// attach returns the command service of the Sandbox runtimeID. Its GuestBridge
// may still be starting.
func (f *liveDevImage) attach(runtimeID string) sandbox_command.SRPCCommandServiceClient {
	// Find the runtime that started it.
	f.t.Helper()
	runtime, ok := f.sandboxRegistry.Get(forge_sandbox.BackendS4fsNs)
	if !ok {
		f.t.Fatal("no s4fs-ns runtime")
	}

	// Try again while nothing listens on its socket.
	deadline := time.Now().Add(30 * time.Second)
	for {
		session, err := runtime.Attach(f.ctx, runtimeID, &forge_sandbox.Attachment{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND})
		if err == nil {
			return session.Commands
		}
		if time.Now().After(deadline) {
			for _, key := range []string{"sandbox/first", "sandbox/second"} {
				if obj, found, _ := f.tb.WorldState.GetObject(f.ctx, key); found {
					world.ReleaseObjectState(obj)
					f.t.Logf("%s is %s: %s", key, f.sandbox(key).GetObservedState(), f.sandbox(key).GetErrorMessage())
				}
			}
			f.t.Fatalf("attach to %s: %v", runtimeID, err)
		}
		//gostyle:timer backoff
		time.Sleep(100 * time.Millisecond)
	}
}
