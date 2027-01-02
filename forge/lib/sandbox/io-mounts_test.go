package forge_lib_sandbox_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/sirupsen/logrus"
)

// TestControllerPublishesDeclaredOutputsAndExitCodeOnFailure verifies that
// OutputDir bind mounts stage files written by the sandbox workload and publish
// both declared output files and structured exit_code even on non-zero exit.
func TestControllerPublishesDeclaredOutputsAndExitCodeOnFailure(t *testing.T) {
	runOutputFixture(t, false, nil, "")
}

// TestSandboxTreeRoundTrip reads the published output as the next Step's input.
func TestSandboxTreeRoundTrip(t *testing.T) {
	runOutputFixture(t, true, nil, "")
}

// TestSandboxTreeLinux carries a UnixFS input through a real Linux namespace.
func TestSandboxTreeLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux namespaces")
	}
	path, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("requires bwrap")
	}
	runOutputFixture(t, true, sandbox_bwrap.NewRuntime(path, nil), "")
}

// TestSandboxTreeIncomplete checks that neither a missing artifact nor an
// unconfirmed shutdown can publish any output.
func TestSandboxTreeIncomplete(t *testing.T) {
	for _, reason := range []string{"missing", "stop"} {
		t.Run(reason, func(t *testing.T) { runOutputFixture(t, true, nil, reason) })
	}
}

// TestSandboxOutputTooLarge checks that a command cannot make the Worker read a
// declared output of any size into memory.
func TestSandboxOutputTooLarge(t *testing.T) {
	runOutputFixture(t, false, nil, "large")
}

// runOutputFixture exercises regular failure diagnostics and tree-only success.
func runOutputFixture(t *testing.T, tree bool, rt forge_sandbox.SandboxRuntime, failure string) {
	t.Helper()
	code := 2
	files := []string{"result.json"}
	trees := []string{"images"}
	if tree {
		code = 0
		files = nil
	}
	ctx := t.Context()
	tb := testbed.MustDefault(t, ctx)
	stage, err := tb.Engine.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()

	if rt == nil {
		rt = &blockingRuntime{
			backendID: "bwrap",
			floor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			exitCode:  code,
			onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (bool, string, error) {
				// Locate the staged writable OutputDir bind mount and write the declared output file.
				if failure == "missing" {
					return true, "", nil
				}
				var source string
				for _, m := range req.MountedSpec().GetMounts() {
					if m.GetTarget() == "/tmp/input" && m.GetReadOnly() {
						source = filepath.Join(m.GetSource(), "kernel")
					}
				}
				for _, m := range req.MountedSpec().GetMounts() {
					if m.GetTarget() == "/tmp/out" && !m.GetReadOnly() {
						if tree {
							dir := filepath.Join(m.GetSource(), "images", "boot")
							if err := os.MkdirAll(dir, 0o755); err != nil {
								return false, "", err
							}
							data, err := os.ReadFile(source)
							if err != nil {
								return false, "", err
							}
							return true, "", os.WriteFile(filepath.Join(dir, "kernel"), data, 0o755)
						}
						if failure == "large" {
							name := filepath.Join(m.GetSource(), "result.json")
							if err := os.WriteFile(name, nil, 0o644); err != nil {
								return false, "", err
							}
							return true, "", os.Truncate(name, 1<<30)
						}
						// A partial artifact from a failed command must stay private.
						if err := os.Mkdir(filepath.Join(m.GetSource(), "images"), 0o755); err != nil {
							return false, "", err
						}
						if wErr := os.WriteFile(filepath.Join(m.GetSource(), "result.json"), []byte(`{"failed":1}`), 0o644); wErr != nil {
							return false, "", wErr
						}
					}
				}
				return true, "leaf knockout caught\n", nil
			},
		}
	}
	if failure == "stop" {
		rt.(*blockingRuntime).failStop.Store(true)
	}
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(tb.Engine, forge_lib_sandbox.NewStopper(reg, nil), time.Minute, time.Hour)
	ref := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/forge", ClaimID: "claim-outputs"}
	capState, err := adm.ClaimWorkerCapacity(ctx, "worker/forge", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, "worker/forge", ref, capState.OwnerEpoch, 2000, 4<<30, []string{"bwrap"}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := &worldAdmissionAdapter{adm: adm, workerKey: "worker/forge", ref: ref, epoch: capState.OwnerEpoch}
	le := logrus.NewEntry(logrus.New())

	// Execute the sandbox with declared OutputDir and Outputs and inspect the published values.
	handle := &fakeHandle{
		execKey:       "exec/sandbox-outputs",
		accessStorage: stage.AccessWorldState,
	}
	conf := &forge_lib_sandbox.Config{
		OutputDir:   "/tmp/out",
		Outputs:     files,
		OutputTrees: trees,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:     []string{"/bin/false"},
			MilliCpu:       500,
			MemoryBytes:    256 << 20,
		},
	}
	inputs := forge_target.InputMap{}
	if tree {
		source := t.TempDir()
		if err := os.WriteFile(filepath.Join(source, "kernel"), []byte("kernel bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		root, err := forge_lib_util_inputfs.StoreOutputTree(ctx, handle, source)
		if err != nil {
			t.Fatal(err)
		}
		inputs["source"] = forge_target.NewInputValueInline(forge_value.NewValueWithBlockRef("source", root))
		conf.InputMounts = map[string]string{"source": "/tmp/input"}
		// Bubblewrap needs a writable parent for the mount points under its read-only root.
		conf.Spec.Mounts = []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"}}
		conf.Spec.Entrypoint = []string{"/bin/sh", "-ec"}
		conf.Spec.Args = []string{"mkdir -p /tmp/out/images/boot && cp /tmp/input/kernel /tmp/out/images/boot/kernel"}
		conf.Spec.Env = map[string]string{"PATH": "/usr/bin:/bin"}
	}
	ctrl := forge_lib_sandbox.NewController(le, nil, conf, adapter, reg, nil)
	if err := ctrl.InitForgeExecController(ctx, inputs, handle); err != nil {
		t.Fatal(err)
	}
	err = ctrl.Execute(ctx)
	if failure != "" {
		if err == nil || len(handle.outputs) != 0 {
			t.Fatalf("expected failure without publication, got err=%v outputs=%v", err, handle.outputs)
		}
		if failure == "missing" && !strings.Contains(err.Error(), "store sandbox output tree") {
			t.Fatal(err)
		}
		if failure == "large" && !strings.Contains(err.Error(), "byte limit") {
			t.Fatal(err)
		}
		if failure == "stop" && !strings.Contains(err.Error(), "sandbox cleanup") && !strings.Contains(err.Error(), "release sandbox capacity") {
			t.Fatal(err)
		}
		return
	}
	if tree {
		if err != nil {
			t.Fatalf("execute tree: %v, logs: %v", err, handle.logs)
		}
		inputs := forge_target.InputMap{}
		for _, v := range handle.outputs {
			inputs[v.GetName()] = forge_target.NewInputValueInline(v)
		}
		dest := filepath.Join(t.TempDir(), "checkout")
		if err := stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			return forge_lib_util_inputfs.Checkout(ctx, cs, inputs, "images", dest)
		}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dest, "boot", "kernel"))
		if err != nil || string(data) != "kernel bytes" {
			t.Fatalf("checked out kernel: %q, %v", data, err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "status 2") {
		t.Fatalf("expected exit status 2 error, got %v", err)
	}
	gotNames := make(map[string]bool, len(handle.outputs))
	for _, v := range handle.outputs {
		gotNames[v.GetName()] = true
	}
	if !gotNames["result.json"] || !gotNames["exit_code"] || gotNames["images"] {
		t.Fatalf("expected result.json and exit_code outputs, got %+v", gotNames)
	}
}

// TestSandboxTreeRejectsLinks checks that an incomplete tree never becomes an artifact.
func TestSandboxTreeRejectsLinks(t *testing.T) {
	ctx := t.Context()
	tb := testbed.MustDefault(t, ctx)
	stage, err := tb.Engine.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	dir := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	handle := &fakeHandle{accessStorage: stage.AccessWorldState}
	if _, err := forge_lib_util_inputfs.StoreOutputTree(ctx, handle, dir); err == nil || !strings.Contains(err.Error(), "unsupported sandbox output entry") {
		t.Fatalf("expected link rejection, got %v", err)
	}
}

// TestSandboxTreeDeclarations rejects ambiguous output names before launch.
func TestSandboxTreeDeclarations(t *testing.T) {
	cfg := &forge_lib_sandbox.Config{
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:     []string{"/bin/true"},
			MilliCpu:       500, MemoryBytes: 256 << 20,
		},
		OutputDir:   "/tmp/out",
		OutputTrees: []string{"images"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"exit_code", "../images", "artifact", ""} {
		cfg.Outputs = []string{"artifact"}
		cfg.OutputTrees = []string{name}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("accepted invalid tree name %q", name)
		}
	}
	cfg.Outputs = nil
	cfg.OutputTrees = []string{"images"}
	cfg.OutputDir = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted a tree without an output directory")
	}
}
