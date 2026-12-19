package os_build_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_checkout "github.com/s4wave/spacewave/db/unixfs/checkout"
	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// plainFS hides fs.ReadLinkFS so tests can verify symlinks are rejected rather
// than silently skipped when the source fs.FS cannot read link targets.
type plainFS struct {
	inner fs.FS
}

// Open delegates file opening to the wrapped fs.FS.
func (p plainFS) Open(name string) (fs.File, error) {
	return p.inner.Open(name)
}

// ReadDir delegates directory listing to the wrapped fs.FS.
func (p plainFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(p.inner, name)
}

// writeRawUnixFSSymlinkTree creates a UnixFS tree directly via unixfs_block
// containing a single symlink at subDir/linkName with raw target components,
// bypassing os_build validation so negative transport tests can verify rejection.
func writeRawUnixFSSymlinkTree(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	subDir string,
	linkName string,
	targetParts []string,
	targetIsAbs bool,
	ts time.Time,
) *block.BlockRef {
	// Write the raw UnixFS directory and symlink block graph into engine.
	t.Helper()
	var rootRef *block.BlockRef
	pbTS := timestamp.New(ts)
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, pbTS)
			bcs.SetBlock(rootNode, true)
			fsTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if err != nil {
				return err
			}
			dest := fsTree
			if subDir != "" {
				dest, err = fsTree.Mknod(subDir, unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, pbTS)
				if err != nil {
					return err
				}
			}
			_, err = dest.Symlink(
				false,
				linkName,
				unixfs_block.NewFSSymlink(unixfs_block.NewFSPath(targetParts, targetIsAbs)),
				pbTS,
			)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		rootRef = ref.GetRootRef()
		return nil
	})
	if err != nil {
		t.Fatalf("write raw symlink tree %s: %v", objKey, err)
	}
	return rootRef
}

// TestStoreDirAsUnixFS_PreservesSafeRelativeSymlinks verifies that importing a
// host directory with safe relative symlinks (including dangling overlay links,
// self-dot links, and root-bounded parent links) preserves every target through
// UnixFS storage, InspectUnixFSTree, and checkout back to disk.
func TestStoreDirAsUnixFS_PreservesSafeRelativeSymlinks(t *testing.T) {
	// Build a temporary host directory matching a SkiffOS root_overlay layout.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	srcDir := t.TempDir()
	for _, dir := range []string{
		"bin",
		"etc/systemd/system/multi-user.target.wants",
		"usr/bin",
		"dir",
	} {
		if err := os.MkdirAll(filepath.Join(srcDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(srcDir, "bin/busybox"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "etc/os-release"), []byte("NAME=SkiffOS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantLinks := map[string]string{
		"etc/mtab-link": "os-release",
		"usr/bin/sh":    "../../bin/busybox",
		"etc/systemd/system/multi-user.target.wants/app.service": "../../../../usr/lib/systemd/system/app.service",
		"dir/self":     ".",
		"dir/root-ref": "..",
	}
	for rel, target := range wantLinks {
		if err := os.Symlink(target, filepath.Join(srcDir, rel)); err != nil {
			t.Fatalf("create symlink %s -> %s: %v", rel, target, err)
		}
	}

	// Import the host directory into an in-memory World and inspect it back.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	rootRef, err := os_build.StoreDirAsUnixFS(ctx, tb.Engine, "os/fixture/overlay", srcDir, ts)
	if err != nil {
		t.Fatalf("StoreDirAsUnixFS: %v", err)
	}
	manifest, err := os_build.InspectUnixFSTree(ctx, tb.WorldState, "overlay", rootRef)
	if err != nil {
		t.Fatalf("InspectUnixFSTree: %v", err)
	}

	// Assert every regular file and safe relative symlink target is preserved.
	for _, filePath := range []string{"bin/busybox", "etc/os-release"} {
		ent, ok := manifest.FindEntry(filePath)
		if !ok {
			t.Fatalf("missing regular file %q in manifest", filePath)
		}
		if ent.Mode&fs.ModeSymlink != 0 || ent.SHA256 == "" {
			t.Fatalf("unexpected file entry for %q: %+v", filePath, ent)
		}
	}
	for rel, wantTarget := range wantLinks {
		ent, ok := manifest.FindEntry(rel)
		if !ok {
			t.Fatalf("missing symlink %q in manifest", rel)
		}
		if ent.Mode&fs.ModeSymlink == 0 {
			t.Fatalf("entry %q mode %v missing ModeSymlink", rel, ent.Mode)
		}
		if ent.SymlinkTarget != wantTarget {
			t.Fatalf("symlink %q target = %q, want %q", rel, ent.SymlinkTarget, wantTarget)
		}
	}

	// Check out the stored UnixFS tree to a fresh directory and verify on-disk links.
	outDir := t.TempDir()
	if err := tb.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		treeCs := cs.Clone()
		treeCs.SetRootRef(rootRef)
		treeFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return err
		}
		defer handle.Release()
		return unixfs_checkout.Checkout(ctx, outDir, handle, nil)
	}); err != nil {
		t.Fatalf("checkout stored UnixFS tree: %v", err)
	}
	for rel, wantTarget := range wantLinks {
		gotTarget, err := os.Readlink(filepath.Join(outDir, rel))
		if err != nil {
			t.Fatalf("readlink checked-out %q: %v", rel, err)
		}
		if gotTarget != wantTarget {
			t.Fatalf("checked-out symlink %q target = %q, want %q", rel, gotTarget, wantTarget)
		}
	}
}

// TestChildSpace_MaterializeAndPromotePreservesSymlinks verifies that both
// ChildSpace.MaterializePinnedInputs and ChildSpace.PromoteVerifiedOutputs
// preserve safe relative symlinks across isolated parent and child Spaces.
func TestChildSpace_MaterializeAndPromotePreservesSymlinks(t *testing.T) {
	// Set up isolated parent and child Spaces with explicit read and promote grants.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 9, 5, 0, 0, time.UTC)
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
		ChildSpaceID:   "child-space-symlink-transport",
		ParentSpaceID:  "parent-space-symlink-transport",
		ReadInputs:     map[string]struct{}{"os/fixture/skiffos": {}},
		PromoteTargets: map[string]struct{}{"os/artifacts/images": {}},
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, childTB.Volume.GetPeerID())
	if err != nil {
		t.Fatal(err)
	}

	// Store a parent SkiffOS overlay input with symlinks and materialize it into child.
	inputDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(inputDir, "configs/base/root_overlay/usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(inputDir, "configs/base/root_overlay/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inputDir, "configs/base/root_overlay/bin/busybox"), []byte("busybox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../bin/busybox", filepath.Join(inputDir, "configs/base/root_overlay/usr/bin/sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../lib/systemd/system/skiff.service", filepath.Join(inputDir, "configs/base/root_overlay/usr/bin/skiff-unit")); err != nil {
		t.Fatal(err)
	}
	parentInputRef, err := os_build.StoreDirAsUnixFS(ctx, parentTB.Engine, "os/fixture/skiffos", inputDir, ts)
	if err != nil {
		t.Fatalf("store parent input: %v", err)
	}
	parentInputManifest, err := os_build.InspectUnixFSTree(ctx, parentTB.WorldState, "skiffos", parentInputRef)
	if err != nil {
		t.Fatalf("inspect parent input: %v", err)
	}
	materialized, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, []os_build.PinnedInput{
		{Name: "skiffos", SourceKey: "os/fixture/skiffos", RootRef: parentInputRef},
	}, ts)
	if err != nil {
		t.Fatalf("MaterializePinnedInputs: %v", err)
	}
	childInputManifest, err := os_build.InspectUnixFSTree(ctx, childTB.WorldState, "skiffos", materialized["skiffos"])
	if err != nil {
		t.Fatalf("inspect child input: %v", err)
	}
	if childInputManifest.Digest != parentInputManifest.Digest {
		t.Fatalf("child input digest %s != parent input digest %s", childInputManifest.Digest, parentInputManifest.Digest)
	}
	for rel, wantTarget := range map[string]string{
		"configs/base/root_overlay/usr/bin/sh":         "../../bin/busybox",
		"configs/base/root_overlay/usr/bin/skiff-unit": "../lib/systemd/system/skiff.service",
	} {
		ent, ok := childInputManifest.FindEntry(rel)
		if !ok || ent.SymlinkTarget != wantTarget {
			t.Fatalf("child input symlink %q = (%v, %+v), want target %q", rel, ok, ent, wantTarget)
		}
	}

	// Store a child output tree with symlinks and promote it into parent Space.
	outDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "bzImage"), []byte("kernel-image-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bzImage", filepath.Join(outDir, "vmlinuz")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../bzImage", filepath.Join(outDir, "nested/latest")); err != nil {
		t.Fatal(err)
	}
	childOutRef, err := os_build.StoreDirAsUnixFS(ctx, childTB.Engine, "forge/job/os-1/images", outDir, ts)
	if err != nil {
		t.Fatalf("store child output: %v", err)
	}
	childOutManifest, err := os_build.InspectUnixFSTree(ctx, childTB.WorldState, "images", childOutRef)
	if err != nil {
		t.Fatalf("inspect child output: %v", err)
	}
	snap := &os_build.RunSnapshot{
		RunID:           "run-symlink-promote",
		Phase:           os_build.PhaseSucceeded,
		OutputsVerified: true,
		Tasks: map[string]*os_build.TaskSnapshot{
			"compile": {
				Name:       "compile",
				OutputRefs: map[string]*block.BlockRef{"images": childOutRef},
			},
		},
	}
	promotedRef, err := child.PromoteVerifiedOutputs(ctx, parentTB.Engine, snap, "images", "os/artifacts/images", ts)
	if err != nil {
		t.Fatalf("PromoteVerifiedOutputs: %v", err)
	}
	promotedManifest, err := os_build.InspectUnixFSTree(ctx, parentTB.WorldState, "images", promotedRef)
	if err != nil {
		t.Fatalf("inspect promoted output: %v", err)
	}
	if promotedManifest.Digest != childOutManifest.Digest {
		t.Fatalf("promoted output digest %s != child output digest %s", promotedManifest.Digest, childOutManifest.Digest)
	}
	for rel, wantTarget := range map[string]string{
		"vmlinuz":       "bzImage",
		"nested/latest": "../bzImage",
	} {
		ent, ok := promotedManifest.FindEntry(rel)
		if !ok || ent.SymlinkTarget != wantTarget {
			t.Fatalf("promoted symlink %q = (%v, %+v), want target %q", rel, ok, ent, wantTarget)
		}
	}
}

// TestStoreDirAsUnixFS_RejectsEscapingAndUnsupportedLinks verifies that
// StoreDirAsUnixFS fails closed on absolute symlinks, escaping relative
// symlinks, and unsupported special files such as FIFOs.
func TestStoreDirAsUnixFS_RejectsEscapingAndUnsupportedLinks(t *testing.T) {
	// Set up an in-memory World shared by the negative import subtests.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 9, 10, 0, 0, time.UTC)
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Exercise each forbidden symlink shape and verify ErrSymlinkEscape is returned.
	escapeCases := []struct {
		name   string
		rel    string
		target string
	}{
		{name: "absolute_root", rel: "abs", target: "/etc/passwd"},
		{name: "absolute_nested", rel: "a/b/abs", target: "/bin/sh"},
		{name: "root_parent_escape", rel: "escape", target: "../outside"},
		{name: "root_dotdot", rel: "up", target: ".."},
		{name: "nested_multi_escape", rel: "a/b/escape", target: "../../../etc/passwd"},
		{name: "backtracking_escape", rel: "a/escape", target: "sub/../../../outside"},
		{name: "ambiguous_intermediate_dotdot", rel: "a/b/ambiguous", target: "sub/../file"},
		{name: "ambiguous_trailing_dotdot", rel: "a/b/ambiguous-up", target: "sub/.."},
		{name: "ambiguous_leading_and_intermediate_dotdot", rel: "a/b/ambiguous-mixed", target: "../sub/../file"},
	}
	for _, tc := range escapeCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			full := filepath.Join(dir, tc.rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, full); err != nil {
				t.Fatal(err)
			}
			if _, err := os_build.StoreDirAsUnixFS(ctx, tb.Engine, "os/fixture/"+tc.name, dir, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
				t.Fatalf("StoreDirAsUnixFS(%s -> %s) error = %v, want ErrSymlinkEscape", tc.rel, tc.target, err)
			}
		})
	}

	// Verify unsupported special filesystem entries such as FIFOs are rejected explicitly.
	t.Run("fifo_entry", func(t *testing.T) {
		dir := t.TempDir()
		fifoPath := filepath.Join(dir, "pipe")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		if _, err := os_build.StoreDirAsUnixFS(ctx, tb.Engine, "os/fixture/fifo", dir, ts); !errors.Is(err, os_build.ErrUnsupportedEntry) {
			t.Fatalf("StoreDirAsUnixFS(fifo) error = %v, want ErrUnsupportedEntry", err)
		}
	})
}

// TestStoreFSAsWorldObject_RejectsUnreadableSymlinkFS verifies that an fs.FS
// containing a symlink without fs.ReadLinkFS is rejected explicitly rather than
// silently stripped, while fstest.MapFS with safe relative links succeeds.
func TestStoreFSAsWorldObject_RejectsUnreadableSymlinkFS(t *testing.T) {
	// Set up an in-memory World for fs.FS import checks.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 9, 15, 0, 0, time.UTC)
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Confirm an fs.FS without ReadLinkFS fails closed when it contains a symlink.
	mfs := fstest.MapFS{
		"dir/target.txt": &fstest.MapFile{Data: []byte("ok"), Mode: 0o644, ModTime: ts},
		"dir/link":       &fstest.MapFile{Data: []byte("target.txt"), Mode: fs.ModeSymlink | 0o777, ModTime: ts},
	}
	if _, err := os_build.StoreFSAsWorldObject(ctx, tb.Engine, "os/fixture/plain", plainFS{inner: mfs}, ts); !errors.Is(err, os_build.ErrUnsupportedEntry) {
		t.Fatalf("StoreFSAsWorldObject(plainFS) error = %v, want ErrUnsupportedEntry", err)
	}

	// Confirm fstest.MapFS (which implements ReadLinkFS) preserves the safe symlink.
	ref, err := os_build.StoreFSAsWorldObject(ctx, tb.Engine, "os/fixture/mapfs", mfs, ts)
	if err != nil {
		t.Fatalf("StoreFSAsWorldObject(MapFS): %v", err)
	}
	manifest, err := os_build.InspectUnixFSTree(ctx, tb.WorldState, "mapfs", ref)
	if err != nil {
		t.Fatalf("InspectUnixFSTree: %v", err)
	}
	ent, ok := manifest.FindEntry("dir/link")
	if !ok || ent.SymlinkTarget != "target.txt" {
		t.Fatalf("mapfs symlink = (%v, %+v), want target.txt", ok, ent)
	}
}

// TestChildSpace_RejectsEscapingSymlinksInRawUnixFSTree verifies that raw
// UnixFS trees carrying absolute, escaping, or empty symlinks are rejected by
// InspectUnixFSTree, MaterializePinnedInputs, and PromoteVerifiedOutputs.
func TestChildSpace_RejectsEscapingSymlinksInRawUnixFSTree(t *testing.T) {
	// Set up isolated parent and child Spaces with explicit grants for the raw test trees.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 9, 20, 0, 0, time.UTC)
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

	// Exercise absolute, escaping, and empty symlinks across inspect, materialize, and promote.
	cases := []struct {
		name        string
		subDir      string
		linkName    string
		targetParts []string
		targetIsAbs bool
		wantErr     error
	}{
		{
			name:        "raw_absolute",
			subDir:      "etc",
			linkName:    "leak",
			targetParts: []string{"etc", "passwd"},
			targetIsAbs: true,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "raw_escaping",
			subDir:      "a",
			linkName:    "leak",
			targetParts: []string{"..", "..", "secret"},
			targetIsAbs: false,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "raw_empty",
			subDir:      "a",
			linkName:    "empty",
			targetParts: nil,
			targetIsAbs: false,
			wantErr:     os_build.ErrUnsupportedEntry,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parentKey := "os/fixture/" + tc.name
			promoteKey := "os/artifacts/" + tc.name
			policy := &os_build.ChildSpacePolicy{
				ChildSpaceID:   "child-space-raw-" + tc.name,
				ParentSpaceID:  "parent-space-raw-" + tc.name,
				ReadInputs:     map[string]struct{}{parentKey: {}},
				PromoteTargets: map[string]struct{}{promoteKey: {}},
			}
			child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, childTB.Volume.GetPeerID())
			if err != nil {
				t.Fatal(err)
			}

			parentRef := writeRawUnixFSSymlinkTree(t, ctx, parentTB.Engine, parentKey, tc.subDir, tc.linkName, tc.targetParts, tc.targetIsAbs, ts)
			if _, err := os_build.InspectUnixFSTree(ctx, parentTB.WorldState, tc.name, parentRef); !errors.Is(err, tc.wantErr) {
				t.Fatalf("InspectUnixFSTree(%s) error = %v, want %v", tc.name, err, tc.wantErr)
			}
			if _, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, []os_build.PinnedInput{
				{Name: tc.name, SourceKey: parentKey, RootRef: parentRef},
			}, ts); !errors.Is(err, tc.wantErr) {
				t.Fatalf("MaterializePinnedInputs(%s) error = %v, want %v", tc.name, err, tc.wantErr)
			}

			childRef := writeRawUnixFSSymlinkTree(t, ctx, childTB.Engine, "forge/job/"+tc.name, tc.subDir, tc.linkName, tc.targetParts, tc.targetIsAbs, ts)
			snap := &os_build.RunSnapshot{
				RunID:           "run-" + tc.name,
				Phase:           os_build.PhaseSucceeded,
				OutputsVerified: true,
				Tasks: map[string]*os_build.TaskSnapshot{
					"compile": {
						Name:       "compile",
						OutputRefs: map[string]*block.BlockRef{"images": childRef},
					},
				},
			}
			if _, err := child.PromoteVerifiedOutputs(ctx, parentTB.Engine, snap, "images", promoteKey, ts); !errors.Is(err, tc.wantErr) {
				t.Fatalf("PromoteVerifiedOutputs(%s) error = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

// TestChildSpace_PromoteGuestRootRolePreservesAbsoluteLinksAndDigest verifies
// that verified guest root role outputs ("role:*") preserve guest-root absolute
// symlinks (such as bin/sh -> /usr/bin/dash) and TreeManifest digests across
// Spaces without following host links, while inputs and non-role outputs stay
// strictly relative.
func TestChildSpace_PromoteGuestRootRolePreservesAbsoluteLinksAndDigest(t *testing.T) {
	// Set up isolated parent and child Spaces with explicit grants.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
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
		ChildSpaceID:   "child-space-role-guest-root",
		ParentSpaceID:  "parent-space-role-guest-root",
		ReadInputs:     map[string]struct{}{"os/artifacts/base-root": {}},
		PromoteTargets: map[string]struct{}{"os/artifacts/base-root": {}, "os/artifacts/images": {}},
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, childTB.Volume.GetPeerID())
	if err != nil {
		t.Fatal(err)
	}

	// Build a verified guest rootfs tree in childTB containing guest-root absolute
	// and safe relative symlinks (matching os/sources Debian/SkiffOS role:base_root).
	var childRef *block.BlockRef
	pbTS := timestamp.New(ts)
	if err := world.ExecTransaction(ctx, childTB.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, err := world.CreateWorldObject(ctx, ws, "forge/job/sources-handoff/role-base-root", func(bcs *block.Cursor) error {
			rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, pbTS)
			bcs.SetBlock(rootNode, true)
			fsTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
			if err != nil {
				return err
			}
			binDir, err := fsTree.Mknod("bin", unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, pbTS)
			if err != nil {
				return err
			}
			if _, err := binDir.Symlink(false, "sh", unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"usr", "bin", "dash"}, true)), pbTS); err != nil {
				return err
			}
			etcDir, err := fsTree.Mknod("etc", unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, pbTS)
			if err != nil {
				return err
			}
			if _, err := etcDir.Symlink(false, "mtab", unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"proc", "self", "mounts"}, true)), pbTS); err != nil {
				return err
			}
			usrDir, err := fsTree.Mknod("usr", unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, pbTS)
			if err != nil {
				return err
			}
			usrBinDir, err := usrDir.Mknod("bin", unixfs_block.NodeType_NodeType_DIRECTORY, nil, 0o755, pbTS)
			if err != nil {
				return err
			}
			if _, err := usrBinDir.Symlink(false, "sh", unixfs_block.NewFSSymlink(unixfs_block.NewFSPath([]string{"..", "..", "bin", "sh"}, false)), pbTS); err != nil {
				return err
			}
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		childRef = ref.GetRootRef()
		return nil
	}); err != nil {
		t.Fatalf("seed guest rootfs tree: %v", err)
	}

	// Inspect and promote role:base_root, confirming exact guest link targets and digest parity.
	childManifest, err := os_build.InspectUnixFSTree(ctx, childTB.WorldState, "role:base_root", childRef)
	if err != nil {
		t.Fatalf("InspectUnixFSTree(role:base_root): %v", err)
	}
	snap := &os_build.RunSnapshot{
		RunID:           "run-role-base-root",
		Phase:           os_build.PhaseSucceeded,
		OutputsVerified: true,
		Tasks: map[string]*os_build.TaskSnapshot{
			"sources-handoff": {
				Name:       "sources-handoff",
				OutputRefs: map[string]*block.BlockRef{"role:base_root": childRef, "images": childRef},
			},
		},
	}
	promotedRef, err := child.PromoteVerifiedOutputs(ctx, parentTB.Engine, snap, "role:base_root", "os/artifacts/base-root", ts)
	if err != nil {
		t.Fatalf("PromoteVerifiedOutputs(role:base_root): %v", err)
	}
	promotedManifest, err := os_build.InspectUnixFSTree(ctx, parentTB.WorldState, "role:base_root", promotedRef)
	if err != nil {
		t.Fatalf("InspectUnixFSTree(promoted role:base_root): %v", err)
	}
	if promotedManifest.Digest != childManifest.Digest {
		t.Fatalf("promoted role:base_root digest %s != child digest %s", promotedManifest.Digest, childManifest.Digest)
	}
	for rel, wantTarget := range map[string]string{
		"bin/sh":     "/usr/bin/dash",
		"etc/mtab":   "/proc/self/mounts",
		"usr/bin/sh": "../../bin/sh",
	} {
		ent, ok := promotedManifest.FindEntry(rel)
		if !ok || ent.SymlinkTarget != wantTarget {
			t.Fatalf("promoted %q = (%v, %+v), want target %q", rel, ok, ent, wantTarget)
		}
	}

	// Confirm inputs and non-role outputs remain strictly relative and reject /usr/bin/dash.
	if _, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, []os_build.PinnedInput{
		{Name: "base-root-input", SourceKey: "os/artifacts/base-root", RootRef: promotedRef},
	}, ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
		t.Fatalf("MaterializePinnedInputs(absolute link) error = %v, want ErrSymlinkEscape", err)
	}
	if _, err := child.PromoteVerifiedOutputs(ctx, parentTB.Engine, snap, "images", "os/artifacts/images", ts); !errors.Is(err, os_build.ErrSymlinkEscape) {
		t.Fatalf("PromoteVerifiedOutputs(images, absolute link) error = %v, want ErrSymlinkEscape", err)
	}
}

// TestChildSpace_PromoteGuestRootRoleRejectsEscapesAndAmbiguousLinks verifies
// that role:* guest rootfs promotion and inspection still fail closed on root
// escapes, ambiguous intermediate "..", and empty symlink targets.
func TestChildSpace_PromoteGuestRootRoleRejectsEscapesAndAmbiguousLinks(t *testing.T) {
	// Set up isolated parent and child Spaces for negative role:* promotion checks.
	ctx := t.Context()
	ts := time.Date(2026, 12, 19, 10, 5, 0, 0, time.UTC)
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

	// Exercise forbidden guest-root symlink shapes across InspectUnixFSTree and PromoteVerifiedOutputs.
	cases := []struct {
		name        string
		subDir      string
		linkName    string
		targetParts []string
		targetIsAbs bool
		wantErr     error
	}{
		{
			name:        "abs_root_escape",
			subDir:      "bin",
			linkName:    "escape",
			targetParts: []string{"..", "etc", "passwd"},
			targetIsAbs: true,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "abs_ambiguous_dotdot",
			subDir:      "bin",
			linkName:    "ambig",
			targetParts: []string{"usr", "..", "etc", "passwd"},
			targetIsAbs: true,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "rel_root_escape",
			subDir:      "a",
			linkName:    "escape",
			targetParts: []string{"..", "..", "outside"},
			targetIsAbs: false,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "rel_ambiguous_dotdot",
			subDir:      "a",
			linkName:    "ambig",
			targetParts: []string{"sub", "..", "file"},
			targetIsAbs: false,
			wantErr:     os_build.ErrSymlinkEscape,
		},
		{
			name:        "empty_target",
			subDir:      "a",
			linkName:    "empty",
			targetParts: nil,
			targetIsAbs: false,
			wantErr:     os_build.ErrUnsupportedEntry,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			promoteKey := "os/artifacts/role-" + tc.name
			policy := &os_build.ChildSpacePolicy{
				ChildSpaceID:   "child-space-role-bad-" + tc.name,
				ParentSpaceID:  "parent-space-role-bad-" + tc.name,
				PromoteTargets: map[string]struct{}{promoteKey: {}},
			}
			child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, childTB.Volume.GetPeerID())
			if err != nil {
				t.Fatal(err)
			}
			childRef := writeRawUnixFSSymlinkTree(t, ctx, childTB.Engine, "forge/job/role-"+tc.name, tc.subDir, tc.linkName, tc.targetParts, tc.targetIsAbs, ts)
			if _, err := os_build.InspectUnixFSTree(ctx, childTB.WorldState, "role:base_root", childRef); !errors.Is(err, tc.wantErr) {
				t.Fatalf("InspectUnixFSTree(role:base_root, %s) error = %v, want %v", tc.name, err, tc.wantErr)
			}
			snap := &os_build.RunSnapshot{
				RunID:           "run-role-bad-" + tc.name,
				Phase:           os_build.PhaseSucceeded,
				OutputsVerified: true,
				Tasks: map[string]*os_build.TaskSnapshot{
					"sources-handoff": {
						Name:       "sources-handoff",
						OutputRefs: map[string]*block.BlockRef{"role:base_root": childRef},
					},
				},
			}
			if _, err := child.PromoteVerifiedOutputs(ctx, parentTB.Engine, snap, "role:base_root", promoteKey, ts); !errors.Is(err, tc.wantErr) {
				t.Fatalf("PromoteVerifiedOutputs(role:base_root, %s) error = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}
