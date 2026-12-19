package os_build_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// sampleShowInfoV1 models a realistic 7-package Buildroot show-info graph
// (host-skeleton -> toolchain -> zlib -> openssl -> curl, busybox, extra-tool).
const sampleShowInfoV1 = `{
  "host-skeleton": {"type":"host","name":"skeleton","virtual":false,"version":"2026.08","dependencies":[],"reverse_dependencies":["toolchain"]},
  "toolchain": {"type":"target","name":"toolchain","virtual":true,"version":"2026.08","dependencies":["host-skeleton"],"reverse_dependencies":["zlib","busybox","extra-tool"]},
  "zlib": {"type":"target","name":"zlib","virtual":false,"version":"1.3.1","hashes":["package/zlib/zlib.hash"],"downloads":[{"source":"zlib-1.3.1.tar.xz","uris":["https://zlib.net"]}],"install_target":true,"install_staging":true,"dependencies":["toolchain"],"reverse_dependencies":["openssl","busybox"]},
  "openssl": {"type":"target","name":"openssl","virtual":false,"version":"3.3.0","hashes":["package/openssl/openssl.hash"],"downloads":[{"source":"openssl-3.3.0.tar.gz","uris":["https://openssl.org"]}],"install_target":true,"install_staging":true,"dependencies":["zlib"],"reverse_dependencies":["curl"]},
  "curl": {"type":"target","name":"curl","virtual":false,"version":"8.9.0","hashes":["package/curl/curl.hash"],"downloads":[{"source":"curl-8.9.0.tar.xz","uris":["https://curl.se"]}],"install_target":true,"dependencies":["openssl"],"reverse_dependencies":[]},
  "busybox": {"type":"target","name":"busybox","virtual":false,"version":"1.38.0","hashes":["package/busybox/busybox.hash"],"patches":["package/busybox/0001-fix.patch"],"downloads":[{"source":"busybox-1.38.0.tar.bz2","uris":["https://busybox.net"]}],"install_target":true,"dependencies":["toolchain","zlib"],"reverse_dependencies":[]},
  "extra-tool": {"type":"target","name":"extra-tool","virtual":false,"version":"1.0.0","install_target":true,"dependencies":["toolchain"],"reverse_dependencies":[]}
}`

// sampleShowInfoZlibBump bumps zlib version from 1.3.1 to 1.3.2.
const sampleShowInfoZlibBump = `{
  "host-skeleton": {"type":"host","name":"skeleton","virtual":false,"version":"2026.08","dependencies":[],"reverse_dependencies":["toolchain"]},
  "toolchain": {"type":"target","name":"toolchain","virtual":true,"version":"2026.08","dependencies":["host-skeleton"],"reverse_dependencies":["zlib","busybox","extra-tool"]},
  "zlib": {"type":"target","name":"zlib","virtual":false,"version":"1.3.2","hashes":["package/zlib/zlib.hash"],"downloads":[{"source":"zlib-1.3.2.tar.xz","uris":["https://zlib.net"]}],"install_target":true,"install_staging":true,"dependencies":["toolchain"],"reverse_dependencies":["openssl","busybox"]},
  "openssl": {"type":"target","name":"openssl","virtual":false,"version":"3.3.0","hashes":["package/openssl/openssl.hash"],"downloads":[{"source":"openssl-3.3.0.tar.gz","uris":["https://openssl.org"]}],"install_target":true,"install_staging":true,"dependencies":["zlib"],"reverse_dependencies":["curl"]},
  "curl": {"type":"target","name":"curl","virtual":false,"version":"8.9.0","hashes":["package/curl/curl.hash"],"downloads":[{"source":"curl-8.9.0.tar.xz","uris":["https://curl.se"]}],"install_target":true,"dependencies":["openssl"],"reverse_dependencies":[]},
  "busybox": {"type":"target","name":"busybox","virtual":false,"version":"1.38.0","hashes":["package/busybox/busybox.hash"],"patches":["package/busybox/0001-fix.patch"],"downloads":[{"source":"busybox-1.38.0.tar.bz2","uris":["https://busybox.net"]}],"install_target":true,"dependencies":["toolchain","zlib"],"reverse_dependencies":[]},
  "extra-tool": {"type":"target","name":"extra-tool","virtual":false,"version":"1.0.0","install_target":true,"dependencies":["toolchain"],"reverse_dependencies":[]}
}`

// sampleShowInfoRemoved removes extra-tool from the enabled graph.
const sampleShowInfoRemoved = `{
  "host-skeleton": {"type":"host","name":"skeleton","virtual":false,"version":"2026.08","dependencies":[],"reverse_dependencies":["toolchain"]},
  "toolchain": {"type":"target","name":"toolchain","virtual":true,"version":"2026.08","dependencies":["host-skeleton"],"reverse_dependencies":["zlib","busybox"]},
  "zlib": {"type":"target","name":"zlib","virtual":false,"version":"1.3.2","hashes":["package/zlib/zlib.hash"],"downloads":[{"source":"zlib-1.3.2.tar.xz","uris":["https://zlib.net"]}],"install_target":true,"install_staging":true,"dependencies":["toolchain"],"reverse_dependencies":["openssl","busybox"]},
  "openssl": {"type":"target","name":"openssl","virtual":false,"version":"3.3.0","hashes":["package/openssl/openssl.hash"],"downloads":[{"source":"openssl-3.3.0.tar.gz","uris":["https://openssl.org"]}],"install_target":true,"install_staging":true,"dependencies":["zlib"],"reverse_dependencies":["curl"]},
  "curl": {"type":"target","name":"curl","virtual":false,"version":"8.9.0","hashes":["package/curl/curl.hash"],"downloads":[{"source":"curl-8.9.0.tar.xz","uris":["https://curl.se"]}],"install_target":true,"dependencies":["openssl"],"reverse_dependencies":[]},
  "busybox": {"type":"target","name":"busybox","virtual":false,"version":"1.38.0","hashes":["package/busybox/busybox.hash"],"patches":["package/busybox/0001-fix.patch"],"downloads":[{"source":"busybox-1.38.0.tar.bz2","uris":["https://busybox.net"]}],"install_target":true,"dependencies":["toolchain","zlib"],"reverse_dependencies":[]}
}`

// newGraphBuildHandler executes package and assemble sandbox steps deterministically
// over read-only predecessor mounts.
func newGraphBuildHandler() scriptedSandboxHandler {
	return func(_ context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		env := req.Spec.GetEnv()
		switch env["SW_STEP"] {
		case "package":
			// Compose a deterministic package output derived from its inputs and predecessor outputs.
			pkgName := env["SW_PKG_NAME"]
			var buf strings.Builder
			buf.WriteString("pkg=" + pkgName + "\n")
			buf.WriteString("ver=" + env["SW_PKG_VERSION"] + "\n")
			buf.WriteString("input=" + env["SW_PKG_INPUT_DIGEST"] + "\n")
			buf.WriteString("global=" + env["SW_GLOBAL_CFG_DIGEST"] + "\n")
			depTargets := make([]string, 0)
			for tgt := range inMounts {
				if strings.HasPrefix(tgt, "/tmp/in/deps/") {
					depTargets = append(depTargets, tgt)
				}
			}
			slices.Sort(depTargets)
			for _, tgt := range depTargets {
				depName := strings.TrimPrefix(tgt, "/tmp/in/deps/")
				data, err := os.ReadFile(filepath.Join(inMounts[tgt], "packages", depName+".stamp"))
				if err != nil {
					return 1, "missing predecessor stamp for " + depName, nil
				}
				buf.WriteString("dep(" + depName + ")=" + strings.ReplaceAll(string(data), "\n", ";") + "\n")
			}
			if err := writeFileRel(outDir, "pkg/packages/"+pkgName+".stamp", []byte(buf.String()), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "pkg.log", []byte("built "+pkgName+"\n"), 0o644); err != nil {
				return 1, err.Error(), nil
			}
			return 0, "built " + pkgName + "\n", nil

		case "assemble":
			// Merge all mounted package trees in declared order into /tmp/out/images.
			pkgTargets := make([]string, 0)
			for tgt := range inMounts {
				if strings.HasPrefix(tgt, "/tmp/in/pkgs/") {
					pkgTargets = append(pkgTargets, tgt)
				}
			}
			slices.Sort(pkgTargets)
			for _, tgt := range pkgTargets {
				pkgDir := filepath.Join(inMounts[tgt], "packages")
				entries, err := os.ReadDir(pkgDir)
				if err != nil {
					return 1, err.Error(), nil
				}
				for _, e := range entries {
					data, err := os.ReadFile(filepath.Join(pkgDir, e.Name()))
					if err != nil {
						return 1, err.Error(), nil
					}
					if err := writeFileRel(outDir, "images/packages/"+e.Name(), data, 0o644); err != nil {
						return 1, err.Error(), nil
					}
				}
			}
			manifest := []byte(`{"graph":"` + env["SW_GRAPH_DIGEST"] + `","packages":"` + env["SW_PKG_ORDER"] + `"}`)
			if err := writeFileRel(outDir, "images/manifest.json", manifest, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			if err := writeFileRel(outDir, "manifest.json", manifest, 0o644); err != nil {
				return 1, err.Error(), nil
			}
			return 0, "assembled graph\n", nil
		default:
			return 1, "unexpected step " + env["SW_STEP"], nil
		}
	}
}

// collectCacheFromSnapshot builds the ReuseKey -> CachedArtifact map from a
// completed graph run snapshot.
func collectCacheFromSnapshot(plan *os_build.Plan, snap *os_build.RunSnapshot) map[string]os_build_showinfo.CachedArtifact {
	out := make(map[string]os_build_showinfo.CachedArtifact, len(plan.Order))
	for _, stepName := range plan.Order {
		step := plan.Steps[stepName]
		if step.Kind != os_build.StepKindPackage {
			continue
		}
		tsSnap := snap.Tasks[stepName]
		art := snap.Artifacts[stepName+"/pkg"]
		if tsSnap == nil || art == nil {
			continue
		}
		out[step.ReuseKey] = os_build_showinfo.CachedArtifact{
			ReuseKey:      step.ReuseKey,
			TaskKey:       step.TaskKey,
			OutputRootRef: art.RootRef,
			OutputDigest:  art.Digest,
		}
	}
	return out
}

// TestGraphBuildInvalidationMatrixAndParity exercises Acceptance 3 end-to-end:
// BusyBox subgraph from predecessors, full cold graph, leaf change, library
// change, global option change, package removal, preview-vs-execution audit,
// and whole-vs-graph tree parity comparison.
func TestGraphBuildInvalidationMatrixAndParity(t *testing.T) {
	// Set up isolated Spaces, pinned inputs, and scripted Forge Sandbox Worker.
	rt := newScriptedSandboxRuntime(newGraphBuildHandler())
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	spec.Mode = os_build.BuildModeGraph
	spec.RequiredOutputs = []string{"manifest.json", "packages/busybox.stamp"}
	spec.RequiredImages = nil
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	basePins := func(globalCfg, busyboxPatch string) *os_build_showinfo.BuildPins {
		return &os_build_showinfo.BuildPins{
			GlobalConfigDigest:   globalCfg,
			BuildrootRevision:    spec.BuildrootRevision,
			SkiffOSRevision:      spec.SkiffOSRevision,
			ContainerImageDigest: spec.ContainerImageDigest,
			BuildEnvDigest:       spec.BuildEnvDigest,
			ResolverVersion:      spec.ResolverVersion,
			PatchDigests:         map[string]string{"package/busybox/0001-fix.patch": busyboxPatch},
		}
	}

	// Step A: Build BusyBox subgraph alone from its transitive predecessor trees.
	fullV1, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), basePins("cfg-1", "bb-patch-1"))
	if err != nil {
		t.Fatal(err)
	}
	bbSub, err := fullV1.Subgraph([]string{"busybox"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(bbSub.Order, []string{"host-skeleton", "toolchain", "zlib", "busybox"}) {
		t.Fatalf("busybox subgraph order = %v", bbSub.Order)
	}
	bbPlan, err := os_build.PlanGraphBuild(spec, "bb-sub", h.child.Policy.ChildSpaceID, matInputs, bbSub, nil, nil, os_build.GraphPlanOptions{RequestedPackages: []string{"busybox"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, bbPlan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	bbSnap, err := h.runner.Wait(h.ctx, bbPlan)
	if err != nil {
		t.Fatalf("wait busybox subgraph: %v", err)
	}
	if _, err := os_build.AuditGraphRun(bbPlan, bbSnap); err != nil {
		t.Fatalf("audit busybox subgraph: %v", err)
	}

	// Step B: Full cold graph build (reuses the 4 already-built BusyBox subgraph packages!).
	cache := collectCacheFromSnapshot(bbPlan, bbSnap)
	planV1, err := os_build.PlanGraphBuild(spec, "full-v1", h.child.Policy.ChildSpaceID, matInputs, fullV1, bbSub, cache, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if planV1.Preview.ReuseCount != 4 || planV1.Preview.BuildCount != 3 {
		t.Fatalf("full-v1 preview reuse=%d build=%d, want 4/3", planV1.Preview.ReuseCount, planV1.Preview.BuildCount)
	}
	if _, err := h.runner.Submit(h.ctx, planV1, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snapV1, err := h.runner.Wait(h.ctx, planV1)
	if err != nil {
		t.Fatalf("wait full-v1: %v", err)
	}
	if _, err := os_build.AuditGraphRun(planV1, snapV1); err != nil {
		t.Fatalf("audit full-v1: %v", err)
	}
	cache = collectCacheFromSnapshot(planV1, snapV1)

	// Step C: Leaf change (busybox patch digest) -> ONLY busybox rebuilds; 6 packages reuse!
	fullLeaf, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), basePins("cfg-1", "bb-patch-2"))
	if err != nil {
		t.Fatal(err)
	}
	planLeaf, err := os_build.PlanGraphBuild(spec, "leaf-bb", h.child.Policy.ChildSpaceID, matInputs, fullLeaf, fullV1, cache, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if planLeaf.Preview.ReuseCount != 6 || planLeaf.Preview.BuildCount != 1 {
		t.Fatalf("leaf change preview reuse=%d build=%d, want 6/1", planLeaf.Preview.ReuseCount, planLeaf.Preview.BuildCount)
	}
	if _, err := h.runner.Submit(h.ctx, planLeaf, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snapLeaf, err := h.runner.Wait(h.ctx, planLeaf)
	if err != nil {
		t.Fatalf("wait leaf-bb: %v", err)
	}
	if audit, err := os_build.AuditGraphRun(planLeaf, snapLeaf); err != nil || audit.ReusedCount != 6 || audit.CompiledCount != 1 {
		t.Fatalf("audit leaf-bb = (%+v, %v), want reused=6 compiled=1", audit, err)
	}
	cache = collectCacheFromSnapshot(planLeaf, snapLeaf)

	// Step D: Library change (zlib 1.3.1 -> 1.3.2) -> zlib, openssl, curl, busybox rebuild; 3 reuse!
	fullLib, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoZlibBump), basePins("cfg-1", "bb-patch-2"))
	if err != nil {
		t.Fatal(err)
	}
	planLib, err := os_build.PlanGraphBuild(spec, "lib-zlib", h.child.Policy.ChildSpaceID, matInputs, fullLib, fullLeaf, cache, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if planLib.Preview.ReuseCount != 3 || planLib.Preview.BuildCount != 4 {
		t.Fatalf("lib change preview reuse=%d build=%d, want 3/4", planLib.Preview.ReuseCount, planLib.Preview.BuildCount)
	}
	if _, err := h.runner.Submit(h.ctx, planLib, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snapLib, err := h.runner.Wait(h.ctx, planLib)
	if err != nil {
		t.Fatalf("wait lib-zlib: %v", err)
	}
	if audit, err := os_build.AuditGraphRun(planLib, snapLib); err != nil || audit.ReusedCount != 3 || audit.CompiledCount != 4 {
		t.Fatalf("audit lib-zlib = (%+v, %v), want reused=3 compiled=4", audit, err)
	}
	cache = collectCacheFromSnapshot(planLib, snapLib)

	// Step E: Global option change -> all 7 packages rebuild!
	fullGlobal, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoZlibBump), basePins("cfg-2-global", "bb-patch-2"))
	if err != nil {
		t.Fatal(err)
	}
	planGlobal, err := os_build.PlanGraphBuild(spec, "global-opt", h.child.Policy.ChildSpaceID, matInputs, fullGlobal, fullLib, cache, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if planGlobal.Preview.ReuseCount != 0 || planGlobal.Preview.BuildCount != 7 {
		t.Fatalf("global change preview reuse=%d build=%d, want 0/7", planGlobal.Preview.ReuseCount, planGlobal.Preview.BuildCount)
	}
	if _, err := h.runner.Submit(h.ctx, planGlobal, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snapGlobal, err := h.runner.Wait(h.ctx, planGlobal)
	if err != nil {
		t.Fatalf("wait global-opt: %v", err)
	}
	if audit, err := os_build.AuditGraphRun(planGlobal, snapGlobal); err != nil || audit.ReusedCount != 0 || audit.CompiledCount != 7 {
		t.Fatalf("audit global-opt = (%+v, %v), want reused=0 compiled=7", audit, err)
	}
	cache = collectCacheFromSnapshot(planGlobal, snapGlobal)

	// Step F: Package removal (drop extra-tool) -> remaining 6 reuse, extra-tool vanishes from images!
	fullRemoved, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoRemoved), basePins("cfg-2-global", "bb-patch-2"))
	if err != nil {
		t.Fatal(err)
	}
	planRemoved, err := os_build.PlanGraphBuild(spec, "remove-pkg", h.child.Policy.ChildSpaceID, matInputs, fullRemoved, fullGlobal, cache, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(planRemoved.Preview.RemovedPackages, []string{"extra-tool"}) {
		t.Fatalf("removed packages = %v, want [extra-tool]", planRemoved.Preview.RemovedPackages)
	}
	if _, err := h.runner.Submit(h.ctx, planRemoved, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snapRemoved, err := h.runner.Wait(h.ctx, planRemoved)
	if err != nil {
		t.Fatalf("wait remove-pkg: %v", err)
	}
	if audit, err := os_build.AuditGraphRun(planRemoved, snapRemoved); err != nil || audit.ReusedCount != 6 || audit.CompiledCount != 0 {
		t.Fatalf("audit remove-pkg = (%+v, %v), want reused=6 compiled=0", audit, err)
	}
	if _, stillThere := snapRemoved.Artifacts["images"].FindEntry("packages/extra-tool.stamp"); stillThere {
		t.Fatal("removed package extra-tool.stamp leaked into assembled images tree")
	}

	// Step G: Verify CompareUnixFSTrees detects identical parity and accounts for normalized volatile bytes.
	cleanRunPlan, err := os_build.PlanGraphBuild(spec, "clean-parity", h.child.Policy.ChildSpaceID, matInputs, fullRemoved, nil, nil, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, cleanRunPlan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	cleanSnap, err := h.runner.Wait(h.ctx, cleanRunPlan)
	if err != nil {
		t.Fatalf("wait clean-parity: %v", err)
	}
	diff := os_build.CompareUnixFSTrees(snapRemoved.Artifacts["images"], cleanSnap.Artifacts["images"], nil)
	if !diff.Identical {
		t.Fatalf("clean vs incremental graph parity diff = %+v, want identical", diff)
	}
}
