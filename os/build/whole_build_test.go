package os_build_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
)

// newWholeBuildHandler simulates solve -> compile -> assemble reading read-only
// input mounts and writing declared output_trees under outDir.
func newWholeBuildHandler(failCompile bool) scriptedSandboxHandler {
	return func(_ context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Dispatch according to the sandbox step environment variable.
		step := req.Spec.GetEnv()["SW_STEP"]
		switch step {
		case "solve":
			cfgBytes, err := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "buildroot.config"))
			if err != nil {
				return 1, "missing buildroot.config", nil
			}
			if err := writeFileRel(outDir, "resolved/buildroot.config", cfgBytes, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "show-info.json", makeValidTestShowInfoJSON(), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			return 0, "solve complete\n", nil

		case "compile":
			if failCompile {
				// Write both a partial built directory and a diagnostic log before exiting 2.
				_ = writeFileRel(outDir, "built/partial.o", []byte("partial-object"), 0o644)
				_ = writeFileRel(outDir, "build.log", []byte("error: syntax error in drivers/net/wireguard.c\n"), 0o644)
				return 2, "compile failed: syntax error in drivers/net/wireguard.c\n", nil
			}
			cfgBytes, err := os.ReadFile(filepath.Join(inMounts["/tmp/in/resolved"], "buildroot.config"))
			if err != nil {
				return 1, "missing resolved config", nil
			}
			if err := writeFileRel(outDir, "built/bzImage", makeTestBzImageBytes(cfgBytes), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "built/rootfs.cpio", makeTestCpioBytes(), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "build.log", []byte("compile ok\n"), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			return 0, "compile complete\n", nil

		case "assemble":
			bz, err := os.ReadFile(filepath.Join(inMounts["/tmp/in/built"], "bzImage"))
			if err != nil {
				return 1, "missing bzImage", nil
			}
			rfs, err := os.ReadFile(filepath.Join(inMounts["/tmp/in/built"], "rootfs.cpio"))
			if err != nil {
				return 1, "missing rootfs.cpio", nil
			}
			if err := writeFileRel(outDir, "images/bzImage", bz, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "images/rootfs.cpio", rfs, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			manifest := []byte(`{"board":"intel/x64","layers":["intel/x64","virt/qemu"]}`)
			if err := writeFileRel(outDir, "images/manifest.json", manifest, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "manifest.json", manifest, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			return 0, "assemble complete\n", nil
		default:
			return 1, "unknown step " + step, nil
		}
	}
}

// seedParentWholeInputs stores pinned source and config UnixFS trees in parentTB.
func seedParentWholeInputs(t *testing.T, h *buildHarness, ts time.Time) *os_build.BuildSpec {
	// Store immutable source and config trees in the parent Space.
	t.Helper()
	srcRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/src", map[string][]byte{
		"Makefile": []byte("fixture-makefile-v1\n"),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	cfgRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/cfg", map[string][]byte{
		"buildroot.config": []byte("BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"),
		"linux.config":     []byte("CONFIG_WIREGUARD=m\n"),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Build a pinned BuildSpec referencing those immutable parent UnixFS roots
	// and a digest-verified isolated ToolRoot.
	return &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/qemu-x64",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "virt/qemu"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               "01testfixtureosbuild000001",
		ToolRoot:              makeTestToolRoot(t),
		SkiffOSRevision:       "88fedcca73774216f34d75bb2b67a535f769c384",
		BuildrootRevision:     "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		LinuxRevision:         "6.12.0",
		BuildrootConfigDigest: "sha256-br-v1",
		LinuxConfigDigest:     "sha256-linux-v1",
		ContainerImageDigest:  "sha256-container-v1",
		BuildEnvDigest:        "sha256-env-v1",
		ResolverVersion:       "v1",
		Reproducible:          true,
		RequiredOutputs:       []string{"bzImage", "rootfs.cpio", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1024},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 64},
		},
		Inputs: []os_build.PinnedInput{
			{Name: "src", SourceKey: "os/fixture/src", RootRef: srcRef, Digest: "src-v1"},
			{Name: "cfg", SourceKey: "os/fixture/cfg", RootRef: cfgRef, Digest: "cfg-v1"},
		},
	}
}

// TestWholeBuildChildSpaceAndCacheHit verifies Acceptance 2 end-to-end: child
// Space isolation, UnixFS input/output round-trip, terminal truth, verified
// promotion with grant checks, and a zero-pass Forge cache hit on repeat.
func TestWholeBuildChildSpaceAndCacheHit(t *testing.T) {
	// Start isolated parent/child Spaces and materialize pinned inputs into child.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Plan and submit the whole build, confirming Submit never reports success.
	plan1, err := os_build.PlanWholeBuild(spec, "run-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	subSnap, err := h.runner.Submit(h.ctx, plan1, spec.WorkspaceRevision, spec.InputDigest(), ts)
	if err != nil {
		t.Fatal(err)
	}
	if subSnap.Phase != os_build.PhaseRunning || subSnap.OutputsVerified {
		t.Fatalf("submit returned phase=%s verified=%v, want running/false", subSnap.Phase, subSnap.OutputsVerified)
	}

	// Wait for terminal completion and verify downloadable image outputs read back cleanly.
	snap1, err := h.runner.Wait(h.ctx, plan1)
	if err != nil {
		t.Fatalf("wait run-1: %v (snap=%+v)", err, snap1)
	}
	if snap1.Phase != os_build.PhaseSucceeded || !snap1.OutputsVerified {
		t.Fatalf("run-1 phase=%s verified=%v, want succeeded/true", snap1.Phase, snap1.OutputsVerified)
	}
	imgManifest := snap1.Artifacts["images"]
	if imgManifest == nil || imgManifest.EntryCount != 3 {
		t.Fatalf("unexpected images manifest: %+v", imgManifest)
	}
	if rt.Starts() != 3 {
		t.Fatalf("cold whole build sandbox starts = %d, want 3", rt.Starts())
	}

	// Verify promotion succeeds for granted parent key and fails closed for ungranted key.
	if _, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap1, "images", "os/artifacts/ungranted", ts); !errors.Is(err, os_build.ErrAccessDenied) {
		t.Fatalf("ungranted promotion err = %v, want ErrAccessDenied", err)
	}
	promotedRef, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap1, "images", "os/artifacts/qemu-x64", ts)
	if err != nil {
		t.Fatalf("granted promotion: %v", err)
	}
	promotedManifest, err := os_build.InspectUnixFSTree(h.ctx, h.parentTB.WorldState, "images", promotedRef)
	if err != nil {
		t.Fatal(err)
	}
	if promotedManifest.Digest != imgManifest.Digest {
		t.Fatalf("promoted digest %s != child digest %s", promotedManifest.Digest, imgManifest.Digest)
	}

	// Repeat with identical pinned inputs and verify all 3 Tasks hit Forge cache with 0 Passes.
	plan2, err := os_build.PlanWholeBuild(spec, "run-2-cached", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan2, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap2, err := h.runner.Wait(h.ctx, plan2)
	if err != nil {
		t.Fatalf("wait run-2: %v", err)
	}
	if snap2.Phase != os_build.PhaseSucceeded || !snap2.OutputsVerified {
		t.Fatalf("run-2 phase=%s verified=%v", snap2.Phase, snap2.OutputsVerified)
	}
	if rt.Starts() != 3 {
		t.Fatalf("cache hit still launched sandboxes: total starts=%d, want 3", rt.Starts())
	}
	for _, stepName := range plan2.Order {
		tsSnap := snap2.Tasks[stepName]
		if tsSnap.CachedFromTask == "" || tsSnap.PassCount != 0 {
			t.Fatalf("step %s cachedFrom=%q passes=%d, want cache hit with 0 passes", stepName, tsSnap.CachedFromTask, tsSnap.PassCount)
		}
	}
	if snap2.Artifacts["images"].Digest != imgManifest.Digest {
		t.Fatalf("cached images digest mismatch: %s vs %s", snap2.Artifacts["images"].Digest, imgManifest.Digest)
	}
}

// TestWholeBuildStalePlanRefused verifies that an edit after planning refuses
// submission with ErrPlanStale rather than silently substituting inputs.
func TestWholeBuildStalePlanRefused(t *testing.T) {
	// Freeze a plan at workspace revision 1.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "run-stale", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}

	// Refuse submission when workspace revision advanced or input digest drifted.
	snap, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision+1, spec.InputDigest(), ts)
	if !errors.Is(err, os_build.ErrPlanStale) || snap.Phase != os_build.PhaseStale {
		t.Fatalf("stale rev submit = (%s, %v), want (stale, ErrPlanStale)", snap.Phase, err)
	}
	snap2, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, "drifted-digest", ts)
	if !errors.Is(err, os_build.ErrPlanStale) || snap2.Phase != os_build.PhaseStale {
		t.Fatalf("drifted digest submit = (%s, %v), want (stale, ErrPlanStale)", snap2.Phase, err)
	}
	if rt.Starts() != 0 {
		t.Fatalf("stale plan executed %d sandboxes, want 0", rt.Starts())
	}
}

// TestWholeBuildReconnect verifies that a fresh Runner recovers full terminal
// state, logs, and verified outputs purely from the child Space ledger by JobKey.
func TestWholeBuildReconnect(t *testing.T) {
	// Run a whole build to completion, then reconnect with a brand-new Runner.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "run-reconnect", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	reconnectedRunner, err := os_build.NewRunner(h.childTB.Logger, h.child, h.clusterKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := reconnectedRunner.Reconnect(h.ctx, plan)
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if snap.Phase != os_build.PhaseSucceeded || !snap.OutputsVerified || snap.Artifacts["images"] == nil {
		t.Fatalf("unexpected reconnected snapshot: %+v", snap)
	}
}

// TestWholeBuildCancellation verifies that cancelling an active build stops
// pending work, drains active sandboxes, and never reports success or promotes.
func TestWholeBuildCancellation(t *testing.T) {
	// Start a blocking sandbox runtime and wait until solve begins running.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	rt.blockCh = make(chan struct{})
	rt.startedCh = make(chan string, 4)
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "run-cancel", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rt.startedCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for sandbox to start")
	}

	// Cancel the run and verify terminal PhaseCanceled with zero verified outputs.
	snap, err := h.runner.Cancel(h.ctx, plan, "operator canceled build")
	if !errors.Is(err, os_build.ErrBuildCanceled) {
		t.Fatalf("cancel err = %v, want ErrBuildCanceled", err)
	}
	if snap.Phase != os_build.PhaseCanceled || snap.OutputsVerified {
		t.Fatalf("cancel snap phase=%s verified=%v, want canceled/false", snap.Phase, snap.OutputsVerified)
	}
	if _, promErr := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap, "images", "os/artifacts/qemu-x64", ts); promErr == nil {
		t.Fatal("expected promotion to fail on canceled run")
	}
}

// TestWholeBuildDeniedAccess verifies fail-closed refusal on missing read grant,
// missing write grant, Worker PolicyConsent denial, and missing sandbox backend.
func TestWholeBuildDeniedAccess(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()

	// Case 1: missing child Space read grant refuses input materialization.
	t.Run("missing-read-grant", func(t *testing.T) {
		rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
		h := newBuildHarness(t, harnessOptions{
			runtime: rt,
			policy: &os_build.ChildSpacePolicy{
				ChildSpaceID:        "child-no-read",
				ReadInputs:          map[string]struct{}{"os/fixture/src": {}},
				WriteOutputPrefixes: []string{"forge/job/os-"},
				AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			},
		})
		spec := seedParentWholeInputs(t, h, ts)
		if _, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts); !errors.Is(err, os_build.ErrAccessDenied) {
			t.Fatalf("materialize err = %v, want ErrAccessDenied", err)
		}
	})

	// Case 2: missing child Space write grant refuses submission before creating a Job.
	t.Run("missing-write-grant", func(t *testing.T) {
		rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
		h := newBuildHarness(t, harnessOptions{
			runtime: rt,
			policy: &os_build.ChildSpacePolicy{
				ChildSpaceID:        "child-no-write",
				ReadInputs:          map[string]struct{}{"os/fixture/src": {}, "os/fixture/cfg": {}},
				WriteOutputPrefixes: []string{"forge/job/other-"},
				AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			},
		})
		spec := seedParentWholeInputs(t, h, ts)
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := os_build.PlanWholeBuild(spec, "run-no-write", h.child.Policy.ChildSpaceID, matInputs)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts)
		if !errors.Is(err, os_build.ErrAccessDenied) || snap.Phase != os_build.PhaseAccessDenied {
			t.Fatalf("submit = (%s, %v), want (access_denied, ErrAccessDenied)", snap.Phase, err)
		}
	})

	// Case 3: Worker PolicyConsent denial fails closed with zero sandbox starts.
	t.Run("worker-consent-denied", func(t *testing.T) {
		rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
		h := newBuildHarness(t, harnessOptions{runtime: rt, consent: denyConsent{}})
		spec := seedParentWholeInputs(t, h, ts)
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := os_build.PlanWholeBuild(spec, "run-denied-consent", h.child.Policy.ChildSpaceID, matInputs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		snap, err := h.runner.Wait(h.ctx, plan)
		if !errors.Is(err, os_build.ErrAccessDenied) || snap.Phase != os_build.PhaseAccessDenied || snap.OutputsVerified {
			t.Fatalf("wait = (%s, verified=%v, err=%v), want access_denied/false", snap.Phase, snap.OutputsVerified, err)
		}
		if rt.Starts() != 0 {
			t.Fatalf("consent denial still launched %d sandboxes", rt.Starts())
		}
	})

	// Case 4: missing sandbox backend fails closed without falling back to host Make.
	t.Run("missing-backend", func(t *testing.T) {
		h := newBuildHarness(t, harnessOptions{runtime: nil})
		spec := seedParentWholeInputs(t, h, ts)
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := os_build.PlanWholeBuild(spec, "run-no-backend", h.child.Policy.ChildSpaceID, matInputs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		snap, err := h.runner.Wait(h.ctx, plan)
		if err == nil || snap.Phase == os_build.PhaseSucceeded || snap.OutputsVerified {
			t.Fatalf("missing backend unexpectedly succeeded: %+v, err=%v", snap, err)
		}
	})
}

// TestWholeBuildWorkerLoss verifies that losing the Worker mid-execution
// surfaces PhaseWorkerLost without reporting false success or promoting.
func TestWholeBuildWorkerLoss(t *testing.T) {
	// Launch a blocking sandbox and kill the Worker once execution begins.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	rt.blockCh = make(chan struct{})
	rt.startedCh = make(chan string, 4)
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "run-worker-loss", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	lostCh := make(chan struct{})
	h.runner.SetWorkerLostChannel(lostCh)
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rt.startedCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for sandbox to start")
	}
	go func() {
		h.stopWorker()
		close(lostCh)
	}()

	// Wait must report PhaseWorkerLost and ErrWorkerLost with zero verified outputs.
	snap, err := h.runner.Wait(h.ctx, plan)
	if !errors.Is(err, os_build.ErrWorkerLost) || snap.Phase != os_build.PhaseWorkerLost || snap.OutputsVerified {
		t.Fatalf("worker loss = (%s, verified=%v, err=%v), want worker_lost/false/ErrWorkerLost", snap.Phase, snap.OutputsVerified, err)
	}
}

// TestWholeBuildFailedCompile verifies that a non-zero compile exit retains
// diagnostics, keeps partial output_trees private, blocks assembly, and fails.
func TestWholeBuildFailedCompile(t *testing.T) {
	// Configure the scripted runtime so compile writes partial files and exits 2.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(true))
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "run-fail-compile", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}

	// Wait must report PhaseFailed, keep compile's built tree unpublished, and skip assemble.
	snap, err := h.runner.Wait(h.ctx, plan)
	if !errors.Is(err, os_build.ErrBuildFailed) || snap.Phase != os_build.PhaseFailed || snap.OutputsVerified {
		t.Fatalf("failed compile = (%s, verified=%v, err=%v), want failed/false", snap.Phase, snap.OutputsVerified, err)
	}
	compileTask := snap.Tasks["compile"]
	if compileTask == nil || !compileTask.Failed {
		t.Fatalf("expected compile task failed, got %+v", compileTask)
	}
	if _, leaked := compileTask.OutputRefs["built"]; leaked {
		t.Fatal("partial built output_tree leaked on non-zero compile exit")
	}
	if len(compileTask.Logs) == 0 {
		t.Fatal("expected diagnostic log entries retained on failed compile")
	}
	assembleTask := snap.Tasks["assemble"]
	if assembleTask != nil && assembleTask.PassCount != 0 {
		t.Fatalf("assemble ran %d passes after failed compile, want 0", assembleTask.PassCount)
	}
	if _, promErr := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap, "images", "os/artifacts/qemu-x64", ts); promErr == nil {
		t.Fatal("expected promotion refused on failed compile")
	}
}
