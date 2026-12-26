package os_kconfig

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeFixtureFile creates parent directories and writes content into a tempdir fixture.
func writeFixtureFile(t *testing.T, root, relPath, content string) {
	t.Helper()

	// Create parent directories and write the fixture file bytes.
	fullPath := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", fullPath, err)
	}
	if err := os.WriteFile(fullPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", fullPath, err)
	}
}

// buildSkiffOSFixture creates a realistic read-only SkiffOS directory tree in t.TempDir.
func buildSkiffOSFixture(t *testing.T) (string, string) {
	t.Helper()

	// Populate base pre/post, configs, overrides, and an extra config root.
	root := t.TempDir()
	extraRoot := t.TempDir()

	writeFixtureFile(t, root, "configs-base/pre/kernel/pre", "CONFIG_NET=y\n")
	writeFixtureFile(t, root, "configs-base/post/kernel/post", "CONFIG_MODULES=y\n")
	writeFixtureFile(t, root, "overrides/buildroot/repo", "BR2_PACKAGE_JQ=y\n")
	writeFixtureFile(t, root, "overrides/workspaces/dev/kernel/ws", "CONFIG_WIREGUARD=m\n")

	writeFixtureFile(t, root, "configs/common/base/metadata/description", "Shared base layer\n")
	writeFixtureFile(t, root, "configs/common/base/buildroot/base", "BR2_PACKAGE_STRACE=y\n")
	if err := os.MkdirAll(filepath.Join(root, "configs/common/base/buildroot_ext"), 0o755); err != nil {
		t.Fatalf("mkdir buildroot_ext: %v", err)
	}

	writeFixtureFile(t, root, "configs/intel/x64/metadata/description", "Intel x86_64 base\n")
	writeFixtureFile(t, root, "configs/intel/x64/metadata/dependencies", "common/base\n")
	writeFixtureFile(t, root, "configs/intel/x64/kernel/x64", "CONFIG_WIRELESS=y\n")
	writeFixtureFile(t, root, "configs/intel/x64/buildroot/x64", "BR2_PACKAGE_RNG_TOOLS=y\n")
	if err := os.MkdirAll(filepath.Join(root, "configs/intel/x64/root_overlay"), 0o755); err != nil {
		t.Fatalf("mkdir root_overlay: %v", err)
	}

	writeFixtureFile(t, root, "configs/virt/qemu/metadata/description", "QEMU virtual machine\n")
	writeFixtureFile(t, root, "configs/virt/qemu/metadata/dependencies", "common/base\nutil/qemu-only\n")
	writeFixtureFile(t, root, "configs/virt/qemu/kernel/qemu", "# CONFIG_WIRELESS is not set\n")
	writeFixtureFile(t, root, "configs/virt/qemu/buildroot/qemu", "# BR2_PACKAGE_RNG_TOOLS is not set\n")
	if err := os.MkdirAll(filepath.Join(root, "configs/virt/qemu/buildroot_ext"), 0o755); err != nil {
		t.Fatalf("mkdir qemu buildroot_ext: %v", err)
	}

	writeFixtureFile(t, root, "configs/util/qemu-only/metadata/description", "QEMU-only helper\n")
	writeFixtureFile(t, root, "configs/util/qemu-only/busybox/bb", "CONFIG_ASH=y\n")
	writeFixtureFile(t, root, "configs/util/qemu-only/uboot/ub", "CONFIG_BOOTDELAY=0\n")

	// Place a higher-precedence layer in extraRoot shadowing configs/custom/ext.
	writeFixtureFile(t, root, "configs/custom/ext/metadata/description", "From main configs\n")
	writeFixtureFile(t, extraRoot, "custom/ext/metadata/description", "From extra root\n")

	return root, extraRoot
}

// TestLoadSkiffOSProjectAndSixStageResolve verifies read-only scanning, extra
// root precedence, 6-stage merge order, shared dependency deduplication,
// RequiredBy links, BuildFragmentLayers, BuildrootExternalDirs, and PlanDigest.
func TestLoadSkiffOSProjectAndSixStageResolve(t *testing.T) {
	// Load the fixture project with an extra config root.
	root, extraRoot := buildSkiffOSFixture(t)
	proj, err := LoadSkiffOSProject(root, []string{extraRoot})
	if err != nil {
		t.Fatalf("LoadSkiffOSProject failed: %v", err)
	}

	// Verify extraRoot took precedence over configs/ for custom/ext.
	if proj.Layers["custom/ext"].Description != "From extra root" {
		t.Fatalf("expected extraRoot precedence, got %q", proj.Layers["custom/ext"].Description)
	}
	if !proj.Layers["intel/x64"].HasRootOverlay || !proj.Layers["virt/qemu"].HasBuildrootExt {
		t.Fatal("expected root_overlay and buildroot_ext markers to be detected")
	}

	// Resolve intel/x64 and virt/qemu under workspace "dev".
	specs := []LayerSpec{
		{Name: "intel/x64", SourceObjectKey: "skiffos", SourceRevision: "rev1"},
		{Name: "virt/qemu", SourceObjectKey: "skiffos", SourceRevision: "rev1"},
	}
	plan, err := proj.ResolveLayers(specs, "dev")
	if err != nil {
		t.Fatalf("ResolveLayers failed: %v", err)
	}
	if plan.Blocked || len(plan.Diagnostics) != 0 {
		t.Fatalf("expected unblocked plan with no diagnostics, got blocked=%v diags=%+v", plan.Blocked, plan.Diagnostics)
	}

	// Verify exact enumerate_configs.sh effective merge order (each layer's
	// dependencies immediately precede that layer, so intel/x64 precedes virt/qemu's
	// private dependency util/qemu-only).
	wantOrder := []string{
		"configs-base/pre",
		"common/base",
		"intel/x64",
		"util/qemu-only",
		"virt/qemu",
		"overrides",
		"overrides/workspaces/dev",
		"configs-base/post",
	}
	gotOrder := effectiveLayerNames(plan)
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("effective order mismatch:\ngot:  %v\nwant: %v", gotOrder, wantOrder)
	}

	// Verify shared dependency common/base is deduplicated with sorted RequiredBy links.
	var commonLayer *ResolvedSkiffLayer
	for _, layer := range plan.EffectiveLayers {
		if layer.Name == "common/base" {
			commonLayer = layer
			break
		}
	}
	if commonLayer == nil || !slices.Equal(commonLayer.RequiredBy, []string{"intel/x64", "virt/qemu"}) {
		t.Fatalf("unexpected common/base RequiredBy: %+v", commonLayer)
	}

	// Verify BuildFragmentLayers and BuildrootExternalDirs preserve merge order.
	kernelLayers := plan.BuildFragmentLayers(KconfigDomain_KCONFIG_DOMAIN_LINUX)
	effectiveKernel, _, _, kernelDiags := MergeFragments(KconfigDomain_KCONFIG_DOMAIN_LINUX, kernelLayers)
	if effectiveKernel["CONFIG_WIRELESS"] != "n" || effectiveKernel["CONFIG_WIREGUARD"] != "m" || effectiveKernel["CONFIG_MODULES"] != "y" {
		t.Fatalf("unexpected merged kernel config: %+v", effectiveKernel)
	}
	if len(kernelDiags) != 1 || kernelDiags[0].Code != DiagnosticCode_DIAGNOSTIC_CODE_SHADOWED {
		t.Fatalf("expected 1 shadowing diagnostic for CONFIG_WIRELESS, got %+v", kernelDiags)
	}
	extDirs := plan.BuildrootExternalDirs()
	if len(extDirs) != 2 {
		t.Fatalf("expected 2 buildroot_ext dirs, got %v", extDirs)
	}

	// Verify PlanDigest is deterministic across identical resolves.
	plan2, err := proj.ResolveLayers(specs, "dev")
	if err != nil {
		t.Fatalf("second ResolveLayers failed: %v", err)
	}
	if plan.PlanDigest == "" || plan.PlanDigest != plan2.PlanDigest {
		t.Fatalf("PlanDigest mismatch: %q vs %q", plan.PlanDigest, plan2.PlanDigest)
	}

	// Verify missing sourceRoot returns ErrMissingSource.
	if _, err := LoadSkiffOSProject(filepath.Join(root, "does-not-exist"), nil); !errors.Is(err, ErrMissingSource) {
		t.Fatalf("expected ErrMissingSource, got %v", err)
	}
}

// TestResolveLayersCycleMissingAndOverlap verifies exact dependency cycle
// detection, missing-layer errors, and add/remove override overlap detection.
func TestResolveLayersCycleMissingAndOverlap(t *testing.T) {
	// Build a fixture containing a 2-node dependency cycle (a/one <-> b/two).
	root := t.TempDir()
	writeFixtureFile(t, root, "configs/a/one/metadata/dependencies", "b/two\n")
	writeFixtureFile(t, root, "configs/b/two/metadata/dependencies", "a/one\n")
	writeFixtureFile(t, root, "configs/c/ok/metadata/dependencies", "missing/dep\n")

	proj, err := LoadSkiffOSProject(root, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject failed: %v", err)
	}

	// Confirm exact cycle path ["a/one", "b/two", "a/one"] and Blocked=true.
	cyclePlan, err := proj.ResolveLayers([]LayerSpec{{Name: "a/one"}}, "")
	if err != nil {
		t.Fatalf("ResolveLayers(cycle) failed: %v", err)
	}
	if !cyclePlan.Blocked || len(cyclePlan.Diagnostics) != 1 {
		t.Fatalf("expected blocked cycle plan with 1 diagnostic, got %+v", cyclePlan)
	}
	diag := cyclePlan.Diagnostics[0]
	if diag.Code != DiagnosticCode_DIAGNOSTIC_CODE_DEPENDENCY_CYCLE || !slices.Equal(diag.CyclePath, []string{"a/one", "b/two", "a/one"}) {
		t.Fatalf("unexpected cycle diagnostic: %+v", diag)
	}

	// Confirm missing transitive dependency reports DIAGNOSTIC_CODE_MISSING_LAYER.
	missingPlan, err := proj.ResolveLayers([]LayerSpec{{Name: "c/ok"}}, "")
	if err != nil {
		t.Fatalf("ResolveLayers(missing) failed: %v", err)
	}
	if !missingPlan.Blocked || len(missingPlan.Diagnostics) != 1 || missingPlan.Diagnostics[0].Code != DiagnosticCode_DIAGNOSTIC_CODE_MISSING_LAYER {
		t.Fatalf("unexpected missing-layer plan: %+v", missingPlan)
	}

	// Confirm overlapping AddedDependencies and RemovedDependencies emits OVERLAP.
	overlapPlan, err := proj.ResolveLayers([]LayerSpec{
		{
			Name:                "c/ok",
			AddedDependencies:   []string{"a/one"},
			RemovedDependencies: []string{"a/one", "missing/dep"},
		},
	}, "")
	if err != nil {
		t.Fatalf("ResolveLayers(overlap) failed: %v", err)
	}
	if !overlapPlan.Blocked || len(overlapPlan.Diagnostics) != 1 || overlapPlan.Diagnostics[0].Code != DiagnosticCode_DIAGNOSTIC_CODE_LAYER_OVERRIDE_OVERLAP {
		t.Fatalf("unexpected overlap plan: %+v", overlapPlan)
	}
}

// TestPreviewLayerReorderAndRemoval verifies layer reorder shadowing previews
// and layer removal dropping exclusive dependencies while keeping shared ones.
func TestPreviewLayerReorderAndRemoval(t *testing.T) {
	// Load the fixture project and prepare a 2-layer request sharing common/base.
	root, extraRoot := buildSkiffOSFixture(t)
	proj, err := LoadSkiffOSProject(root, []string{extraRoot})
	if err != nil {
		t.Fatalf("LoadSkiffOSProject failed: %v", err)
	}
	specs := []LayerSpec{
		{Name: "intel/x64"},
		{Name: "virt/qemu"},
	}

	// Preview swapping virt/qemu before intel/x64.
	reorder, err := proj.PreviewLayerReorder(specs, 1, 0, "dev")
	if err != nil {
		t.Fatalf("PreviewLayerReorder failed: %v", err)
	}
	if !reorder.OrderChanged {
		t.Fatal("expected OrderChanged=true when swapping intel/x64 and virt/qemu")
	}
	if reorder.After.PlanDigest == reorder.Before.PlanDigest {
		t.Fatal("expected PlanDigest to change after reorder")
	}
	if len(reorder.LinuxShadowing) == 0 || reorder.LinuxShadowing[0].LayerName != "intel/x64" {
		t.Fatalf("expected intel/x64 to shadow virt/qemu after reorder, got %+v", reorder.LinuxShadowing)
	}

	// Preview removing virt/qemu: util/qemu-only drops, common/base stays for intel/x64.
	removal, err := proj.PreviewLayerRemoval(specs, "virt/qemu", "dev")
	if err != nil {
		t.Fatalf("PreviewLayerRemoval failed: %v", err)
	}
	if !slices.Equal(removal.DroppedLayers, []string{"util/qemu-only", "virt/qemu"}) {
		t.Fatalf("unexpected DroppedLayers: %v", removal.DroppedLayers)
	}
	if !slices.Equal(removal.RetainedSharedDependencies, []string{"common/base"}) {
		t.Fatalf("unexpected RetainedSharedDependencies: %v", removal.RetainedSharedDependencies)
	}

	// Confirm out-of-range reorder indices return an error.
	if _, err := proj.PreviewLayerReorder(specs, -1, 0, ""); err == nil {
		t.Fatal("expected error for negative reorder index")
	}
}

// TestLoadSkiffOSProjectDiscoversNestedLayers checks that scanConfigRoot
// discovers both 2-level and nested 3-level SkiffOS layers without emitting
// pure grouping parent directories as layers.
func TestLoadSkiffOSProjectDiscoversNestedLayers(t *testing.T) {
	// Build a configs/ tree with 2-level layers, a pure grouping parent with a
	// nested 3-level layer, and a 2-level layer that also has a nested child layer.
	root := t.TempDir()
	files := map[string]string{
		"configs/virt/qemu/metadata/description":          "QEMU virtual board\n",
		"configs/util/rootlogin/metadata/description":     "Root login\n",
		"configs/nvidia/jetson/orin/metadata/description": "Jetson Orin\n",
		"configs/intel/x64/buildroot/arch":                "BR2_x86_64=y\n",
		"configs/intel/x64/efi/metadata/description":      "Intel x64 EFI\n",
	}
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Load the project and confirm every real layer is present and grouping dirs are omitted.
	proj, err := LoadSkiffOSProject(root, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject: %v", err)
	}
	avail := proj.AvailableLayers()
	names := make([]string, 0, len(avail))
	for _, l := range avail {
		names = append(names, l.Name)
	}
	want := "intel/x64,intel/x64/efi,nvidia/jetson/orin,util/rootlogin,virt/qemu"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("AvailableLayers = %q, want %q", got, want)
	}
}

// TestLoadSkiffOSProjectClassifiesCflagsAndPatchContentDirs checks that cflags
// and patch directories classify a nested directory as a layer rather than
// being emitted as child layers.
func TestLoadSkiffOSProjectClassifiesCflagsAndPatchContentDirs(t *testing.T) {
	// Build nested layers whose only markers are cflags and patch directories.
	root := t.TempDir()
	files := map[string]string{
		"configs/arm/board/cflags-only/cflags/00-opt":           "-O2\n",
		"configs/arm/board/br-patch/buildroot_patches/01.patch": "diff\n",
		"configs/arm/board/kern-patch/kernel_patches/01.patch":  "diff\n",
		"configs/arm/board/uboot-patch/uboot_patches/01.patch":  "diff\n",
	}
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Load the project and confirm each nested layer is discovered and none of
	// the content directories appear as child layers.
	proj, err := LoadSkiffOSProject(root, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject: %v", err)
	}
	avail := proj.AvailableLayers()
	names := make([]string, 0, len(avail))
	for _, l := range avail {
		names = append(names, l.Name)
	}
	want := "arm/board/br-patch,arm/board/cflags-only,arm/board/kern-patch,arm/board/uboot-patch"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("AvailableLayers = %q, want %q", got, want)
	}
	if got := proj.Layers["arm/board/cflags-only"].Cflags; len(got) != 1 || strings.TrimSpace(got[0]) != "-O2" {
		t.Fatalf("cflags = %v, want [-O2]", got)
	}
	if proj.Layers["arm/board/br-patch"].BuildrootPatchesDir == "" ||
		proj.Layers["arm/board/kern-patch"].KernelPatchesDir == "" ||
		proj.Layers["arm/board/uboot-patch"].UbootPatchesDir == "" {
		t.Fatal("expected patch directory paths to be populated")
	}
}

// TestLoadSkiffOSProjectRejectsEscapingSymlinks verifies that symlinks inside
// nested layers cannot read metadata, fragments, or cflags outside the root.
func TestLoadSkiffOSProjectRejectsEscapingSymlinks(t *testing.T) {
	// Create a secret file outside the SkiffOS root.
	outsideDir := t.TempDir()
	secretFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		symPath string
	}{
		{name: "metadata description", symPath: "configs/nvidia/jetson/orin/metadata/description"},
		{name: "buildroot fragment", symPath: "configs/nvidia/jetson/orin/buildroot/00-evil"},
		{name: "cflags file", symPath: "configs/nvidia/jetson/orin/cflags/00-evil"},
		{name: "nested layer dir", symPath: "configs/nvidia/jetson/escape"},
	}

	// Each escaping symlink case must fail LoadSkiffOSProject with a root escape error.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			linkFull := filepath.Join(root, filepath.FromSlash(tc.symPath))
			if err := os.MkdirAll(filepath.Dir(linkFull), 0o755); err != nil {
				t.Fatal(err)
			}
			target := secretFile
			if tc.name == "nested layer dir" {
				target = outsideDir
			}
			if err := os.Symlink(target, linkFull); err != nil {
				t.Fatal(err)
			}
			_, err := LoadSkiffOSProject(root, nil)
			if err == nil || !strings.Contains(err.Error(), "escapes") && !strings.Contains(err.Error(), "outside root") {
				t.Fatalf("LoadSkiffOSProject(%s) = %v, want root escape error", tc.name, err)
			}
		})
	}
}

// TestLoadSkiffOSProjectRejectsPrimaryConfigsSymlinkEscape verifies that a
// primary configs/ symlink pointing outside sourceRoot is rejected.
func TestLoadSkiffOSProjectRejectsPrimaryConfigsSymlinkEscape(t *testing.T) {
	// Create an external directory with a valid layer and symlink sourceRoot/configs to it.
	external := t.TempDir()
	extDesc := filepath.Join(external, "virt", "qemu", "metadata", "description")
	if err := os.MkdirAll(filepath.Dir(extDesc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extDesc, []byte("escaped\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Symlink(external, filepath.Join(root, "configs")); err != nil {
		t.Fatal(err)
	}

	// LoadSkiffOSProject must reject the escaping primary configs/ symlink.
	if _, err := LoadSkiffOSProject(root, nil); err == nil || !strings.Contains(err.Error(), "outside root") {
		t.Fatalf("LoadSkiffOSProject(escaping configs symlink) = %v, want outside root error", err)
	}
}

// TestLoadSkiffOSProjectHandlesContainedDirectorySymlinkCycle verifies that a
// contained directory symlink pointing back to an ancestor terminates cleanly.
func TestLoadSkiffOSProjectHandlesContainedDirectorySymlinkCycle(t *testing.T) {
	// Create a nested layer alongside a contained symlink cycling back to its parent.
	root := t.TempDir()
	orinDesc := filepath.Join(root, "configs", "nvidia", "jetson", "orin", "metadata", "description")
	if err := os.MkdirAll(filepath.Dir(orinDesc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orinDesc, []byte("Jetson Orin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loopLink := filepath.Join(root, "configs", "nvidia", "jetson", "loop")
	if err := os.Symlink("..", loopLink); err != nil {
		t.Fatal(err)
	}

	// Loading must complete cleanly and still discover the real nested layer.
	proj, err := LoadSkiffOSProject(root, nil)
	if err != nil {
		t.Fatalf("LoadSkiffOSProject(symlink cycle): %v", err)
	}
	if _, ok := proj.Layers["nvidia/jetson/orin"]; !ok {
		t.Fatalf("expected nvidia/jetson/orin layer, got %v", proj.Layers)
	}
}
