package os_build

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// makeWholePlanToolRootFixture creates a minimal isolated ToolRoot directory,
// its pinned BuildSpec, and materialized BlockRefs for PlanWholeBuildWithVerifier.
func makeWholePlanToolRootFixture(t *testing.T) (*BuildSpec, map[string]*block.BlockRef) {
	// Populate a deterministic isolated ToolRoot on disk and compute its SHA-256 digest.
	t.Helper()
	rootDir := t.TempDir()
	binDir := filepath.Join(rootDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write sh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "tool-marker"), []byte("toolroot-v1\n"), 0o644); err != nil {
		t.Fatalf("write tool-marker: %v", err)
	}
	digest, err := ComputeToolRootDigest(rootDir)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest: %v", err)
	}

	// Build a valid whole-mode BuildSpec and matching materialized input ref.
	inputRef, err := block.BuildBlockRef([]byte("whole-plan-toolroot-input"), nil)
	if err != nil {
		t.Fatalf("BuildBlockRef: %v", err)
	}
	spec := &BuildSpec{
		WorkspaceKey:          "os/workspace/d7-whole",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"virt/qemu"},
		Mode:                  BuildModeWhole,
		SpaceID:               "01jtestspace00000000000000",
		ToolRoot:              &ToolRoot{HostPath: rootDir, Digest: digest},
		BuildrootRevision:     "br-rev-1",
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		BuildEnvDigest:        "env-digest-1",
		ResolverVersion:       "v1",
		Inputs: []PinnedInput{
			{Name: "buildroot", SourceKey: "os/sources/buildroot"},
		},
		RequiredOutputs: []string{"bzImage"},
		RequiredImages: []ImageRequirement{
			{Path: "bzImage", Format: ImageFormatLinuxBzImage, MinBytes: 1},
		},
	}
	return spec, map[string]*block.BlockRef{"buildroot": inputRef}
}

// TestPlanWholeBuildWithVerifierCachesUnchangedAndDetectsTamper verifies that
// PlanWholeBuildWithVerifier performs one cold full-content hash, reuses the
// Lstat metadata fingerprint with zero payload rereads when unchanged, and
// fails closed on same-size in-place tampering even when mtime is backdated.
func TestPlanWholeBuildWithVerifierCachesUnchangedAndDetectsTamper(t *testing.T) {
	// Construct an isolated ToolRoot fixture and a fresh ToolRootVerifier.
	spec, mat := makeWholePlanToolRootFixture(t)
	verifier := NewToolRootVerifier()
	resolved, err := filepath.EvalSymlinks(filepath.Clean(spec.ToolRoot.HostPath))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	// First whole-mode plan runs the cold full-content verify and caches one fingerprint.
	plan1, err := PlanWholeBuildWithVerifier(spec, "d7-cold-1", "01jchild000000000000000000", mat, verifier)
	if err != nil {
		t.Fatalf("cold PlanWholeBuildWithVerifier: %v", err)
	}
	key := toolRootCacheKey{resolvedPath: resolved, digest: spec.ToolRoot.Digest}
	verifier.mtx.Lock()
	cachedCount := len(verifier.fingerprints)
	cachedFP := verifier.fingerprints[key]
	verifier.mtx.Unlock()
	if cachedCount != 1 || cachedFP == "" {
		t.Fatalf("expected 1 cached ToolRoot fingerprint after cold plan, got count=%d fp=%q", cachedCount, cachedFP)
	}

	// Second whole-mode plan reuses the cached fingerprint and produces the same plan digest.
	plan2, err := PlanWholeBuildWithVerifier(spec, "d7-warm-2", "01jchild000000000000000000", mat, verifier)
	if err != nil {
		t.Fatalf("warm PlanWholeBuildWithVerifier: %v", err)
	}
	if plan2.InputDigest != plan1.InputDigest {
		t.Fatalf("warm plan InputDigest = %s, want %s", plan2.InputDigest, plan1.InputDigest)
	}

	// Prove warm hits perform zero payload rereads: a seeded mismatched digest hits
	// the Lstat cache without invoking ComputeToolRootDigest, whereas an unseeded
	// mismatched digest misses and fails closed with ErrToolRootDigestMismatch.
	fakeDigest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fakeSpec := *spec
	fakeSpec.ToolRoot = &ToolRoot{HostPath: spec.ToolRoot.HostPath, Digest: fakeDigest}
	if _, err := PlanWholeBuildWithVerifier(&fakeSpec, "d7-unseeded-miss", "01jchild000000000000000000", mat, verifier); !errors.Is(err, ErrToolRootDigestMismatch) {
		t.Fatalf("unseeded mismatched digest err = %v, want ErrToolRootDigestMismatch", err)
	}
	fakeKey := toolRootCacheKey{resolvedPath: resolved, digest: fakeDigest}
	verifier.mtx.Lock()
	verifier.fingerprints[fakeKey] = cachedFP
	verifier.mtx.Unlock()
	if _, err := PlanWholeBuildWithVerifier(&fakeSpec, "d7-zero-reread-hit", "01jchild000000000000000000", mat, verifier); err != nil {
		t.Fatalf("expected unchanged Lstat fingerprint cache hit with zero payload rereads, got %v", err)
	}

	// Tamper with a file in-place using the exact same byte length and backdate
	// its mtime; ctime change must invalidate both cached entries and fail closed.
	targetFile := filepath.Join(spec.ToolRoot.HostPath, "bin", "tool-marker")
	origInfo, err := os.Stat(targetFile)
	if err != nil {
		t.Fatalf("stat targetFile: %v", err)
	}
	origBytes, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("read targetFile: %v", err)
	}
	tampered := slices.Clone(origBytes)
	tampered[0] ^= 0x01
	if err := os.WriteFile(targetFile, tampered, origInfo.Mode().Perm()); err != nil {
		t.Fatalf("write tampered file: %v", err)
	}
	if err := os.Chtimes(targetFile, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatalf("backdate mtime: %v", err)
	}
	if _, err := PlanWholeBuildWithVerifier(spec, "d7-tampered", "01jchild000000000000000000", mat, verifier); !errors.Is(err, ErrToolRootDigestMismatch) {
		t.Fatalf("tampered PlanWholeBuildWithVerifier err = %v, want ErrToolRootDigestMismatch", err)
	}
	verifier.mtx.Lock()
	_, stillCached := verifier.fingerprints[key]
	verifier.mtx.Unlock()
	if stillCached {
		t.Fatal("expected failed verification to evict stale ToolRoot fingerprint")
	}

	// Confirm PlanWholeBuild (nil verifier) still delegates and rejects the tampered ToolRoot.
	if _, err := PlanWholeBuild(spec, "d7-nil-verifier", "01jchild000000000000000000", mat); !errors.Is(err, ErrToolRootDigestMismatch) {
		t.Fatalf("PlanWholeBuild on tampered ToolRoot err = %v, want ErrToolRootDigestMismatch", err)
	}
}
