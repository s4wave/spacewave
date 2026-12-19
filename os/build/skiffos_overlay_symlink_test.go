package os_build_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/errors"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// TestStoreSkiffOSSourceDirAsUnixFS_PreservesOverlayAndRejectsEscapes verifies
// that StoreSkiffOSSourceDirAsUnixFS preserves real SkiffOS root_overlay
// absolute guest symlinks (such as systemd /dev/null masks) and safe relative
// overlay links without following host paths, while rejecting non-overlay
// absolute links and overlay guest-root escapes.
func TestStoreSkiffOSSourceDirAsUnixFS_PreservesOverlayAndRejectsEscapes(t *testing.T) {
	// Build a SkiffOS source directory mirroring real Thumper root_overlay symlinks.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	srcDir := t.TempDir()
	for _, dir := range []string{
		"configs-base/pre/root_overlay/etc/systemd/system",
		"configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants",
		"configs/virt/qemu/root_overlay/etc/systemd/system",
	} {
		if err := os.MkdirAll(filepath.Join(srcDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/dev/null", filepath.Join(srcDir, "configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(srcDir, "configs/virt/qemu/root_overlay/etc/systemd/system/ninfod.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../skiff-init.service", filepath.Join(srcDir, "configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants/skiff-init.service")); err != nil {
		t.Fatal(err)
	}

	// Import into Space World and verify capture-on-checkout omits absolutes from disk.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	rootRef, err := os_build.StoreSkiffOSSourceDirAsUnixFS(ctx, tb.Engine, "os/sources/skiffos", srcDir, ts)
	if err != nil {
		t.Fatalf("StoreSkiffOSSourceDirAsUnixFS: %v", err)
	}
	outDir := t.TempDir()
	var captured map[string]string
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		srcCs := cs.Clone()
		srcCs.SetRootRef(rootRef)
		srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
		defer srcFS.Release()
		handle, herr := unixfs.NewFSHandle(srcFS)
		if herr != nil {
			return herr
		}
		defer handle.Release()
		var capErr error
		captured, capErr = os_build.CheckoutSkiffOSHandleCapturingOverlaySymlinks(ctx, handle, outDir)
		return capErr
	}); err != nil {
		t.Fatalf("CheckoutSkiffOSHandleCapturingOverlaySymlinks: %v", err)
	}
	if got := captured["configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service"]; got != "/dev/null" {
		t.Fatalf("captured getty@tty1.service = %q, want /dev/null", got)
	}
	if got := captured["configs/virt/qemu/root_overlay/etc/systemd/system/ninfod.service"]; got != "/dev/null" {
		t.Fatalf("captured ninfod.service = %q, want /dev/null", got)
	}
	if _, err := os.Lstat(filepath.Join(outDir, "configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service")); !os.IsNotExist(err) {
		t.Fatalf("expected absolute overlay symlink stripped from host checkout, lstat err=%v", err)
	}
	if got, err := os.Readlink(filepath.Join(outDir, "configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants/skiff-init.service")); err != nil || got != "../skiff-init.service" {
		t.Fatalf("checked-out relative overlay symlink = (%q, %v), want ../skiff-init.service", got, err)
	}

	// Verify malicious non-overlay and overlay-escaping symlinks all fail closed.
	badCases := []struct {
		name   string
		rel    string
		target string
	}{
		{name: "non_overlay_absolute", rel: "configs/base/buildroot/config", target: "/etc/passwd"},
		{name: "non_overlay_dev_null", rel: "scripts/mask", target: "/dev/null"},
		{name: "overlay_rel_escape_above_overlay", rel: "configs/base/root_overlay/etc/escape", target: "../../outside"},
		{name: "overlay_abs_escape", rel: "configs/base/root_overlay/etc/escape", target: "/../etc/passwd"},
		{name: "overlay_abs_ambiguous_dotdot", rel: "configs/base/root_overlay/etc/ambig", target: "/usr/../etc/passwd"},
		{name: "overlay_rel_ambiguous_dotdot", rel: "configs/base/root_overlay/etc/ambig", target: "sub/../file"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			badDir := t.TempDir()
			full := filepath.Join(badDir, tc.rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, full); err != nil {
				t.Fatal(err)
			}
			if _, err := os_build.StoreSkiffOSSourceDirAsUnixFS(ctx, tb.Engine, "os/sources/bad-"+tc.name, badDir, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
				t.Fatalf("StoreSkiffOSSourceDirAsUnixFS(%s) error = %v, want ErrSymlinkEscape", tc.name, err)
			}
		})
	}
}

// TestChildSpace_MaterializeSkiffOSStripsAbsoluteOverlayLinksAndKeepsStrictOthers
// verifies that ChildSpace.MaterializePinnedInputs strips validated
// root_overlay/ absolute guest symlinks from "skiffos" and "layer-0" child
// Space trees while preserving safe relative links, and keeps non-SkiffOS
// inputs ("buildroot", "dl") strictly relative.
func TestChildSpace_MaterializeSkiffOSStripsAbsoluteOverlayLinksAndKeepsStrictOthers(t *testing.T) {
	// Set up isolated parent and child Spaces with explicit read grants.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 11, 5, 0, 0, time.UTC)
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer parentTB.Release()
	childTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer childTB.Release()
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:  "child-space-skiff-overlay",
		ParentSpaceID: "parent-space-skiff-overlay",
		ReadInputs: map[string]struct{}{
			"os/sources/skiffos":   {},
			"os/sources/buildroot": {},
		},
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, childTB.Volume.GetPeerID())
	if err != nil {
		t.Fatal(err)
	}

	// Store a SkiffOS tree containing both /dev/null mask and safe relative overlay links.
	srcDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(srcDir, "configs-base/pre/root_overlay/etc/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "configs-base/pre/root_overlay/usr/lib/systemd/system/wants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(srcDir, "configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../skiff-init.service", filepath.Join(srcDir, "configs-base/pre/root_overlay/usr/lib/systemd/system/wants/skiff-init.service")); err != nil {
		t.Fatal(err)
	}
	parentRef, err := os_build.StoreSkiffOSSourceDirAsUnixFS(ctx, parentTB.Engine, "os/sources/skiffos", srcDir, ts)
	if err != nil {
		t.Fatalf("StoreSkiffOSSourceDirAsUnixFS: %v", err)
	}

	// Materialize as "skiffos": absolute mask is stripped, relative link preserved.
	mat, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, []os_build.PinnedInput{
		{Name: "skiffos", SourceKey: "os/sources/skiffos", RootRef: parentRef},
	}, ts)
	if err != nil {
		t.Fatalf("MaterializePinnedInputs(skiffos): %v", err)
	}
	manifest, err := os_build.InspectUnixFSTree(ctx, childTB.WorldState, "skiffos", mat["skiffos"])
	if err != nil {
		t.Fatalf("InspectUnixFSTree(child skiffos): %v", err)
	}
	if _, found := manifest.FindEntry("configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service"); found {
		t.Fatalf("expected absolute overlay symlink to be stripped from child Space input")
	}
	relEnt, ok := manifest.FindEntry("configs-base/pre/root_overlay/usr/lib/systemd/system/wants/skiff-init.service")
	if !ok || relEnt.SymlinkTarget != "../skiff-init.service" {
		t.Fatalf("child skiffos relative overlay symlink = (%v, %+v), want ../skiff-init.service", ok, relEnt)
	}

	// Materializing the exact same tree as non-SkiffOS "buildroot" MUST fail closed.
	if _, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, []os_build.PinnedInput{
		{Name: "buildroot", SourceKey: "os/sources/buildroot", RootRef: parentRef},
	}, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
		t.Fatalf("MaterializePinnedInputs(buildroot) error = %v, want ErrSymlinkEscape", err)
	}
}
