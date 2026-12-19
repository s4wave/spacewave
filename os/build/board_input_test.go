package os_build_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	os_build "github.com/s4wave/spacewave/os/build"
)

// TestPrepareBoardInputsRewritesAndCapturesSymlinks verifies that
// PrepareBoardInputs rewrites host paths to sandbox-internal paths, isolates
// BR2_CCACHE_DIR, captures root_overlay symlinks for restoration in
// pre_build.sh, applies Buildroot/kernel overrides, and stages only required
// offline downloads without modifying read-only source trees.
func TestPrepareBoardInputsRewritesAndCapturesSymlinks(t *testing.T) {
	// Build an isolated synthetic read-only SkiffOS checkout and download cache.
	base := t.TempDir()
	srcRoot := filepath.Join(base, "ro-skiffos")
	dlRoot := filepath.Join(base, "ro-dl")
	outRoot := filepath.Join(base, "staged")
	hostPrefix := "/home/core/build/skiffos-drive-01ma72/board-88fedcca/src"

	writeTestFile(t, filepath.Join(srcRoot, "configs-base", "pre", "buildroot_ext", "external.desc"), "name: SKIFFOS\n")
	writeTestFile(t, filepath.Join(srcRoot, "configs-base", "pre", "root_overlay", "etc", "skiff.conf"), "ok=1\n")
	if err := os.MkdirAll(filepath.Join(srcRoot, "configs-base", "pre", "root_overlay", "etc", "systemd", "system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(srcRoot, "configs-base", "pre", "root_overlay", "etc", "systemd", "system", "masked.service")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(srcRoot, "configs", "intel", "x64", "root_overlay", "opt", "skiff", "board.txt"), "intel-x64\n")
	writeTestFile(t, filepath.Join(srcRoot, "configs", "virt", "qemu", "root_overlay", "etc", "skiff", "swap.env"), "SWAP=0\n")
	if err := os.MkdirAll(filepath.Join(srcRoot, "configs", "virt", "qemu", "root_overlay", "usr", "lib", "systemd", "system", "multi-user.target.wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../skiff-status.service", filepath.Join(srcRoot, "configs", "virt", "qemu", "root_overlay", "usr", "lib", "systemd", "system", "multi-user.target.wants", "skiff-status.service")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(srcRoot, "workspaces", ".config_skiffos", "skiff_config"), "intel/x64,virt/qemu\n")
	writeTestFile(t, filepath.Join(srcRoot, "workspaces", ".config_skiffos", "kernel", "config"), "CONFIG_VIRTIO_BLK=y\n")
	writeTestFile(t, filepath.Join(srcRoot, "workspaces", ".config_skiffos", "bind_env.sh"),
		"export SKIFF_ROOT_DIR=\""+hostPrefix+"\"\n"+
			"export SKIFF_WORKSPACE_DIR=\""+hostPrefix+"/workspaces/skiffos\"\n"+
			"export SKIFF_BUILDROOT_DIR=\""+hostPrefix+"/workspaces/skiffos\"\n",
	)
	writeTestFile(t, filepath.Join(srcRoot, "workspaces", ".config_skiffos", "pre_build.sh"),
		"#!/bin/bash\nset -eo pipefail\n"+
			"source "+hostPrefix+"/workspaces/.config_skiffos//bind_env.sh\n"+
			"cd "+hostPrefix+"/workspaces/skiffos\n"+
			"echo \"$(tput smso)Executing hook: "+hostPrefix+"/configs-base/pre/hooks/pre.sh$(tput sgr0)\"\n",
	)
	writeTestFile(t, filepath.Join(srcRoot, "workspaces", ".config_skiffos", "post_build.sh"),
		"#!/bin/bash\nset -eo pipefail\n"+
			"source "+hostPrefix+"/workspaces/.config_skiffos//bind_env.sh\n"+
			"cd "+hostPrefix+"/workspaces/skiffos\n",
	)

	cfgPath := filepath.Join(base, "ref.config")
	writeTestFile(t, cfgPath, strings.Join([]string{
		`BR2_EXTERNAL_NAMES="SKIFFOS"`,
		`BR2_EXTERNAL_SKIFFOS_PATH="` + hostPrefix + `/configs-base/pre/buildroot_ext"`,
		`BR2_CCACHE=y`,
		`BR2_CCACHE_DIR="` + hostPrefix + `/workspaces/.ccache/skiffos"`,
		`BR2_ROOTFS_OVERLAY="` + hostPrefix + `/configs-base/pre/root_overlay ` + hostPrefix + `/configs/intel/x64/root_overlay ` + hostPrefix + `/configs/virt/qemu/root_overlay"`,
		`BR2_ROOTFS_POST_BUILD_SCRIPT="` + hostPrefix + `/workspaces/.config_skiffos//pre_build.sh"`,
		`BR2_ROOTFS_POST_IMAGE_SCRIPT="` + hostPrefix + `/workspaces/.config_skiffos//post_build.sh"`,
		`BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="` + hostPrefix + `/workspaces/.config_skiffos//kernel/config"`,
		`BR2_TARGET_GENERIC_HOSTNAME="skiffos-88fedcca"`,
	}, "\n")+"\n")

	showInfoPath := filepath.Join(base, "show-info.json")
	writeTestFile(t, showInfoPath, `{
		"busybox": {"type": "target", "dl_dir": "busybox", "downloads": [{"source": "busybox-1.38.0.tar.bz2"}]},
		"linux": {"type": "target", "dl_dir": "linux", "downloads": [{"source": "linux-7.3.9.tar.xz"}]}
	}`)
	writeTestFile(t, filepath.Join(dlRoot, "busybox", "busybox-1.38.0.tar.bz2"), "bb-tarball")
	writeTestFile(t, filepath.Join(dlRoot, "linux", "linux-7.3.9.tar.xz"), "linux-tarball")
	writeTestFile(t, filepath.Join(dlRoot, "unused", "unused.tar.gz"), "unused")

	// Run PrepareBoardInputs with both Buildroot and Linux fragment overrides.
	res, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          srcRoot,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlRoot,
		ShowInfoPath:        showInfoPath,
		OutputDir:           outRoot,
		ExtraBuildrootConfig: []string{
			`BR2_TARGET_GENERIC_HOSTNAME="skiffos-edited"`,
			`BR2_PACKAGE_HTOP=y`,
		},
		ExtraKernelFragment: []string{
			`CONFIG_WIREGUARD=m`,
		},
	})
	if err != nil {
		t.Fatalf("PrepareBoardInputs failed: %v", err)
	}

	// Verify rewritten buildroot.config contains sandbox paths, overrides, and zero /home/ leaks.
	rawCfg, err := os.ReadFile(filepath.Join(res.CfgDir, "buildroot.config"))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := string(rawCfg)
	if strings.Contains(cfgText, "/home/") {
		t.Fatalf("rewritten buildroot.config leaked /home/: %s", cfgText)
	}
	for _, want := range []string{
		`BR2_EXTERNAL_SKIFFOS_PATH="/tmp/in/skiffos/configs-base/pre/buildroot_ext"`,
		`BR2_CCACHE_DIR="/tmp/work/ccache"`,
		`BR2_ROOTFS_POST_BUILD_SCRIPT="/tmp/in/skiffos/workspaces/.config_skiffos/pre_build.sh"`,
		`BR2_TARGET_GENERIC_HOSTNAME="skiffos-edited"`,
		`BR2_PACKAGE_HTOP=y`,
	} {
		if !strings.Contains(cfgText, want) {
			t.Fatalf("rewritten buildroot.config missing %q", want)
		}
	}

	// Verify captured overlay symlinks are restored by pre_build.sh and no symlinks remain in staged skiffos/.
	if len(res.OverlaySymlinks) != 2 {
		t.Fatalf("captured %d overlay symlinks, want 2: %+v", len(res.OverlaySymlinks), res.OverlaySymlinks)
	}
	preBytes, err := os.ReadFile(filepath.Join(res.SkiffOSDir, "workspaces", ".config_skiffos", "pre_build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	preText := string(preBytes)
	if strings.Contains(preText, "tput") || strings.Contains(preText, "/home/") {
		t.Fatalf("rewritten pre_build.sh retained tput or /home/: %s", preText)
	}
	if !strings.Contains(preText, "ln -sfn '/dev/null' \"${SW_TARGET_DIR}/etc/systemd/system/masked.service\"") {
		t.Fatalf("pre_build.sh missing masked.service symlink restoration:\n%s", preText)
	}
	if !strings.Contains(preText, "ln -sfn '../skiff-status.service'") {
		t.Fatalf("pre_build.sh missing skiff-status.service symlink restoration:\n%s", preText)
	}

	// Verify kernel fragment edit landed and only required downloads were staged.
	kfrag, err := os.ReadFile(filepath.Join(res.SkiffOSDir, "workspaces", ".config_skiffos", "kernel", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kfrag), "CONFIG_WIREGUARD=m") {
		t.Fatalf("kernel fragment missing override: %s", string(kfrag))
	}
	if res.DownloadCount != 2 {
		t.Fatalf("DownloadCount=%d, want 2", res.DownloadCount)
	}
	if _, err := os.Stat(filepath.Join(res.DownloadsDir, "unused", "unused.tar.gz")); !os.IsNotExist(err) {
		t.Fatal("unused tarball should not have been staged when show-info.json filters downloads")
	}
}

// TestPrepareBoardInputsFailsClosed verifies that missing downloads, host /home/
// leaks, and overlapping output directories are rejected before staging.
func TestPrepareBoardInputsFailsClosed(t *testing.T) {
	// Reject "/" or overlapping output directories during validation.
	base := t.TempDir()
	srcRoot := filepath.Join(base, "src")
	dlRoot := filepath.Join(base, "dl")
	cfgPath := filepath.Join(base, "ref.config")
	writeTestFile(t, filepath.Join(srcRoot, "configs-base", "pre", "marker"), "ok")
	writeTestFile(t, filepath.Join(dlRoot, "busybox", "busybox.tar.bz2"), "bb")
	writeTestFile(t, cfgPath, "BR2_x86_64=y\n")

	if _, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          srcRoot,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlRoot,
		OutputDir:           "/",
	}); !errors.Is(err, os_build.ErrInvalidSpec) {
		t.Fatalf("root output dir err=%v, want ErrInvalidSpec", err)
	}
	if _, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          srcRoot,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlRoot,
		OutputDir:           filepath.Join(srcRoot, "nested"),
	}); !errors.Is(err, os_build.ErrInvalidSpec) {
		t.Fatalf("overlapping output dir err=%v, want ErrInvalidSpec", err)
	}

	// Reject a missing required download declared in show-info.json.
	showInfoPath := filepath.Join(base, "show-info.json")
	writeTestFile(t, showInfoPath, `{"linux": {"type": "target", "dl_dir": "linux", "downloads": [{"source": "linux-7.3.9.tar.xz"}]}}`)
	if _, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          srcRoot,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlRoot,
		ShowInfoPath:        showInfoPath,
		OutputDir:           filepath.Join(base, "out-missing-dl"),
	}); !errors.Is(err, os_build.ErrOutputIncomplete) {
		t.Fatalf("missing download err=%v, want ErrOutputIncomplete", err)
	}

	// Reject a stray /home/ reference that did not match SourcePrefixToRewrite.
	leakCfg := filepath.Join(base, "leak.config")
	writeTestFile(t, leakCfg, `BR2_ROOTFS_OVERLAY="/home/other-user/leaked"`+"\n")
	if _, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:            srcRoot,
		BuildrootConfigPath:   leakCfg,
		DownloadsDir:          dlRoot,
		OutputDir:             filepath.Join(base, "out-leak"),
		SourcePrefixToRewrite: "/home/core/expected",
	}); !errors.Is(err, os_build.ErrInvalidSpec) {
		t.Fatalf("unrewritten /home/ err=%v, want ErrInvalidSpec", err)
	}
}

// writeTestFile creates parent directories and writes content to p.
func writeTestFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
