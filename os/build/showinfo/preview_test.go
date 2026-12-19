package os_build_showinfo

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// cacheAllNodes constructs a populated cache map with valid outputs for every package in graph.
func cacheAllNodes(graph *PackageGraph) map[string]CachedArtifact {
	cache := make(map[string]CachedArtifact, len(graph.Order))
	for _, name := range graph.Order {
		node := graph.Nodes[name]
		cache[node.ReuseKey] = CachedArtifact{
			ReuseKey:      node.ReuseKey,
			TaskKey:       "task-" + name,
			OutputRootRef: "ref-" + name,
			OutputDigest:  "digest-" + name,
		}
	}
	return cache
}

// findPreviewNode locates a node by name inside plan or fails the test.
func findPreviewNode(t *testing.T, plan *PreviewPlan, name string) *PreviewNode {
	t.Helper()
	for _, node := range plan.Nodes {
		if node.Name == name {
			return node
		}
	}
	t.Fatalf("preview node %s not found", name)
	return nil
}

// TestBuildPreviewInvalidationCases verifies leaf, library, global config/env, and removal cases.
func TestBuildPreviewInvalidationCases(t *testing.T) {
	// Build the baseline graph and populate a full cache for all 9 packages.
	basePins := testBuildPins()
	baseGraph, err := ParseShowInfo([]byte(sampleShowInfoJSON), basePins)
	if err != nil {
		t.Fatalf("ParseShowInfo baseline failed: %v", err)
	}
	cache := cacheAllNodes(baseGraph)

	// Case 1: Leaf change on app-extra package config invalidates only app-extra.
	leafPins := testBuildPins()
	leafPins.PackageConfigDigests["app-extra"] = "app-extra-cfg-v2"
	leafGraph, err := ParseShowInfo([]byte(sampleShowInfoJSON), leafPins)
	if err != nil {
		t.Fatalf("ParseShowInfo leaf failed: %v", err)
	}
	leafPlan, err := BuildPreview(leafGraph, baseGraph, cache, nil, nil)
	if err != nil {
		t.Fatalf("BuildPreview leaf failed: %v", err)
	}
	if leafPlan.BuildCount != 1 || leafPlan.ReuseCount != 8 {
		t.Fatalf("leaf change: expected 1 build and 8 reuse, got %d build and %d reuse", leafPlan.BuildCount, leafPlan.ReuseCount)
	}
	appNode := findPreviewNode(t, leafPlan, "app-extra")
	if appNode.Action != PreviewActionBuild || !slices.Equal(appNode.Reasons, []InvalidationReason{ReasonPackageInputChanged}) {
		t.Fatalf("unexpected app-extra preview node: action=%s reasons=%v", appNode.Action, appNode.Reasons)
	}

	// Case 2: Library patch change on openssl invalidates openssl and its reverse closure only.
	libPins := testBuildPins()
	libPins.PatchDigests["external/patches/openssl/0001-deterministic-build.patch"] = "patch-openssl-v2"
	libGraph, err := ParseShowInfo([]byte(sampleShowInfoJSON), libPins)
	if err != nil {
		t.Fatalf("ParseShowInfo lib failed: %v", err)
	}
	libPlan, err := BuildPreview(libGraph, baseGraph, cache, nil, nil)
	if err != nil {
		t.Fatalf("BuildPreview lib failed: %v", err)
	}
	if libPlan.BuildCount != 4 || libPlan.ReuseCount != 5 {
		t.Fatalf("lib change: expected 4 build and 5 reuse, got %d build and %d reuse", libPlan.BuildCount, libPlan.ReuseCount)
	}
	opensslNode := findPreviewNode(t, libPlan, "openssl")
	if !slices.Equal(opensslNode.Reasons, []InvalidationReason{ReasonPatchChanged}) {
		t.Fatalf("expected openssl patch_changed, got %v", opensslNode.Reasons)
	}
	busyboxNode := findPreviewNode(t, libPlan, "busybox")
	if busyboxNode.Action != PreviewActionBuild || !slices.Equal(busyboxNode.Reasons, []InvalidationReason{ReasonPredecessorChanged}) {
		t.Fatalf("expected busybox predecessor_changed, got action=%s reasons=%v", busyboxNode.Action, busyboxNode.Reasons)
	}
	if findPreviewNode(t, libPlan, "zlib").Action != PreviewActionReuse {
		t.Fatal("expected unrelated predecessor zlib to be reused")
	}

	// Case 3: Global config and build environment change invalidates every package.
	globalPins := testBuildPins()
	globalPins.GlobalConfigDigest = "cfg-digest-v2"
	globalPins.BuildEnvDigest = "env-digest-v2"
	globalGraph, err := ParseShowInfo([]byte(sampleShowInfoJSON), globalPins)
	if err != nil {
		t.Fatalf("ParseShowInfo global failed: %v", err)
	}
	globalPlan, err := BuildPreview(globalGraph, baseGraph, cache, nil, nil)
	if err != nil {
		t.Fatalf("BuildPreview global failed: %v", err)
	}
	if globalPlan.BuildCount != 9 || globalPlan.ReuseCount != 0 {
		t.Fatalf("global change: expected 9 build and 0 reuse, got %d build and %d reuse", globalPlan.BuildCount, globalPlan.ReuseCount)
	}
	expectedGlobalReasons := []InvalidationReason{ReasonBuildEnvChanged, ReasonGlobalConfigChanged}
	if !slices.Equal(findPreviewNode(t, globalPlan, "host-skeleton").Reasons, expectedGlobalReasons) {
		t.Fatalf("expected global reasons %v, got %v", expectedGlobalReasons, findPreviewNode(t, globalPlan, "host-skeleton").Reasons)
	}

	// Case 4: Removing app-extra records RemovedPackages and strips it from assembly hooks.
	trimmedGraph, err := baseGraph.Subgraph([]string{"rootfs-cpio"})
	if err != nil {
		t.Fatalf("Subgraph(rootfs-cpio) failed: %v", err)
	}
	hooks := []AssemblyStep{
		{
			Name:     "post-image-manifest",
			Kind:     "hook",
			Inputs:   []string{"busybox", "app-extra", "rootfs-cpio"},
			Required: true,
		},
	}
	removedPlan, err := BuildPreview(trimmedGraph, baseGraph, cache, nil, hooks)
	if err != nil {
		t.Fatalf("BuildPreview removed failed: %v", err)
	}
	if !slices.Equal(removedPlan.RemovedPackages, []string{"app-extra"}) {
		t.Fatalf("expected RemovedPackages [app-extra], got %v", removedPlan.RemovedPackages)
	}
	if removedPlan.ReuseCount != 8 || removedPlan.BuildCount != 0 {
		t.Fatalf("expected 8 reused and 0 built after removal, got %d reused and %d built", removedPlan.ReuseCount, removedPlan.BuildCount)
	}
	lastStep := removedPlan.AssemblySteps[len(removedPlan.AssemblySteps)-1]
	if lastStep.Name != "post-image-manifest" || slices.Contains(lastStep.Inputs, "app-extra") {
		t.Fatalf("expected app-extra stripped from hook inputs, got %+v", lastStep)
	}
}

// TestBuildPreviewUnknownCostAndEmptyCacheArtifact verifies cost honesty and cache validation.
func TestBuildPreviewUnknownCostAndEmptyCacheArtifact(t *testing.T) {
	// Parse the baseline graph and inject a cache entry lacking both OutputRootRef and OutputDigest.
	graph, err := ParseShowInfo([]byte(sampleShowInfoJSON), testBuildPins())
	if err != nil {
		t.Fatalf("ParseShowInfo failed: %v", err)
	}
	cache := cacheAllNodes(graph)
	bbKey := graph.Nodes["busybox"].ReuseKey
	cache[bbKey] = CachedArtifact{ReuseKey: bbKey, TaskKey: "task-empty"}

	// Build preview and confirm busybox is forced to BUILD and no node fabricates duration estimates.
	plan, err := BuildPreview(graph, nil, cache, nil, nil)
	if err != nil {
		t.Fatalf("BuildPreview failed: %v", err)
	}
	bbNode := findPreviewNode(t, plan, "busybox")
	if bbNode.Action != PreviewActionBuild || !slices.Equal(bbNode.Reasons, []InvalidationReason{ReasonNoCacheEntry}) {
		t.Fatalf("expected empty cache artifact to force build with no_cache_entry, got %s %v", bbNode.Action, bbNode.Reasons)
	}
	for _, node := range plan.Nodes {
		if node.EstimatedDurationKnown || node.EstimatedDurationSeconds != 0 {
			t.Fatalf("node %s fabricated duration estimate: known=%v secs=%d", node.Name, node.EstimatedDurationKnown, node.EstimatedDurationSeconds)
		}
	}
	if len(plan.RequiredDownloads) != 1 || plan.RequiredDownloads[0].Package != "busybox" || !plan.RequiredDownloads[0].HasHashFile {
		t.Fatalf("expected only busybox download requirement with hash file, got %+v", plan.RequiredDownloads)
	}
}

// TestVerifyExecutionAgainstPreview verifies matching and diverging execution audits.
func TestVerifyExecutionAgainstPreview(t *testing.T) {
	// Prepare a preview with 1 removed package (app-extra), 1 build (busybox), and 7 reused packages.
	baseGraph, err := ParseShowInfo([]byte(sampleShowInfoJSON), testBuildPins())
	if err != nil {
		t.Fatalf("ParseShowInfo baseline failed: %v", err)
	}
	nextPins := testBuildPins()
	nextPins.PackageConfigDigests["busybox"] = "busybox-cfg-v2"
	nextFull, err := ParseShowInfo([]byte(sampleShowInfoJSON), nextPins)
	if err != nil {
		t.Fatalf("ParseShowInfo next failed: %v", err)
	}
	trimmedNext, err := nextFull.Subgraph([]string{"rootfs-cpio"})
	if err != nil {
		t.Fatalf("Subgraph failed: %v", err)
	}
	cache := cacheAllNodes(baseGraph)
	plan, err := BuildPreview(trimmedNext, baseGraph, cache, nil, nil)
	if err != nil {
		t.Fatalf("BuildPreview failed: %v", err)
	}

	// Build matching actual execution records and confirm audit passes cleanly.
	actual := make([]ActualPackageExecution, 0, len(plan.Nodes))
	assembled := make([]string, 0, len(plan.Nodes))
	for _, node := range plan.Nodes {
		assembled = append(assembled, node.Name)
		if node.Action == PreviewActionReuse {
			actual = append(actual, ActualPackageExecution{
				Name:         node.Name,
				ReuseKey:     node.ReuseKey,
				Compiled:     false,
				Cached:       true,
				Passes:       0,
				OutputDigest: node.Cached.OutputDigest,
			})
		} else {
			actual = append(actual, ActualPackageExecution{
				Name:         node.Name,
				ReuseKey:     node.ReuseKey,
				Compiled:     true,
				Cached:       false,
				Passes:       1,
				OutputDigest: "fresh-" + node.Name,
			})
		}
	}
	audit, err := VerifyExecutionAgainstPreview(plan, actual, assembled)
	if err != nil {
		t.Fatalf("expected matching execution audit to pass, got %v", err)
	}
	if !audit.Matches || audit.ReusedCount != plan.ReuseCount || audit.CompiledCount != plan.BuildCount {
		t.Fatalf("unexpected passing audit: %+v", audit)
	}

	// Introduce four distinct violations: reused node compiled, build node skipped, unexpected pkg, removed pkg assembled.
	badActual := slices.Clone(actual)
	for i := range badActual {
		if badActual[i].Name == "openssl" {
			badActual[i].Compiled = true
			badActual[i].Passes = 1
		}
		if badActual[i].Name == "busybox" {
			badActual[i].Compiled = false
		}
	}
	badActual = append(badActual, ActualPackageExecution{
		Name:     "rogue-pkg",
		Compiled: true,
		Passes:   1,
	})
	badAssembled := append(slices.Clone(assembled), "app-extra")
	failAudit, err := VerifyExecutionAgainstPreview(plan, badActual, badAssembled)
	if !errors.Is(err, ErrExecutionMismatch) {
		t.Fatalf("expected ErrExecutionMismatch, got %v", err)
	}
	if failAudit.Matches || len(failAudit.Mismatches) < 4 {
		t.Fatalf("expected at least 4 mismatches, got %+v", failAudit)
	}
	joined := strings.Join(failAudit.Mismatches, "\n")
	for _, want := range []string{"openssl", "busybox", "rogue-pkg", "app-extra"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected mismatch mentioning %q in:\n%s", want, joined)
		}
	}
}
