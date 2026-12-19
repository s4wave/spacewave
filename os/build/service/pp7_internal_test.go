package os_build_service

import (
	"maps"
	"slices"
	"testing"
	"time"

	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestPP7DefaultRequiredOutputsAndRunRecordRoundTrip verifies board-aware
// default required outputs, non-stub MinBytes floors, and BuildRunRecord
// round-tripping of RequiredImages, RequireShowInfo, and ShowInfoPins.
func TestPP7DefaultRequiredOutputsAndRunRecordRoundTrip(t *testing.T) {
	// Verify board and target_arch mapping covers x86, ARM64, RISC-V, and ARM32.
	if got := defaultRequiredOutputs(&os_workspace.SkiffOSWorkspace{Board: "pi/4"}); !slices.Equal(got, []string{"Image", "rootfs.cpio"}) {
		t.Fatalf("pi/4 defaults = %v, want [Image rootfs.cpio]", got)
	}
	if got := defaultRequiredOutputs(&os_workspace.SkiffOSWorkspace{
		Board:         "custom/board",
		SystemSources: &os_workspace.SystemSourcesConfig{TargetArch: "riscv64"},
	}); !slices.Equal(got, []string{"Image", "rootfs.cpio"}) {
		t.Fatalf("riscv64 defaults = %v, want [Image rootfs.cpio]", got)
	}
	if got := defaultRequiredOutputs(&os_workspace.SkiffOSWorkspace{
		Board:         "custom/board",
		SystemSources: &os_workspace.SystemSourcesConfig{TargetArch: "armhf"},
	}); !slices.Equal(got, []string{"rootfs.cpio", "zImage"}) {
		t.Fatalf("armhf defaults = %v, want [rootfs.cpio zImage]", got)
	}
	if got := defaultRequiredOutputs(&os_workspace.SkiffOSWorkspace{Board: "intel/x64"}); !slices.Equal(got, []string{"bzImage", "rootfs.cpio"}) {
		t.Fatalf("intel/x64 defaults = %v, want [bzImage rootfs.cpio]", got)
	}

	// Verify buildRunRecord -> planFromRunRecord preserves RequiredImages,
	// RequireShowInfo, and all ShowInfoPins scalar and PP6 map fields.
	origPlan := &os_build.Plan{
		RunID:             "run-pp7-roundtrip",
		JobKey:            "forge/job/os-whole-run-pp7-roundtrip",
		Mode:              os_build.BuildModeWhole,
		WorkspaceKey:      "os/workspace/pp7-whole",
		WorkspaceRevision: 3,
		InputDigest:       "in-digest",
		PlanDigest:        "plan-digest",
		ChildSpaceID:      "child-space-pp7",
		PrimaryOutputStep: "assemble",
		PrimaryOutputTree: "images",
		RequiredOutputs:   []string{"bzImage", "rootfs.cpio"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: minKernelImageBytes},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: minArchiveImageBytes},
		},
		RequireShowInfo: true,
		ShowInfoPins: &os_build_showinfo.BuildPins{
			GlobalConfigDigest:   "cfg-digest",
			BuildrootRevision:    "br-rev",
			SkiffOSRevision:      "skiff-rev",
			ContainerImageDigest: "img-digest",
			BuildEnvDigest:       "env-digest",
			ResolverVersion:      "os-build-service/v1",
			PackageConfigDigests: map[string]string{"busybox": "pkg-cfg-1"},
			PatchDigests:         map[string]string{"patches/busybox/0001.patch": "patch-1"},
			HashFileDigests:      map[string]string{"package/busybox/busybox.hash": "hash-1"},
			SourceDigests:        map[string]string{"busybox-1.38.0.tar.bz2": "src-1"},
		},
	}
	rec := buildRunRecord(origPlan, "parent-space", "device/d1", "worker/w1", "forge/cluster/c1", nil, false, time.Unix(1700000000, 0).UTC())
	restored := planFromRunRecord(rec)
	if !restored.RequireShowInfo {
		t.Fatalf("restored RequireShowInfo = false, want true")
	}
	if !slices.Equal(restored.RequiredImages, origPlan.RequiredImages) {
		t.Fatalf("restored RequiredImages = %+v, want %+v", restored.RequiredImages, origPlan.RequiredImages)
	}
	if restored.ShowInfoPins == nil {
		t.Fatalf("restored ShowInfoPins is nil")
	}
	if restored.ShowInfoPins.GlobalConfigDigest != origPlan.ShowInfoPins.GlobalConfigDigest ||
		restored.ShowInfoPins.BuildrootRevision != origPlan.ShowInfoPins.BuildrootRevision ||
		restored.ShowInfoPins.SkiffOSRevision != origPlan.ShowInfoPins.SkiffOSRevision ||
		restored.ShowInfoPins.ContainerImageDigest != origPlan.ShowInfoPins.ContainerImageDigest ||
		restored.ShowInfoPins.BuildEnvDigest != origPlan.ShowInfoPins.BuildEnvDigest ||
		restored.ShowInfoPins.ResolverVersion != origPlan.ShowInfoPins.ResolverVersion ||
		!maps.Equal(restored.ShowInfoPins.PackageConfigDigests, origPlan.ShowInfoPins.PackageConfigDigests) ||
		!maps.Equal(restored.ShowInfoPins.PatchDigests, origPlan.ShowInfoPins.PatchDigests) ||
		!maps.Equal(restored.ShowInfoPins.HashFileDigests, origPlan.ShowInfoPins.HashFileDigests) ||
		!maps.Equal(restored.ShowInfoPins.SourceDigests, origPlan.ShowInfoPins.SourceDigests) {
		t.Fatalf("restored ShowInfoPins mismatch: got %+v, want %+v", restored.ShowInfoPins, origPlan.ShowInfoPins)
	}

	// Verify legacy BuildRunRecord without RequiredImages still derives fail-closed defaults.
	legacyRec := rec.CloneVT()
	legacyRec.RequiredImages = nil
	legacyPlan := planFromRunRecord(legacyRec)
	if !slices.Equal(legacyPlan.RequiredImages, origPlan.RequiredImages) {
		t.Fatalf("legacy RequiredImages fallback = %+v, want %+v", legacyPlan.RequiredImages, origPlan.RequiredImages)
	}
}
