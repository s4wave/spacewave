//go:build linux && !tinygo

package forge_worker_runtime

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// sandboxGraphKey is the Flowgraph object key used by the bwrap integration test.
const sandboxGraphKey = "flowgraph/sandbox-bwrap"

// TestSandboxFlowgraphUnixFSBwrapLinux exercises a real Worker running a
// Flowgraph forge/lib/sandbox Step under Linux bubblewrap with UnixFS inputs
// and output_trees artifacts, verifying positive output reuse, content
// invalidation on input updates, and fail-closed refusal when bwrap is absent
// from the Worker declaration.
func TestSandboxFlowgraphUnixFSBwrapLinux(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires bwrap")
	}

	t.Run("reuse-and-invalidation", func(t *testing.T) {
		// Start a real Worker declaring bwrap and author the single-Step graph.
		f := startSandboxFlowgraphFixture(t, []string{forge_sandbox.BackendBwrap}, "sandbox-bwrap-reuse")
		f.storeTree("input/config", fstest.MapFS{
			"defconfig":          {Data: []byte("BR2_x86_64=y\n"), Mode: 0o644},
			"nested":             {Mode: fs.ModeDir | 0o755},
			"nested/overlay.txt": {Data: []byte("ok-v1\n"), Mode: 0o644},
		})
		build := sandboxBuildStepNode(f, "input/config", "mkdir -p /tmp/out/artifacts/nested && cp /tmp/in/cfg/defconfig /tmp/out/artifacts/defconfig && cp /tmp/in/cfg/nested/overlay.txt /tmp/out/artifacts/nested/overlay.txt && printf 'built\n' > /tmp/out/artifacts/stamp.txt")
		f.storeGraph(sandboxGraphKey, "Sandbox bwrap build", map[string]*s4wave_flowgraph.FlowgraphNode{"build": build}, nil)

		// Run 1 executes inside bubblewrap and publishes the artifacts output tree.
		f.startRun("flowgraph-run/sandbox-1", sandboxGraphKey)
		first := f.waitTask("flowgraph-run/sandbox-1", "build", true)
		if cached, err := forge_task.LookupTaskCached(f.ctx, f.tb.WorldState, first); err != nil || cached != "" {
			t.Fatalf("first run cached=%q err=%v", cached, err)
		}
		firstPasses, err := forge_task.ListTaskPasses(f.ctx, f.tb.WorldState, first)
		if err != nil || len(firstPasses) != 1 {
			t.Fatalf("first run passes=%v err=%v", firstPasses, err)
		}
		firstTree := f.taskTree(first, "artifacts")
		assertTreeFiles(t, f, firstTree, map[string]string{
			"defconfig":          "BR2_x86_64=y\n",
			"nested/overlay.txt": "ok-v1\n",
			"stamp.txt":          "built\n",
		})

		// Run 2 with identical inputs reuses Run 1's output tree without running a Pass.
		f.startRun("flowgraph-run/sandbox-2", sandboxGraphKey)
		second := f.waitTask("flowgraph-run/sandbox-2", "build", true)
		if cached, err := forge_task.LookupTaskCached(f.ctx, f.tb.WorldState, second); err != nil || cached != first {
			t.Fatalf("second run cached=%q err=%v, want %q", cached, err, first)
		}
		secondPasses, err := forge_task.ListTaskPasses(f.ctx, f.tb.WorldState, second)
		if err != nil || len(secondPasses) != 0 {
			t.Fatalf("second run passes=%v err=%v", secondPasses, err)
		}
		if secondTree := f.taskTree(second, "artifacts"); !secondTree.EqualsRef(firstTree) {
			t.Fatalf("second output tree %s, want %s", secondTree.MarshalString(), firstTree.MarshalString())
		}

		// Update the UnixFS input object to invalidate the cached Task outputs.
		updateTreeObject(f, "input/config", fstest.MapFS{
			"defconfig":          {Data: []byte("BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"), Mode: 0o644},
			"nested":             {Mode: fs.ModeDir | 0o755},
			"nested/overlay.txt": {Data: []byte("ok-v2\n"), Mode: 0o644},
		})

		// Run 3 re-executes inside bubblewrap and publishes the updated output tree.
		f.startRun("flowgraph-run/sandbox-3", sandboxGraphKey)
		third := f.waitTask("flowgraph-run/sandbox-3", "build", true)
		if cached, err := forge_task.LookupTaskCached(f.ctx, f.tb.WorldState, third); err != nil || cached != "" {
			t.Fatalf("third run cached=%q err=%v, want cache miss", cached, err)
		}
		thirdPasses, err := forge_task.ListTaskPasses(f.ctx, f.tb.WorldState, third)
		if err != nil || len(thirdPasses) != 1 {
			t.Fatalf("third run passes=%v err=%v", thirdPasses, err)
		}
		thirdTree := f.taskTree(third, "artifacts")
		if thirdTree.EqualsRef(firstTree) {
			t.Fatalf("third output tree %s unexpectedly equaled first tree", thirdTree.MarshalString())
		}
		assertTreeFiles(t, f, thirdTree, map[string]string{
			"defconfig":          "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n",
			"nested/overlay.txt": "ok-v2\n",
			"stamp.txt":          "built\n",
		})
	})

	t.Run("missing-backend-fails-closed", func(t *testing.T) {
		// Start a real Worker that does not declare bwrap in its approved backends.
		f := startSandboxFlowgraphFixture(t, []string{"docker"}, "sandbox-bwrap-denied")
		f.storeTree("input/config", fstest.MapFS{
			"defconfig":          {Data: []byte("BR2_x86_64=y\n"), Mode: 0o644},
			"nested":             {Mode: fs.ModeDir | 0o755},
			"nested/overlay.txt": {Data: []byte("denied\n"), Mode: 0o644},
		})
		sentinel := filepath.Join(t.TempDir(), "host-executed")
		build := sandboxBuildStepNode(f, "input/config", "touch "+sentinel+" && mkdir -p /tmp/out/artifacts && cp /tmp/in/cfg/defconfig /tmp/out/artifacts/defconfig")
		f.storeGraph(sandboxGraphKey, "Sandbox missing backend", map[string]*s4wave_flowgraph.FlowgraphNode{"build": build}, nil)

		// Verify the run fails closed with a policy denial, no host fallback, and no output.
		f.startRun("flowgraph-run/sandbox-denied", sandboxGraphKey)
		failedTask, failErr := waitTaskFailure(f, "flowgraph-run/sandbox-denied", "build")
		if !strings.Contains(failErr, forge_sandbox.ErrPolicyDenied.Error()) {
			t.Fatalf("missing backend failure %q does not mention %q", failErr, forge_sandbox.ErrPolicyDenied.Error())
		}
		if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
			t.Fatalf("host sentinel check failed: %v", statErr)
		}
		if failedTask != "" {
			if out, outErr := forge_task.ResolveOutput(f.ctx, f.tb.WorldState, failedTask, "artifacts"); outErr == nil && !out.GetBlockRef().GetEmpty() {
				t.Fatalf("failed task unexpectedly published artifacts output: %v", out)
			}
		}
	})
}

// startSandboxFlowgraphFixture starts a Worker harness with host sandbox
// runtimes wired and Flowgraph execution registered on its testbed bus.
func startSandboxFlowgraphFixture(t *testing.T, backends []string, claimID string) *flowgraphFixture {
	// Create the Worker harness with the requested declared backends. Its
	// bwrap Steps run on the host root.
	t.Helper()
	h := newWorkerHarnessWithOptions(t, workerHarnessOptions{
		timeout:       2 * time.Minute,
		memoryBytes:   2 << 30,
		backends:      backends,
		enableSandbox: true,
	})
	h.host.ReadPaths = []string{"/"}
	h.tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(h.tb.Bus))
	admission := h.newAdmission(claimID)
	h.tb.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(h.tb.Bus, admission.SandboxAdmission(), h.sandboxRegistry, h.sandboxConsent))

	// Start the Worker execution and verify clean cancellation on test cleanup.
	updates := make(chan *s4wave_device.ForgeWorkerDeclaration, 1)
	stopWorker := h.startWorker(admission, updates)
	t.Cleanup(func() {
		if err := stopWorker(); !errors.Is(err, context.Canceled) {
			t.Errorf("Worker stop: %v", err)
		}
	})
	return &flowgraphFixture{workerHarness: h, t: t}
}

// sandboxBuildStepNode builds a reusable forge/lib/sandbox Flowgraph Step
// node mounting inputKey under /tmp/in/cfg and publishing /tmp/out/artifacts.
func sandboxBuildStepNode(f *flowgraphFixture, inputKey, shellCmd string) *s4wave_flowgraph.FlowgraphNode {
	// Configure bwrap isolation with a writable /tmp parent for staged mounts.
	conf := &forge_lib_sandbox.Config{
		InputMounts: map[string]string{"cfg": "/tmp/in/cfg"},
		OutputDir:   "/tmp/out",
		OutputTrees: []string{"artifacts"},
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Mounts:         []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"}},
			Env:            map[string]string{"PATH": "/usr/bin:/bin"},
			Entrypoint:     []string{"/bin/sh", "-ec"},
			Args:           []string{shellCmd},
			MilliCpu:       500,
			MemoryBytes:    256 << 20,
		},
	}

	// Resolve the Step Target with output reuse enabled and attach the World input.
	node := f.stepNode(forge_lib_sandbox.ControllerID, conf, "artifacts", true)
	node.GetStep().Target.Inputs = []*forge_target.Input{worldObjectInput("cfg", inputKey)}
	return node
}

// updateTreeObject replaces the UnixFS tree stored at an existing World object key.
func updateTreeObject(f *flowgraphFixture, key string, fsys fs.FS) {
	f.transact(func(ctx context.Context, ws world.WorldState) error {
		// Write the replacement UnixFS tree blocks into the World's bucket.
		var root *block.BlockRef
		err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			btx, bcs := cs.BuildTransactionAtRef(nil, nil)
			if err := unixfs_block.CreateFromFS(ctx, bcs, fsys, timestamp.Now()); err != nil {
				return err
			}
			var err error
			root, _, err = btx.Write(ctx, true)
			return err
		})
		if err != nil {
			return err
		}

		// Move the existing World object to the new tree root.
		obj, err := world.MustGetObject(ctx, ws, key)
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		_, err = obj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: root}, nil)
		return err
	})
}

// waitTaskFailure waits for a Flowgraph Step activation to fail closed and
// returns its Task key and failure message.
func waitTaskFailure(f *flowgraphFixture, runKey, node string) (string, string) {
	var taskKey, failErr string
	f.wait(node+" failure", func() bool {
		// Inspect the Step's Task completion first so we capture the exact failure.
		run := f.readRun(runKey)
		for _, a := range run.GetActivations() {
			if a.GetNodeId() != node {
				continue
			}
			taskKey = a.GetTaskKey()
			task, err := forge_task.LookupTaskBody(f.ctx, f.tb.WorldState, taskKey)
			if err != nil {
				f.t.Fatal(err)
			}
			if task.GetTaskState() == forge_task.State_TaskState_COMPLETE {
				failErr = task.GetResult().GetFailError()
				if failErr == "" {
					f.t.Fatalf("expected task %s to fail closed, but it succeeded", taskKey)
				}
				return true
			}
		}

		// Fall back to the FlowgraphRun pause reason if the run paused before Task completion.
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
			failErr = run.GetPauseReason()
			return true
		}
		return false
	})
	return taskKey, failErr
}

// assertTreeFiles checks that each path in expected matches the UnixFS tree at root.
func assertTreeFiles(t *testing.T, f *flowgraphFixture, root *block.BlockRef, expected map[string]string) {
	t.Helper()
	for name, want := range expected {
		if got := string(f.readTreeFile(root, name)); got != want {
			t.Fatalf("tree file %q = %q, want %q", name, got, want)
		}
	}
}
