package sandbox_mountpolicy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// hostTree is a directory tree with an allowed root and paths around it.
type hostTree struct {
	// allowed is the root the operator allows.
	allowed string
	// secret is a directory beside it.
	secret string
	// sibling shares allowed's name as a prefix.
	sibling string
	// escape is a symlink inside allowed that points at secret.
	escape string
	// staged is a directory the Worker made for the run.
	staged string
}

// newHostTree creates a hostTree in a temporary directory.
func newHostTree(t *testing.T) hostTree {
	// Resolve the base first, because macOS puts temporary files behind a symlink.
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := hostTree{
		allowed: filepath.Join(base, "apps"),
		secret:  filepath.Join(base, "secret"),
		sibling: filepath.Join(base, "apps-private"),
		staged:  filepath.Join(base, "staged"),
	}

	// Create each directory and the symlink that leads out of the allowed root.
	for _, dir := range []string{filepath.Join(tree.allowed, "build"), tree.secret, tree.sibling, tree.staged} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tree.escape = filepath.Join(tree.allowed, "escape")
	if err := os.Symlink(tree.secret, tree.escape); err != nil {
		t.Fatal(err)
	}
	return tree
}

// TestResolveHostBinds checks that a host bind needs an allowed path after its
// symlinks are followed, and that an empty allowlist refuses all of them.
func TestResolveHostBinds(t *testing.T) {
	// Allow one root and one staged directory.
	tree := newHostTree(t)
	paths, err := NewHostPaths(tree.allowed)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, source string
		paths        *HostPaths
		want         string
	}{
		{"allowed root", tree.allowed, paths, tree.allowed},
		{"below allowed root", tree.allowed + "/build", paths, tree.allowed + "/build"},
		{"unclean but inside", tree.allowed + "/build/../build", paths, tree.allowed + "/build"},
		{"staged by the worker", tree.staged, nil, tree.staged},
		{"outside", tree.secret, paths, ""},
		{"dot-dot out", tree.allowed + "/../secret", paths, ""},
		{"symlink out", tree.escape, paths, ""},
		{"name prefix only", tree.sibling, paths, ""},
		{"host root", "/", paths, ""},
		{"relative", "apps", paths, ""},
		{"no allowlist", tree.allowed, nil, ""},
	}

	// Resolve each source as both an explicit bind and an unset kind, which means
	// a host bind too.
	for _, tc := range cases {
		for _, kind := range []forge_sandbox.MountKind{
			forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND,
			forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN,
		} {
			t.Run(tc.name+"/"+kind.String(), func(t *testing.T) {
				mounts, err := Resolve(&forge_sandbox.StartRequest{
					Spec:        &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{{Kind: kind, Source: tc.source, Target: "/app"}}},
					StagedRoots: []string{tree.staged},
				}, tc.paths)
				if tc.want == "" {
					if !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
						t.Fatalf("Resolve(%q) = %+v, %v, want ErrPolicyDenied", tc.source, mounts, err)
					}
					return
				}
				if err != nil || len(mounts) != 1 || mounts[0].HostPath != tc.want {
					t.Fatalf("Resolve(%q) = %+v, %v, want %q", tc.source, mounts, err, tc.want)
				}
			})
		}
	}
}

// TestResolveHidesHostFiles checks that a refusal is the same for a path that
// exists and one that does not, and that only a path missing from an allowed tree
// is reported as missing.
func TestResolveHidesHostFiles(t *testing.T) {
	// Put a dangling symlink and a link loop inside the allowed root.
	tree := newHostTree(t)
	paths, err := NewHostPaths(tree.allowed)
	if err != nil {
		t.Fatal(err)
	}
	for link, dest := range map[string]string{"dangling": tree.secret + "/none", "loop": "loop"} {
		if err := os.Symlink(dest, filepath.Join(tree.allowed, link)); err != nil {
			t.Fatal(err)
		}
	}

	// Compare each path with the only error it may give.
	for _, tc := range []struct {
		name, source string
		paths        *HostPaths
		want         error
	}{
		{"missing, no allowlist", tree.allowed + "/none", nil, forge_sandbox.ErrPolicyDenied},
		{"present, no allowlist", tree.allowed + "/build", nil, forge_sandbox.ErrPolicyDenied},
		{"missing, empty allowlist", tree.allowed + "/none", &HostPaths{}, forge_sandbox.ErrPolicyDenied},
		{"missing outside", tree.secret + "/none", paths, forge_sandbox.ErrPolicyDenied},
		{"present outside", tree.secret, paths, forge_sandbox.ErrPolicyDenied},
		{"missing through dot-dot", tree.allowed + "/../secret/none", paths, forge_sandbox.ErrPolicyDenied},
		{"missing past a link out", tree.escape + "/none", paths, forge_sandbox.ErrPolicyDenied},
		{"present past a link out", tree.escape, paths, forge_sandbox.ErrPolicyDenied},
		{"dangling link out", tree.allowed + "/dangling", paths, forge_sandbox.ErrPolicyDenied},
		{"below a dangling link", tree.allowed + "/dangling/none", paths, forge_sandbox.ErrPolicyDenied},
		{"link loop", tree.allowed + "/loop", paths, forge_sandbox.ErrPolicyDenied},
		{"missing inside", tree.allowed + "/none/deeper", paths, fs.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.paths.Resolve(tc.source, nil); !errors.Is(err, tc.want) {
				t.Fatalf("Resolve(%q) = %q, %v, want %v", tc.source, got, err, tc.want)
			}
		})
	}
}

// TestResolveNew checks that a file yet to be created needs an existing allowed
// directory, and that an existing one is resolved like any other path.
func TestResolveNew(t *testing.T) {
	// Allow one root and link to its build directory inside it.
	tree := newHostTree(t)
	paths, err := NewHostPaths(tree.allowed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("build", filepath.Join(tree.allowed, "link")); err != nil {
		t.Fatal(err)
	}

	// Resolve a new file, an existing one, and paths that lead out.
	for _, tc := range []struct {
		name, source string
		paths        *HostPaths
		staged       []string
		want         string
		wantErr      error
	}{
		{"new", tree.allowed + "/link/gb.sock", paths, nil, tree.allowed + "/build/gb.sock", nil},
		{"new, staged", tree.staged + "/gb.sock", nil, []string{tree.staged}, tree.staged + "/gb.sock", nil},
		{"existing", tree.allowed + "/link", paths, nil, tree.allowed + "/build", nil},
		{"no allowlist", tree.allowed + "/gb.sock", nil, nil, "", forge_sandbox.ErrPolicyDenied},
		{"outside", tree.secret + "/gb.sock", paths, nil, "", forge_sandbox.ErrPolicyDenied},
		{"past a link out", tree.escape + "/gb.sock", paths, nil, "", forge_sandbox.ErrPolicyDenied},
		{"link out", tree.escape, paths, nil, "", forge_sandbox.ErrPolicyDenied},
		{"missing directory", tree.allowed + "/none/gb.sock", paths, nil, "", fs.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.paths.ResolveNew(tc.source, tc.staged); got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("ResolveNew(%q) = %q, %v, want %q, %v", tc.source, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestResolveTargets checks the guest paths a mount may take.
func TestResolveTargets(t *testing.T) {
	// Mount a tmpfs at each list of targets.
	cases := []struct {
		name    string
		targets []string
		denied  bool
	}{
		{"one", []string{"/app"}, false},
		{"nested in order", []string{"/app", "/app/data"}, false},
		{"device name prefix", []string{"/devices"}, false},
		{"root", []string{"/"}, true},
		{"proc", []string{"/proc"}, true},
		{"below sys", []string{"/sys/fs/cgroup"}, true},
		{"below dev", []string{"/dev/shm"}, true},
		{"dot-dot", []string{"/app/../proc"}, true},
		{"trailing slash", []string{"/app/"}, true},
		{"relative", []string{"app"}, true},
		{"duplicate", []string{"/app", "/app"}, true},
		{"hides an earlier mount", []string{"/app/data", "/app"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := &forge_sandbox.SandboxSpec{}
			for _, target := range tc.targets {
				spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: target})
			}
			mounts, err := Resolve(&forge_sandbox.StartRequest{Spec: spec}, nil)
			if tc.denied != errors.Is(err, ErrTargetDenied) || (!tc.denied && len(mounts) != len(tc.targets)) {
				t.Fatalf("Resolve(%v) = %+v, %v, want denied=%v", tc.targets, mounts, err, tc.denied)
			}
		})
	}
}

// TestResolveCache checks that a cache mount uses the Worker's directory without an
// allowlist entry, inside an earlier mount too, and needs that directory.
func TestResolveCache(t *testing.T) {
	// Resolve a cache inside a workdir.
	const target = "/work/node_modules"
	req := &forge_sandbox.StartRequest{
		Spec: &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/work"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: target},
		}},
		CacheDirs: map[string]string{target: "/var/cache/one"},
	}
	mounts, err := Resolve(req, nil)
	if err != nil || len(mounts) != 2 || mounts[1].HostPath != "/var/cache/one" || mounts[1].Kind != forge_sandbox.MountKind_MOUNT_KIND_CACHE {
		t.Fatalf("Resolve = %+v, %v, want the Worker's cache directory", mounts, err)
	}

	// Refuse it when the Worker chose none.
	req.CacheDirs = nil
	if _, err := Resolve(req, nil); err == nil {
		t.Fatal("Resolve accepted a cache mount without its directory")
	}
}

// TestResolveUnixFSAndUnknownKind checks that a UnixFS mount needs its cursor and
// that a kind this build does not know is refused rather than skipped.
func TestResolveUnixFSAndUnknownKind(t *testing.T) {
	// Resolve a UnixFS mount with and without its cursor.
	spec := &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{
		{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/app", Target: "/app", ReadOnly: true},
	}}
	if _, err := Resolve(&forge_sandbox.StartRequest{Spec: spec}, nil); err == nil {
		t.Fatal("Resolve accepted a UnixFS mount without a cursor")
	}
	cursor := unixfs_billy.NewBillyFSCursor(nil, "")
	mounts, err := Resolve(&forge_sandbox.StartRequest{
		Spec:         spec,
		MountCursors: map[string]unixfs.FSCursor{"/app": cursor},
	}, nil)
	if err != nil || len(mounts) != 1 || mounts[0].Cursor != cursor || !mounts[0].ReadOnly {
		t.Fatalf("Resolve = %+v, %v, want the read-only cursor", mounts, err)
	}

	// Mount a Git directory read-only even when its RPCs may change it.
	spec.Mounts[0] = &forge_sandbox.Mount{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/tree", Target: "/app/.git"}
	mounts, err = Resolve(&forge_sandbox.StartRequest{
		Spec:         spec,
		MountCursors: map[string]unixfs.FSCursor{"/app/.git": cursor},
	}, nil)
	if err != nil || len(mounts) != 1 || mounts[0].Cursor != cursor || !mounts[0].ReadOnly {
		t.Fatalf("Resolve(git) = %+v, %v, want the read-only cursor", mounts, err)
	}

	// Refuse a kind from a newer spec.
	spec.Mounts[0].Kind = forge_sandbox.MountKind(99)
	if _, err := Resolve(&forge_sandbox.StartRequest{Spec: spec}, nil); !errors.Is(err, forge_sandbox.ErrCapabilitiesUnmet) {
		t.Fatalf("Resolve(unknown kind) = %v, want ErrCapabilitiesUnmet", err)
	}
}

// TestResolveWorkerMounts checks that the Worker's own mounts follow the spec's
// and meet the same checks.
func TestResolveWorkerMounts(t *testing.T) {
	// Resolve a staged directory after the spec's mount.
	staged := t.TempDir()
	req := &forge_sandbox.StartRequest{
		Spec: &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/work"},
		}},
		WorkerMounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: staged, Target: "/out"},
		},
		StagedRoots: []string{staged},
	}
	mounts, err := Resolve(req, nil)
	if err != nil || len(mounts) != 2 || mounts[0].Target != "/work" || mounts[1].Target != "/out" {
		t.Fatalf("Resolve = %+v, %v, want the staged directory after the spec's mount", mounts, err)
	}

	// Refuse the directory when it is not one the Worker staged.
	req.StagedRoots = nil
	if _, err := Resolve(req, nil); err == nil {
		t.Fatal("Resolve accepted a Worker mount outside its staged directories")
	}
}
