package os_build_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// TestVerifyToolRootBoundedDetectsTamper confirms bounded ToolRoot verification
// caches unchanged trees while failing closed on tampering or host "/".
func TestVerifyToolRootBoundedDetectsTamper(t *testing.T) {
	// Construct a fresh ToolRootVerifier and a deterministic isolated ToolRoot.
	verifier := os_build.NewToolRootVerifier()
	tr := makeTestToolRoot(t)

	// Reject host "/" before touching any cache state.
	if err := verifier.Verify(&os_build.ToolRoot{HostPath: "/", Digest: tr.Digest}); !errors.Is(err, os_build.ErrToolRootInvalid) {
		t.Fatalf("host / err = %v, want ErrToolRootInvalid", err)
	}

	// Verify twice against the unmodified tree (second call hits stat fingerprint cache).
	if err := verifier.Verify(tr); err != nil {
		t.Fatalf("first verify failed: %v", err)
	}
	if err := verifier.Verify(tr); err != nil {
		t.Fatalf("second cached verify failed: %v", err)
	}

	// Tamper with a file inside ToolRoot (even same byte length) and verify fail-closed detection.
	shPath := filepath.Join(tr.HostPath, "bin", "sh")
	if err := os.WriteFile(shPath, []byte("#!/bin/XX\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := verifier.Verify(tr); !errors.Is(err, os_build.ErrToolRootDigestMismatch) {
		t.Fatalf("tampered verify err = %v, want ErrToolRootDigestMismatch", err)
	}
}

// TestBuildConfigPinsAndPerPackageFiltering checks that leaf edits and leaf
// removals keep unrelated packages' filtered .config and GlobalConfigDigest
// unchanged while global option edits invalidate GlobalConfigDigest.
func TestBuildConfigPinsAndPerPackageFiltering(t *testing.T) {
	// Parse the 7-package sample graph with base pins.
	basePins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "placeholder",
		BuildrootRevision:    "br-rev-1",
		SkiffOSRevision:      "skiff-rev-1",
		ContainerImageDigest: "tr-1",
		BuildEnvDigest:       "env-1",
		ResolverVersion:      "v1",
	}
	g, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), basePins)
	if err != nil {
		t.Fatal(err)
	}
	cfgBase := strings.Join([]string{
		"BR2_x86_64=y",
		"BR2_OPTIMIZE_2=y",
		"BR2_PACKAGE_ZLIB=y",
		"BR2_PACKAGE_OPENSSL=y",
		"BR2_PACKAGE_CURL=y",
		"BR2_PACKAGE_BUSYBOX=y",
		`BR2_PACKAGE_BUSYBOX_CONFIG="package/busybox/busybox.config"`,
		"BR2_PACKAGE_EXTRA_TOOL=y",
		"BR2_PACKAGE_EXTRA_TOOL_FOO=y",
	}, "\n") + "\n"
	cfgRemoved := strings.Join([]string{
		"BR2_x86_64=y",
		"BR2_OPTIMIZE_2=y",
		"BR2_PACKAGE_ZLIB=y",
		"BR2_PACKAGE_OPENSSL=y",
		"BR2_PACKAGE_CURL=y",
		"BR2_PACKAGE_BUSYBOX=y",
		`BR2_PACKAGE_BUSYBOX_CONFIG="package/busybox/busybox.config"`,
		"# BR2_PACKAGE_EXTRA_TOOL is not set",
	}, "\n") + "\n"
	cfgGlobal := strings.Replace(cfgBase, "BR2_OPTIMIZE_2=y", "BR2_OPTIMIZE_3=y", 1)

	// Partition pins against BOTH full and removed-package graphs and confirm
	// leaf removal leaves GlobalConfigDigest and busybox digest intact.
	gRemoved, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoRemoved), basePins)
	if err != nil {
		t.Fatal(err)
	}
	pinsBase, err := os_build.BuildConfigPins([]byte(cfgBase), g, basePins)
	if err != nil {
		t.Fatal(err)
	}
	pinsRemoved, err := os_build.BuildConfigPins([]byte(cfgRemoved), gRemoved, basePins)
	if err != nil {
		t.Fatal(err)
	}
	pinsGlobal, err := os_build.BuildConfigPins([]byte(cfgGlobal), g, basePins)
	if err != nil {
		t.Fatal(err)
	}
	if pinsBase.GlobalConfigDigest != pinsRemoved.GlobalConfigDigest {
		t.Fatalf("leaf removal perturbed GlobalConfigDigest: %s != %s", pinsBase.GlobalConfigDigest, pinsRemoved.GlobalConfigDigest)
	}
	if pinsBase.PackageConfigDigests["busybox"] != pinsRemoved.PackageConfigDigests["busybox"] {
		t.Fatal("leaf extra-tool removal perturbed busybox PackageConfigDigest")
	}
	if pinsBase.GlobalConfigDigest == pinsGlobal.GlobalConfigDigest {
		t.Fatal("global BR2_OPTIMIZE change did not invalidate GlobalConfigDigest")
	}

	// Verify per-package filtered .config for busybox is byte-identical before and after extra-tool removal.
	filtBefore := os_build.FilterBuildrootConfigForPackage([]byte(cfgBase), g, "busybox")
	filtAfter := os_build.FilterBuildrootConfigForPackage([]byte(cfgRemoved), g, "busybox")
	if !bytes.Equal(filtBefore, filtAfter) {
		t.Fatalf("busybox filtered config drifted on unrelated extra-tool removal:\nbefore:\n%s\nafter:\n%s", filtBefore, filtAfter)
	}
	if !strings.Contains(string(filtBefore), "BR2_PACKAGE_ZLIB=y") ||
		!strings.Contains(string(filtBefore), "BR2_PACKAGE_BUSYBOX=y") ||
		strings.Contains(string(filtBefore), "BR2_PACKAGE_EXTRA_TOOL=y") ||
		strings.Contains(string(filtBefore), "BR2_PACKAGE_EXTRA_TOOL_FOO=y") {
		t.Fatalf("unexpected busybox filtered config:\n%s", filtBefore)
	}
}

// TestVerifyNoPrerequisiteRerun confirms Buildroot banner log parsing accepts
// clean single-package and finalization logs while failing closed on reruns.
func TestVerifyNoPrerequisiteRerun(t *testing.T) {
	// Clean package log with only host-pkgconf banners passes.
	cleanPkgLog := ">>> host-pkgconf 2.3.0 Extracting\n>>> host-pkgconf 2.3.0 Building\n>>> host-pkgconf 2.3.0 Installing to host directory\n"
	if err := os_build.VerifyNoPrerequisiteRerun("host-pkgconf", cleanPkgLog); err != nil {
		t.Fatalf("clean pkg log rejected: %v", err)
	}

	// Package log that rebuilt host-fakedate fails closed.
	rerunLog := ">>> host-fakedate  Extracting\n>>> host-fakedate  Installing to host directory\n>>> host-pkgconf 2.3.0 Building\n"
	if err := os_build.VerifyNoPrerequisiteRerun("host-pkgconf", rerunLog); !errors.Is(err, os_build.ErrBuildFailed) {
		t.Fatalf("prereq rerun err = %v, want ErrBuildFailed", err)
	}

	// Clean assembly log with indented Buildroot finalization banners passes.
	cleanAssembleLog := ">>>   Finalizing host directory\n>>>   Finalizing target directory\n>>>   Generating filesystem image rootfs.cpio\n"
	if err := os_build.VerifyNoPrerequisiteRerun("", cleanAssembleLog); err != nil {
		t.Fatalf("clean assemble log rejected: %v", err)
	}

	// Assembly log that compiled a package fails closed.
	badAssembleLog := ">>> busybox 1.38.0 Building\n>>>   Finalizing target directory\n"
	if err := os_build.VerifyNoPrerequisiteRerun("", badAssembleLog); !errors.Is(err, os_build.ErrBuildFailed) {
		t.Fatalf("assemble compile err = %v, want ErrBuildFailed", err)
	}
}

// TestInspectAndCompareArchives validates tar and SVR4 newc cpio archive
// inspection (regular files, modes, directories, symlinks) and parity diffing.
func TestInspectAndCompareArchives(t *testing.T) {
	// Build a real tar archive containing a dir, executable binary, and symlink.
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{Name: "usr/bin/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	payload := []byte("elf-busybox-bytes")
	if err := tw.WriteHeader(&tar.Header{Name: "usr/bin/busybox", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "usr/bin/sh", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "busybox"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	// Build an equivalent SVR4 newc cpio archive with identical entries and modes.
	var cpioBuf bytes.Buffer
	writeCpioNewcEntry(&cpioBuf, "usr/bin", 0o040755, nil)
	writeCpioNewcEntry(&cpioBuf, "usr/bin/busybox", 0o100755, payload)
	writeCpioNewcEntry(&cpioBuf, "usr/bin/sh", 0o120777, []byte("busybox"))
	writeCpioNewcEntry(&cpioBuf, "TRAILER!!!", 0, nil)

	// Inspect both archives and confirm exact entry-by-entry parity.
	tarEntries, err := os_build.InspectTarArchive(bytes.NewReader(tarBuf.Bytes()))
	if err != nil {
		t.Fatalf("inspect tar: %v", err)
	}
	cpioEntries, err := os_build.InspectCpioNewcArchive(bytes.NewReader(cpioBuf.Bytes()))
	if err != nil {
		t.Fatalf("inspect cpio: %v", err)
	}
	diff := os_build.CompareArchives(tarEntries, cpioEntries, nil)
	if !diff.Identical {
		t.Fatalf("tar vs cpio parity diff = %+v, want identical", diff)
	}

	// Confirm mode changes and normalized volatile differences are classified accurately.
	mutated := slices.Clone(cpioEntries)
	for i := range mutated {
		if mutated[i].Path == "usr/bin/busybox" {
			mutated[i].Mode = fs.FileMode(0o644)
		}
	}
	modeDiff := os_build.CompareArchives(tarEntries, mutated, nil)
	if modeDiff.Identical || !slices.Equal(modeDiff.ModeChanged, []string{"usr/bin/busybox"}) {
		t.Fatalf("mode diff = %+v, want ModeChanged=[usr/bin/busybox]", modeDiff)
	}
	normDiff := os_build.CompareArchives(tarEntries, mutated, func(p string, _, _ os_build.ArchiveEntry) bool {
		return p == "usr/bin/busybox"
	})
	if !normDiff.Identical || !slices.Equal(normDiff.Normalized, []string{"usr/bin/busybox"}) {
		t.Fatalf("normalized diff = %+v, want Identical=true Normalized=[usr/bin/busybox]", normDiff)
	}
}

// TestPlanGraphBuildWiresTransitiveAncestorsAndScopedInputs verifies that
// PlanGraphBuild mounts direct deps under /tmp/in/deps, transitive-only
// ancestors under /tmp/in/ancestors, and supports per-package scoped inputs.
func TestPlanGraphBuildWiresTransitiveAncestorsAndScopedInputs(t *testing.T) {
	// Set up testbed, pinned inputs, and 7-package graph.
	rt := newScriptedSandboxRuntime(newGraphBuildHandler())
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	spec.Mode = os_build.BuildModeGraph
	spec.RequiredImages = nil
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	pins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "cfg-1",
		BuildrootRevision:    spec.BuildrootRevision,
		SkiffOSRevision:      spec.SkiffOSRevision,
		ContainerImageDigest: spec.ToolRoot.Digest,
		BuildEnvDigest:       spec.BuildEnvDigest,
		ResolverVersion:      spec.ResolverVersion,
	}
	g, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), pins)
	if err != nil {
		t.Fatal(err)
	}

	// Plan the graph with ConfigPinsAuthoritative and inspect curl's mounts, env, and reuse ignore list.
	plan, err := os_build.PlanGraphBuild(spec, "trans-wire", h.child.Policy.ChildSpaceID, matInputs, g, nil, nil, os_build.GraphPlanOptions{
		ConfigPinsAuthoritative: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Targets["pkg-curl"].GetExec().GetReuseIgnoreInputs(), []string{"cfg"}) {
		t.Fatalf("pkg-curl ReuseIgnoreInputs = %v, want [cfg]", plan.Targets["pkg-curl"].GetExec().GetReuseIgnoreInputs())
	}
	if len(plan.Targets["assemble"].GetExec().GetReuseIgnoreInputs()) != 0 {
		t.Fatalf("assemble ReuseIgnoreInputs = %v, want empty", plan.Targets["assemble"].GetExec().GetReuseIgnoreInputs())
	}
	var cfg forge_lib_sandbox.Config
	if err := cfg.UnmarshalJSON(plan.Targets["pkg-curl"].GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	mounts := cfg.GetInputMounts()
	if mounts["dep-pkg-openssl"] != "/tmp/in/deps/openssl" {
		t.Fatalf("curl direct dep mount = %q, want /tmp/in/deps/openssl", mounts["dep-pkg-openssl"])
	}
	if mounts["anc-pkg-zlib"] != "/tmp/in/ancestors/zlib" || mounts["anc-pkg-host-skeleton"] != "/tmp/in/ancestors/host-skeleton" {
		t.Fatalf("curl transitive ancestor mounts missing: %+v", mounts)
	}
	env := cfg.GetSpec().GetEnv()
	if env["SW_PKG_TRANSITIVE_DEPS"] != "host-skeleton,toolchain,zlib,openssl" {
		t.Fatalf("SW_PKG_TRANSITIVE_DEPS = %q, want host-skeleton,toolchain,zlib,openssl", env["SW_PKG_TRANSITIVE_DEPS"])
	}
}

// writeCpioNewcEntry writes one 4-byte-aligned SVR4 newc cpio record into buf.
func writeCpioNewcEntry(buf *bytes.Buffer, name string, mode uint32, data []byte) {
	// Format the 110-byte ASCII hex newc header.
	hex8 := func(v uint64) string {
		s := strconv.FormatUint(v, 16)
		if len(s) < 8 {
			s = strings.Repeat("0", 8-len(s)) + s
		}
		return strings.ToUpper(s)
	}
	nameLen := uint64(len(name) + 1)
	buf.WriteString("070701")
	buf.WriteString(hex8(1))
	buf.WriteString(hex8(uint64(mode)))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(1))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(uint64(len(data))))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(0))
	buf.WriteString(hex8(nameLen))
	buf.WriteString(hex8(0))

	// Write NUL-terminated name, alignment padding, payload, and payload padding.
	buf.WriteString(name)
	buf.WriteByte(0)
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
	buf.Write(data)
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

func TestRejectMalformedNewcLengths(t *testing.T) {
	for offset, bad := range map[int]string{54: "ffffffff", 94: "ffffffff", 111: "x"} {
		var buf bytes.Buffer
		writeCpioNewcEntry(&buf, "a", 0o120777, []byte("b"))
		copy(buf.Bytes()[offset:], bad)
		if _, err := os_build.InspectCpioNewcArchive(&buf); err == nil || !strings.Contains(err.Error(), "cpio") || strings.Contains(err.Error(), "EOF") {
			t.Fatalf("offset %d: expected rejection before payload read, got %v", offset, err)
		}
	}
}

// TestBuildConfigPinsAndPlanGraphBuildKernelEditInvalidation verifies that
// kernel config edits update linux and its reverse-dependency closure's
// ReuseKey, Preview reasons, SW_LINUX_CFG_DIGEST, and Forge reuse keys while
// preserving unaffected packages and keeping linux reusable across leaf edits.
func TestBuildConfigPinsAndPlanGraphBuildKernelEditInvalidation(t *testing.T) {
	// Parse a 4-package show-info graph with zlib -> busybox and linux -> kmod-sensor.
	const kernelShowInfo = `{
		"zlib": {"type": "target", "version": "1.3.1", "dependencies": [], "install_target": true, "install_staging": true},
		"busybox": {"type": "target", "version": "1.37.0", "dependencies": ["zlib"], "install_target": true},
		"linux": {"type": "target", "version": "6.12.1", "dependencies": [], "install_images": true},
		"kmod-sensor": {"type": "target", "version": "1.0.0", "dependencies": ["linux"], "install_target": true}
	}`
	brCfg := strings.Join([]string{
		"BR2_x86_64=y",
		"BR2_OPTIMIZE_2=y",
		"BR2_PACKAGE_ZLIB=y",
		"BR2_PACKAGE_BUSYBOX=y",
		"# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set",
		"BR2_LINUX_KERNEL=y",
		"BR2_LINUX_KERNEL_USE_DEFCONFIG=y",
		`BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="/tmp/in/skiffos/configs/board/kernel/base /tmp/in/cfg/linux.fragment"`,
		"BR2_PACKAGE_KMOD_SENSOR=y",
	}, "\n") + "\n"
	paths := os_build.ExtractKernelConfigPaths([]byte(brCfg))
	wantPaths := []string{"/tmp/in/cfg/linux.fragment", "/tmp/in/skiffos/configs/board/kernel/base"}
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("ExtractKernelConfigPaths = %v, want %v", paths, wantPaths)
	}

	// Build partitioned pins for Run 1 (CONFIG_S4FS=y) and Run 2 (CONFIG_S4FS=m) with identical Buildroot .config.
	makeBasePins := func(kernelDigest string) *os_build_showinfo.BuildPins {
		p := &os_build_showinfo.BuildPins{
			GlobalConfigDigest:   "placeholder",
			BuildrootRevision:    "br-rev-1",
			SkiffOSRevision:      "skiff-rev-1",
			ContainerImageDigest: "tr-1",
			BuildEnvDigest:       "env-1",
			ResolverVersion:      "v1",
		}
		os_build.ApplyKernelConfigPin(p, kernelDigest)
		return p
	}
	kd1 := os_build.HashKernelConfigInputs(os_build.KernelConfigInputs{
		Files: map[string][]byte{"cfg/linux.fragment": []byte("CONFIG_S4FS=y\n")},
	})
	kd2 := os_build.HashKernelConfigInputs(os_build.KernelConfigInputs{
		Files: map[string][]byte{"cfg/linux.fragment": []byte("CONFIG_S4FS=m\n")},
	})
	if kd1 == "" || kd2 == "" || kd1 == kd2 {
		t.Fatalf("expected distinct non-empty kernel digests, got %q and %q", kd1, kd2)
	}
	prelim, err := os_build_showinfo.ParseShowInfo([]byte(kernelShowInfo), makeBasePins(kd1))
	if err != nil {
		t.Fatal(err)
	}
	pins1, err := os_build.BuildConfigPins([]byte(brCfg), prelim, makeBasePins(kd1))
	if err != nil {
		t.Fatal(err)
	}
	pins2, err := os_build.BuildConfigPins([]byte(brCfg), prelim, makeBasePins(kd2))
	if err != nil {
		t.Fatal(err)
	}
	if pins1.GlobalConfigDigest != pins2.GlobalConfigDigest {
		t.Fatalf("kernel edit perturbed GlobalConfigDigest: %s != %s", pins1.GlobalConfigDigest, pins2.GlobalConfigDigest)
	}
	if pins1.PackageConfigDigests["linux"] == pins2.PackageConfigDigests["linux"] {
		t.Fatal("kernel edit did not change PackageConfigDigests[linux]")
	}
	if pins1.PackageConfigDigests["busybox"] != pins2.PackageConfigDigests["busybox"] {
		t.Fatal("kernel edit perturbed PackageConfigDigests[busybox]")
	}

	// Parse graphs for Run 1 and Run 2 and plan both with ConfigPinsAuthoritative=true.
	g1, err := os_build_showinfo.ParseShowInfo([]byte(kernelShowInfo), pins1)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := os_build_showinfo.ParseShowInfo([]byte(kernelShowInfo), pins2)
	if err != nil {
		t.Fatal(err)
	}
	cache := make(map[string]os_build_showinfo.CachedArtifact, len(g1.Order))
	for _, name := range g1.Order {
		cache[g1.Nodes[name].ReuseKey] = os_build_showinfo.CachedArtifact{
			ReuseKey:      g1.Nodes[name].ReuseKey,
			TaskKey:       "task-" + name,
			OutputDigest:  "out-" + name,
			OutputRootRef: "ref-" + name,
		}
	}
	rt := newScriptedSandboxRuntime(newGraphBuildHandler())
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec1 := seedParentWholeInputs(t, h, ts)
	spec1.Mode = os_build.BuildModeGraph
	spec1.RequiredImages = nil
	spec1.LinuxConfigDigest = kd1
	spec2 := *spec1
	spec2.LinuxConfigDigest = kd2
	mat1, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec1.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan1, err := os_build.PlanGraphBuild(spec1, "k-run-1", h.child.Policy.ChildSpaceID, mat1, g1, nil, nil, os_build.GraphPlanOptions{
		ConfigPinsAuthoritative: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan2, err := os_build.PlanGraphBuild(&spec2, "k-run-2", h.child.Policy.ChildSpaceID, mat1, g2, g1, cache, os_build.GraphPlanOptions{
		ConfigPinsAuthoritative: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify Preview marks linux as package_input_changed, kmod-sensor as predecessor_changed, and zlib/busybox as REUSE.
	for _, pn := range plan2.Preview.Nodes {
		switch pn.Name {
		case "linux":
			if pn.Action != os_build_showinfo.PreviewActionBuild || !slices.Equal(pn.Reasons, []os_build_showinfo.InvalidationReason{os_build_showinfo.ReasonPackageInputChanged}) {
				t.Fatalf("linux preview = action=%s reasons=%v, want build [package_input_changed]", pn.Action, pn.Reasons)
			}
		case "kmod-sensor":
			if pn.Action != os_build_showinfo.PreviewActionBuild || !slices.Equal(pn.Reasons, []os_build_showinfo.InvalidationReason{os_build_showinfo.ReasonPredecessorChanged}) {
				t.Fatalf("kmod-sensor preview = action=%s reasons=%v, want build [predecessor_changed]", pn.Action, pn.Reasons)
			}
		case "zlib", "busybox":
			if pn.Action != os_build_showinfo.PreviewActionReuse {
				t.Fatalf("%s preview = action=%s reasons=%v, want reuse", pn.Name, pn.Action, pn.Reasons)
			}
		}
	}

	// Verify Forge reuse keys invalidate linux and kmod-sensor while preserving zlib and busybox.
	makeVal := func(name string, payload string) *forge_value.Value {
		return &forge_value.Value{
			Name:                name,
			ValueType:           forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT,
			WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{Key: payload, Rev: 1},
		}
	}
	linuxRK1, err := forge_task.NewReuseKey(plan1.Steps["pkg-linux"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	linuxRK2, err := forge_task.NewReuseKey(plan2.Steps["pkg-linux"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if linuxRK1 == linuxRK2 {
		t.Fatal("kernel edit failed to invalidate Forge reuse key for pkg-linux")
	}
	kmodRK1, err := forge_task.NewReuseKey(plan1.Steps["pkg-kmod-sensor"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v1"),
		makeVal("dep-pkg-linux", "linux-out-v1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	kmodRK2, err := forge_task.NewReuseKey(plan2.Steps["pkg-kmod-sensor"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v2"),
		makeVal("dep-pkg-linux", "linux-out-v1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if kmodRK1 == kmodRK2 {
		t.Fatal("kernel edit failed to invalidate Forge reuse key for pkg-kmod-sensor")
	}
	bbRK1, err := forge_task.NewReuseKey(plan1.Steps["pkg-busybox"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v1"),
		makeVal("dep-pkg-zlib", "zlib-out-v1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	bbRK2, err := forge_task.NewReuseKey(plan2.Steps["pkg-busybox"].Target, forge_value.ValueSlice{
		makeVal("buildroot", "br-1"),
		makeVal("cfg", "cfg-v2"),
		makeVal("dep-pkg-zlib", "zlib-out-v1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if bbRK1 != bbRK2 {
		t.Fatalf("kernel edit broke Forge reuse for unaffected pkg-busybox: %s != %s", bbRK1, bbRK2)
	}
}

// TestGraphAssembleRestoresLinuxDepmodMetadataAndRejectsUnsafePaths exercises
// the real nativeGraphAssembleScript against a stub Buildroot Makefile running
// Buildroot's exact LINUX_VERSION_PROBED + LINUX_RUN_DEPMOD hook, proving that:
//  1. Valid pkg-linux metadata restores .config, include/config/kernel.release,
//     and a kernelrelease Makefile target before touching stamps so target-finalize
//     runs depmod and emits modules.dep without recompiling linux.
//  2. Unsafe stamp_dir traversal, unsafe kernel.release values, and symlinked
//     linux build directories fail closed.
func TestGraphAssembleRestoresLinuxDepmodMetadataAndRejectsUnsafePaths(t *testing.T) {
	// Extract the real production nativeGraphAssembleScript from PlanGraphBuild.
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("requires make on PATH")
	}
	rt := newScriptedSandboxRuntime(newGraphBuildHandler())
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	spec.Mode = os_build.BuildModeGraph
	spec.RequiredImages = nil
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	pins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "global-depmod",
		BuildrootRevision:    "br-rev",
		SkiffOSRevision:      "sk-rev",
		ContainerImageDigest: spec.ToolRoot.Digest,
		BuildEnvDigest:       "env-1",
		ResolverVersion:      "v1",
	}
	g, err := os_build_showinfo.ParseShowInfo([]byte(`{
		"linux": {"type": "target", "version": "7.3.9", "dependencies": [], "install_images": true},
		"rootfs-cpio": {"type": "rootfs", "version": "", "dependencies": ["linux"]}
	}`), pins)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanGraphBuild(spec, "depmod-check", h.child.Policy.ChildSpaceID, matInputs, g, nil, nil, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var asmCfg forge_lib_sandbox.Config
	if err := asmCfg.UnmarshalJSON(plan.Targets["assemble"].GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	args := asmCfg.GetSpec().GetArgs()
	if len(args) < 2 {
		t.Fatalf("unexpected assemble args: %v", args)
	}
	rawScript := args[1]

	// Helper runs the real assemble script in an isolated temp root with a stub
	// Buildroot Makefile implementing linux/linux.mk's exact LINUX_RUN_DEPMOD hook.
	runAssemble := func(t *testing.T, metaJSON, kernelRelease, linuxConfig string, symlinkBuildDir bool) (string, error) {
		t.Helper()
		root := t.TempDir()
		inDir := filepath.Join(root, "in")
		outDir := filepath.Join(root, "out")
		workLink := filepath.Join(root, "work")
		brDir := filepath.Join(inDir, "buildroot")
		cfgDir := filepath.Join(inDir, "cfg")
		linuxPkg := filepath.Join(inDir, "pkgs", "0-linux")
		rootfsPkg := filepath.Join(inDir, "pkgs", "1-rootfs-cpio")
		for _, d := range []string{brDir, cfgDir, linuxPkg, rootfsPkg, outDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		// Write a stub Buildroot Makefile that evaluates LINUX_VERSION_PROBED via
		// make -C $(O)/build/linux-7.3.9 -s kernelrelease and checks CONFIG_MODULES=y.
		stubMakefile := strings.Join([]string{
			"LINUX_DIR := $(O)/build/linux-7.3.9",
			"LINUX_VERSION_PROBED = `MAKEFLAGS='$(filter-out w,$(MAKEFLAGS))' $(MAKE) -C $(LINUX_DIR) --no-print-directory -s kernelrelease 2>/dev/null`",
			"target-finalize:",
			"\t@mkdir -p $(O)/images",
			"\t@ver=$(LINUX_VERSION_PROBED); \\",
			"\t  if test -n \"$$ver\" && grep -q '^CONFIG_MODULES=y$$' $(LINUX_DIR)/.config; then \\",
			"\t    printf 'depmod:%s\\n' \"$$ver\" > $(O)/images/modules.dep; \\",
			"\t  else \\",
			"\t    echo 'depmod-skipped' > $(O)/images/depmod.skipped; \\",
			"\t  fi",
			"rootfs-cpio:",
			"\t@: > $(O)/images/rootfs.cpio",
			"target-post-image:",
			"\t@true",
			"",
		}, "\n")
		if err := os.WriteFile(filepath.Join(brDir, "Makefile"), []byte(stubMakefile), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "buildroot.config"), []byte("BR2_LINUX_KERNEL=y\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootfsPkg, "rootfs-target.txt"), []byte("rootfs-cpio\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(linuxPkg, "meta.json"), []byte(metaJSON), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(linuxPkg, "kernel.release"), []byte(kernelRelease), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(linuxPkg, "linux.config"), []byte(linuxConfig), 0o644); err != nil {
			t.Fatal(err)
		}
		if symlinkBuildDir {
			escapeTarget := filepath.Join(root, "escape")
			if err := os.MkdirAll(escapeTarget, 0o755); err != nil {
				t.Fatal(err)
			}
			buildDir := filepath.Join(outDir, ".work", "out", "build")
			if err := os.MkdirAll(buildDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(escapeTarget, filepath.Join(buildDir, "linux-7.3.9")); err != nil {
				t.Fatal(err)
			}
		}

		// Relocate /tmp/in, /tmp/out, and /tmp/work inside root and execute via /bin/sh.
		script := strings.ReplaceAll(rawScript, "/tmp/in", inDir)
		script = strings.ReplaceAll(script, "/tmp/out", outDir)
		script = strings.ReplaceAll(script, "/tmp/work", workLink)
		cmd := exec.Command("/bin/sh", "-ec", script)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"SW_BOARD=intel/x64",
			"SW_GRAPH_DIGEST=test-graph",
			"SW_PKG_ORDER=linux,rootfs-cpio",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return string(out), err
		}
		depBytes, rerr := os.ReadFile(filepath.Join(outDir, "images", "modules.dep"))
		if rerr != nil {
			return string(out), rerr
		}
		return strings.TrimSpace(string(depBytes)), nil
	}

	// Case 1: Valid pkg-linux metadata restores .config + kernel.release + Makefile and runs depmod.
	got, err := runAssemble(
		t,
		`{"pkg":"linux","stamp_dir":"build/linux-7.3.9"}`,
		"7.3.9\n",
		"CONFIG_MODULES=y\n# CONFIG_PRINTK_TIME is not set\n",
		false,
	)
	if err != nil {
		t.Fatalf("valid depmod assemble failed: %v\noutput:\n%s", err, got)
	}
	if got != "depmod:7.3.9" {
		t.Fatalf("modules.dep marker = %q, want depmod:7.3.9", got)
	}

	// Case 2: Traversal in stamp_dir fails closed.
	if out, err := runAssemble(t, `{"pkg":"linux","stamp_dir":"build/../escape"}`, "7.3.9\n", "CONFIG_MODULES=y\n", false); err == nil {
		t.Fatalf("expected traversal stamp_dir to fail closed, got %q", out)
	}

	// Case 3: Unsafe kernel.release with slash or shell metacharacters fails closed.
	if out, err := runAssemble(t, `{"pkg":"linux","stamp_dir":"build/linux-7.3.9"}`, "../7.3.9\n", "CONFIG_MODULES=y\n", false); err == nil {
		t.Fatalf("expected traversal kernel.release to fail closed, got %q", out)
	}
	if out, err := runAssemble(t, `{"pkg":"linux","stamp_dir":"build/linux-7.3.9"}`, "7.3.9;id\n", "CONFIG_MODULES=y\n", false); err == nil {
		t.Fatalf("expected shell-metachar kernel.release to fail closed, got %q", out)
	}

	// Case 4: Symlinked linux build directory fails closed.
	if out, err := runAssemble(t, `{"pkg":"linux","stamp_dir":"build/linux-7.3.9"}`, "7.3.9\n", "CONFIG_MODULES=y\n", true); err == nil {
		t.Fatalf("expected symlinked linux build dir to fail closed, got %q", out)
	}
}
