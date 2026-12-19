//go:build linux

package os_build_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// readUnixFSFileFromTree opens relPath directly from a UnixFS tree BlockRef.
func readUnixFSFileFromTree(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	ref *block.BlockRef,
	relPath string,
) ([]byte, error) {
	// Open a read-only UnixFS handle at ref and read relPath.
	t.Helper()
	var data []byte
	err := ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		treeCs := cs.Clone()
		treeCs.SetRootRef(ref)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return err
		}
		defer handle.Release()
		f, err := unixfs_iofs.NewFS(ctx, handle).Open(relPath)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck
		data, err = io.ReadAll(f)
		return err
	})
	return data, err
}

// TestRealBwrapKbuildEvidenceAndGraphParityLinux runs unmodified production
// nativeWholeCompileScript, nativeWholeAssembleScript, nativePackageBuildScript,
// and nativeGraphAssembleScript inside real Linux Bubblewrap with a tiny stub
// Makefile to verify D5 and D6: verified Kbuild linux.config + kernel.release
// export, exclusion of linux-headers-*, zero /tmp/in/cfg/* fallback,
// SW_TARGET_OPT -> BR2_TARGET_OPTIMIZATION propagation, disk-backed
// /tmp/out/.work cleanup on EXIT, /tmp/work embedded path compatibility, and
// libtool .la / PPD symlink rewrites.
func TestRealBwrapKbuildEvidenceAndGraphParityLinux(t *testing.T) {
	// Require Linux Bubblewrap and a verified non-root ToolRoot.
	toolRoot := requireBwrapAndToolRoot(t)
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{
		runtime: sandbox_bwrap.NewRuntime("", nil),
		policy: &os_build.ChildSpacePolicy{
			ChildSpaceID:  "child-space-kbuild-parity",
			ParentSpaceID: skiffosTestSpaceID,
			ReadInputs: map[string]struct{}{
				"os/fixture/kbuild-br-good":   {},
				"os/fixture/kbuild-br-nokcfg": {},
				"os/fixture/kbuild-cfg":       {},
			},
			WriteOutputPrefixes: []string{"forge/job/os-"},
			AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			PromoteTargets:      map[string]struct{}{"os/artifacts/kbuild-parity": {}},
		},
	})

	// Build a tiny stub Buildroot Makefile that verifies D5+D6 invariants inside bwrap.
	goodMakefile := strings.Join([]string{
		"olddefconfig:",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"show-info:",
		"\t@cat show-info.fixture.json",
		"all:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@mkdir -p \"$(O)/build/linux-headers-6.12\" \"$(O)/build/linux-6.12/include/config\" \"$(O)/images\"",
		"\t@printf 'CONFIG_DECOY_HEADERS=y\\n' > \"$(O)/build/linux-headers-6.12/.config\"",
		"\t@printf '# Linux/x86_64 6.12.1-spacewave Kernel Configuration\\nCONFIG_S4FS=y\\nCONFIG_WIREGUARD=m\\n' > \"$(O)/build/linux-6.12/.config\"",
		"\t@printf '6.12.1-spacewave\\n' > \"$(O)/build/linux-6.12/include/config/kernel.release\"",
		"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
		"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
		"host-libfoo:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$$(readlink /tmp/work)\" = \"/tmp/out/.work\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@mkdir -p \"$(O)/build/host-libfoo-1.0\" \"$(O)/per-package/host-libfoo/host/lib\" \"$(O)/per-package/host-libfoo/host/share\"",
		"\t@printf 'sib' > \"$(O)/per-package/host-libfoo/host/lib/libfoo-common.la\"",
		"\t@printf \"dependency_libs=' /tmp/out/.work/out/build/host-libfoo-1.0/src/libfoo-common.la'\\n\" > \"$(O)/per-package/host-libfoo/host/lib/libfoo.la\"",
		"\t@ln -sfn \"/tmp/out/.work/out/per-package/host-libfoo/host/lib\" \"$(O)/per-package/host-libfoo/host/share/liblink\"",
		"\t@touch \"$(O)/build/host-libfoo-1.0/.stamp_installed\"",
		"linux:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$$(readlink /tmp/work)\" = \"/tmp/out/.work\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@grep -q '^BR2_LINUX_KERNEL_USE_DEFCONFIG=y$$' \"$(O)/.config\"",
		"\t@grep -q 'BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=.*/linux\\.fragment' \"$(O)/.config\"",
		"\t@grep -q \"/tmp/out/.work/out/per-package/linux/host/lib/libfoo-common.la\" \"$(O)/per-package/host-libfoo/host/lib/libfoo.la\"",
		"\t@test \"$$(readlink $(O)/per-package/host-libfoo/host/share/liblink)\" = \"/tmp/out/.work/out/per-package/linux/host/lib\"",
		"\t@mkdir -p \"$(O)/build/linux-6.12/include/config\" \"$(O)/per-package/linux/target/lib/modules/6.12.1-spacewave\" \"$(O)/images\"",
		"\t@cp -a \"$(O)/per-package/host-libfoo/host\" \"$(O)/per-package/linux/host\"",
		"\t@printf '# Linux/x86_64 6.12.1-spacewave Kernel Configuration\\nCONFIG_S4FS=y\\nCONFIG_WIREGUARD=m\\n' > \"$(O)/build/linux-6.12/.config\"",
		"\t@printf '6.12.1-spacewave\\n' > \"$(O)/build/linux-6.12/include/config/kernel.release\"",
		"\t@printf 'kernel/drivers/net/wireguard/wireguard.ko\\n' > \"$(O)/per-package/linux/target/lib/modules/6.12.1-spacewave/modules.builtin\"",
		"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
		"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
		"\t@touch \"$(O)/build/linux-6.12/.stamp_installed\"",
		"target-finalize rootfs-cpio target-post-image:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$$(readlink /tmp/work)\" = \"/tmp/out/.work\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@test \"$$(readlink $(O)/per-package/host-libfoo/host/share/liblink)\" = \"/tmp/out/.work/out/host/lib\"",
		"\t@mkdir -p \"$(O)/images\"",
		"\t@printf 'cpio-payload' > \"$(O)/images/rootfs.cpio\"",
		"",
	}, "\n")
	noKcfgMakefile := strings.Join([]string{
		"olddefconfig:",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"show-info:",
		"\t@cat show-info.fixture.json",
		"all:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@mkdir -p \"$(O)/images\"",
		"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
		"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
		"linux:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@mkdir -p \"$(O)/build/linux-6.12\" \"$(O)/images\"",
		"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
		"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
		"\t@touch \"$(O)/build/linux-6.12/.stamp_installed\"",
		"",
	}, "\n")
	goodBRRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/kbuild-br-good", map[string][]byte{
		"Makefile":               []byte(goodMakefile),
		"show-info.fixture.json": makeValidTestShowInfoJSON(),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	noKcfgBRRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/kbuild-br-nokcfg", map[string][]byte{
		"Makefile":               []byte(noKcfgMakefile),
		"show-info.fixture.json": makeValidTestShowInfoJSON(),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	cfgRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/kbuild-cfg", map[string][]byte{
		"buildroot.config": []byte("BR2_x86_64=y\nBR2_LINUX_KERNEL=y\nBR2_LINUX_KERNEL_USE_DEFCONFIG=y\n"),
		"linux.fragment":   []byte("CONFIG_FRAGMENT_ONLY_SENTINEL=y\n"),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Run whole mode with Kbuild outputs and verify images/linux.config and images/kernel.release.
	wholeSpec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/kbuild-whole",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               skiffosTestSpaceID,
		ToolRoot:              toolRoot,
		BuildrootRevision:     "br-kbuild",
		BuildrootConfigDigest: "cfg-kbuild",
		LinuxConfigDigest:     "frag-kbuild",
		ContainerImageDigest:  toolRoot.Digest,
		BuildEnvDigest:        "env-kbuild",
		ResolverVersion:       "v1",
		RequiredOutputs:       []string{"kernel.elf", "linux.config", "kernel.release", "SHA256SUMS", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "kernel.elf", Format: os_build.ImageFormatELF, MinBytes: 64},
		},
		Env: map[string]string{
			"SW_TARGET_OPT": "-O2 -pipe",
		},
		Inputs: []os_build.PinnedInput{
			{Name: "buildroot", SourceKey: "os/fixture/kbuild-br-good", RootRef: goodBRRef, Digest: "br-good"},
			{Name: "cfg", SourceKey: "os/fixture/kbuild-cfg", RootRef: cfgRef, Digest: "cfg-1"},
		},
	}
	wholeMat, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, wholeSpec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	wholePlan, err := os_build.PlanWholeBuild(wholeSpec, "kbuild-whole-good", h.child.Policy.ChildSpaceID, wholeMat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, wholePlan, wholeSpec.WorkspaceRevision, wholeSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	wholeSnap, err := h.runner.Wait(h.ctx, wholePlan)
	if err != nil || wholeSnap.Phase != os_build.PhaseSucceeded || !wholeSnap.OutputsVerified {
		t.Fatalf("whole Kbuild run failed: phase=%s verified=%v err=%v log=%q", wholeSnap.Phase, wholeSnap.OutputsVerified, err, wholeSnap.FailureLogTail)
	}
	wholeKcfg, err := readUnixFSFileFromTree(t, h.ctx, h.child.WorldState, wholeSnap.Tasks["assemble"].OutputRefs["images"], "linux.config")
	if err != nil {
		t.Fatalf("read whole images/linux.config: %v", err)
	}
	if !strings.Contains(string(wholeKcfg), "CONFIG_S4FS=y") || strings.Contains(string(wholeKcfg), "CONFIG_DECOY_HEADERS") || strings.Contains(string(wholeKcfg), "CONFIG_FRAGMENT_ONLY_SENTINEL") {
		t.Fatalf("unexpected whole images/linux.config:\n%s", string(wholeKcfg))
	}
	wholeKrel, err := readUnixFSFileFromTree(t, h.ctx, h.child.WorldState, wholeSnap.Tasks["assemble"].OutputRefs["images"], "kernel.release")
	if err != nil || strings.TrimSpace(string(wholeKrel)) != "6.12.1-spacewave" {
		t.Fatalf("whole images/kernel.release=%q err=%v, want 6.12.1-spacewave", string(wholeKrel), err)
	}

	// Run graph mode (host-libfoo -> linux -> rootfs-cpio -> assemble) and verify D5+D6 end to end.
	graph, err := os_build_showinfo.ParseShowInfo([]byte(`{
		"host-libfoo": {"type": "host", "version": "1.0", "build_dir": "build/host-libfoo-1.0", "dependencies": []},
		"linux": {"type": "target", "version": "6.12", "build_dir": "build/linux-6.12", "dependencies": ["host-libfoo"], "install_images": true},
		"rootfs-cpio": {"type": "rootfs", "version": "", "dependencies": ["host-libfoo", "linux"]}
	}`), &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "cfg-kbuild",
		BuildrootRevision:    "br-kbuild",
		ContainerImageDigest: toolRoot.Digest,
		BuildEnvDigest:       "env-kbuild",
		ResolverVersion:      "v1",
	})
	if err != nil {
		t.Fatalf("Parse graph show-info: %v", err)
	}
	graphSpec := *wholeSpec
	graphSpec.Mode = os_build.BuildModeGraph
	graphSpec.RequiredOutputs = []string{"kernel.elf", "rootfs.cpio", "linux.config", "kernel.release", "SHA256SUMS", "manifest.json"}
	graphPlan, err := os_build.PlanGraphBuild(
		&graphSpec,
		"kbuild-graph-good",
		h.child.Policy.ChildSpaceID,
		wholeMat,
		graph,
		nil,
		nil,
		os_build.GraphPlanOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, graphPlan, graphSpec.WorkspaceRevision, graphSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	graphSnap, err := h.runner.Wait(h.ctx, graphPlan)
	if err != nil || graphSnap.Phase != os_build.PhaseSucceeded || !graphSnap.OutputsVerified {
		t.Fatalf("graph Kbuild run failed: phase=%s verified=%v err=%v log=%q", graphSnap.Phase, graphSnap.OutputsVerified, err, graphSnap.FailureLogTail)
	}
	for _, check := range []struct {
		label string
		ref   *block.BlockRef
	}{
		{label: "pkg-linux", ref: graphSnap.Tasks["pkg-linux"].OutputRefs["pkg"]},
		{label: "assemble-images", ref: graphSnap.Tasks["assemble"].OutputRefs["images"]},
	} {
		kcfg, err := readUnixFSFileFromTree(t, h.ctx, h.child.WorldState, check.ref, "linux.config")
		if err != nil || !strings.Contains(string(kcfg), "CONFIG_S4FS=y") || strings.Contains(string(kcfg), "CONFIG_FRAGMENT_ONLY_SENTINEL") {
			t.Fatalf("%s linux.config=%q err=%v", check.label, string(kcfg), err)
		}
		krel, err := readUnixFSFileFromTree(t, h.ctx, h.child.WorldState, check.ref, "kernel.release")
		if err != nil || strings.TrimSpace(string(krel)) != "6.12.1-spacewave" {
			t.Fatalf("%s kernel.release=%q err=%v", check.label, string(krel), err)
		}
	}

	// Verify neither whole nor graph mode falls back to /tmp/in/cfg/linux.fragment when Kbuild writes no .config.
	noKcfgInputs := []os_build.PinnedInput{
		{Name: "buildroot", SourceKey: "os/fixture/kbuild-br-nokcfg", RootRef: noKcfgBRRef, Digest: "br-nokcfg"},
		{Name: "cfg", SourceKey: "os/fixture/kbuild-cfg", RootRef: cfgRef, Digest: "cfg-1"},
	}
	noKcfgMat, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, noKcfgInputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	noKcfgWhole := *wholeSpec
	noKcfgWhole.Inputs = noKcfgInputs
	noKcfgWhole.RequiredOutputs = []string{"kernel.elf", "SHA256SUMS", "manifest.json"}
	noKcfgWholePlan, err := os_build.PlanWholeBuild(&noKcfgWhole, "kbuild-whole-nokcfg", h.child.Policy.ChildSpaceID, noKcfgMat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, noKcfgWholePlan, noKcfgWhole.WorkspaceRevision, noKcfgWhole.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	noKcfgWholeSnap, err := h.runner.Wait(h.ctx, noKcfgWholePlan)
	if err != nil || noKcfgWholeSnap.Phase != os_build.PhaseSucceeded {
		t.Fatalf("no-kcfg whole run failed: phase=%s err=%v log=%q", noKcfgWholeSnap.Phase, err, noKcfgWholeSnap.FailureLogTail)
	}
	wholeNoKcfgManifest, err := os_build.InspectUnixFSTree(h.ctx, h.child.WorldState, "images", noKcfgWholeSnap.Tasks["assemble"].OutputRefs["images"])
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := wholeNoKcfgManifest.FindEntry("linux.config"); ok {
		t.Fatal("whole mode must not fabricate images/linux.config from /tmp/in/cfg/* when Kbuild produced no .config")
	}

	// Repeat the no-cfg-fallback check in graph mode for SW_PKG_NAME=linux.
	noKcfgGraph, err := os_build_showinfo.ParseShowInfo([]byte(`{
		"linux": {"type": "target", "version": "6.12", "build_dir": "build/linux-6.12", "dependencies": [], "install_images": true}
	}`), &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "cfg-kbuild",
		BuildrootRevision:    "br-nokcfg",
		ContainerImageDigest: toolRoot.Digest,
		BuildEnvDigest:       "env-kbuild",
		ResolverVersion:      "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	noKcfgGraphSpec := noKcfgWhole
	noKcfgGraphSpec.Mode = os_build.BuildModeGraph
	noKcfgGraphPlan, err := os_build.PlanGraphBuild(
		&noKcfgGraphSpec,
		"kbuild-graph-nokcfg",
		h.child.Policy.ChildSpaceID,
		noKcfgMat,
		noKcfgGraph,
		nil,
		nil,
		os_build.GraphPlanOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, noKcfgGraphPlan, noKcfgGraphSpec.WorkspaceRevision, noKcfgGraphSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	noKcfgGraphSnap, err := h.runner.Wait(h.ctx, noKcfgGraphPlan)
	if err != nil || noKcfgGraphSnap.Phase != os_build.PhaseSucceeded {
		t.Fatalf("no-kcfg graph run failed: phase=%s err=%v log=%q", noKcfgGraphSnap.Phase, err, noKcfgGraphSnap.FailureLogTail)
	}
	graphNoKcfgManifest, err := os_build.InspectUnixFSTree(h.ctx, h.child.WorldState, "pkg", noKcfgGraphSnap.Tasks["pkg-linux"].OutputRefs["pkg"])
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := graphNoKcfgManifest.FindEntry("linux.config"); ok {
		t.Fatal("graph linux package must not fabricate pkg/linux.config from /tmp/in/cfg/* when Kbuild produced no .config")
	}
}
