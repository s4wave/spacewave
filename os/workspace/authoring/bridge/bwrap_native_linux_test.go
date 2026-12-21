//go:build linux

package os_workspace_authoring_bridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/osfs"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_kconfig_sandbox "github.com/s4wave/spacewave/os/kconfig/sandbox"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// bwrapTestSpaceID returns SPACEWAVE_OS_BWRAP_SPACE_ID when set for explicit
// live runs, or the synthetic fixtureSpaceID otherwise.
func bwrapTestSpaceID() string {
	if id := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_SPACE_ID")); id != "" {
		return id
	}
	return fixtureSpaceID
}

// findRepoRoot walks upward from the current working directory to locate go.mod.
func findRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := wd
	for {
		if _, serr := os.Stat(filepath.Join(repoRoot, "go.mod")); serr == nil {
			return repoRoot
		}
		parent := filepath.Dir(repoRoot)
		if parent == repoRoot {
			t.Fatalf("could not find go.mod above %s", wd)
		}
		repoRoot = parent
	}
}

// buildKconfigEvalHelper compiles os/cmd/spacewave-kconfig-eval into outDir.
func buildKconfigEvalHelper(t *testing.T, outDir string) string {
	t.Helper()
	repoRoot := findRepoRoot(t)

	// Build static spacewave-kconfig-eval using readonly vendor mode and purego tag.
	binPath := filepath.Join(outDir, "spacewave-kconfig-eval")
	cmd := exec.Command(
		"go", "build", "-mod=readonly", "-tags=purego",
		"-o", binPath, "./os/cmd/spacewave-kconfig-eval",
	)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOMAXPROCS=2", "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build spacewave-kconfig-eval: %v\n%s", err, string(out))
	}
	return binPath
}

// prepareDedicatedToolRoot returns SPACEWAVE_OS_BWRAP_TOOL_ROOT when provided,
// or materializes a minimal dedicated trusted tool root outside $HOME
// containing only curated toolchain binaries, shared libraries, and headers
// (never host /, /home, /root, /opt, or /var).
func prepareDedicatedToolRoot(t *testing.T) string {
	t.Helper()
	// Reuse a prebuilt dedicated tool root when explicitly supplied by caller.
	if configured := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_TOOL_ROOT")); configured != "" {
		return configured
	}

	// Create a dedicated root outside $HOME with merged-usr symlinks and minimal dirs.
	root, err := os.MkdirTemp("", "s4wave-kconfig-toolroot-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	for _, sub := range []string{"usr/bin", "usr/sbin", "usr/lib", "usr/lib64", "usr/include", "etc", "tmp", "dev", "proc"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{
		{"bin", "usr/bin"},
		{"sbin", "usr/bin"},
		{"lib", "usr/lib"},
		{"lib64", "usr/lib64"},
	} {
		if err := os.Symlink(link[1], filepath.Join(root, link[0])); err != nil {
			t.Fatal(err)
		}
	}

	// Copy curated Kconfig/Buildroot/Linux host toolchain executables and their symlink targets.
	tools := []string{
		"make", "gmake", "sh", "bash", "dash", "gcc", "cc", "cpp", "c++", "g++",
		"as", "ld", "ld.bfd", "ar", "nm", "strip", "ranlib", "objcopy", "objdump", "readelf", "rustc",
		"bison", "yacc", "flex", "lex", "m4", "pkg-config", "pkgconf",
		"tar", "xz", "unxz", "gzip", "gunzip", "bzip2", "zstd",
		"sed", "awk", "gawk", "grep", "egrep", "fgrep", "sort", "cut", "tr", "cat",
		"cmp", "diff", "mkdir", "rm", "rmdir", "mv", "cp", "chmod", "chown", "ln",
		"find", "xargs", "uname", "env", "dirname", "basename", "head", "tail",
		"wc", "expr", "true", "false", "test", "[", "printf", "echo", "touch",
		"readlink", "realpath", "install", "which", "pwd", "tee", "mktemp", "date",
		"comm", "uniq", "paste", "sleep", "nproc", "getconf", "bc", "perl", "python3",
		"ldconfig",
	}
	copiedLibs := make(map[string]bool)
	for _, tool := range tools {
		copyToolAndLibs(t, root, tool, copiedLibs)
	}

	// Copy GCC internal helper binaries (cc1, collect2, as, ld) and their ldd libs.
	for _, prog := range []string{"cc1", "collect2", "as", "ld"} {
		if out, err := exec.Command("gcc", "-print-prog-name="+prog).Output(); err == nil {
			progPath := strings.TrimSpace(string(out))
			if strings.HasPrefix(progPath, "/") {
				copyPathAndLibs(t, root, progPath, copiedLibs)
			}
		}
	}

	// Copy GCC internal helper binaries, toolchain libs, C headers, and dynamic loader cache.
	copyOptionalDirIntoRoot(t, root, "/usr/lib/gcc")
	copyOptionalDirIntoRoot(t, root, "/usr/libexec/gcc")
	copyOptionalDirIntoRoot(t, root, "/usr/include")
	copyOptionalDirIntoRoot(t, root, "/usr/share/bison")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/*crt*.o")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libc*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libm*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libgcc*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libpthread*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libdl*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/libresolv*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib64/ld-linux*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib/x86_64-linux-gnu/*crt*.o")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib/x86_64-linux-gnu/libc*")
	copyOptionalGlobIntoRoot(t, root, "/usr/lib/x86_64-linux-gnu/libm*")
	copyOptionalFileIntoRoot(t, root, "/etc/ld.so.cache")
	return root
}

// copyPathAndLibs copies an absolute executable path and its ldd dependencies
// into root.
func copyPathAndLibs(t *testing.T, root, hostPath string, copiedLibs map[string]bool) {
	t.Helper()
	realPath, err := filepath.EvalSymlinks(hostPath)
	if err != nil {
		return
	}
	copySingleFileIntoRoot(t, root, hostPath)
	copySingleFileIntoRoot(t, root, realPath)
	out, err := exec.Command("ldd", realPath).CombinedOutput()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		for field := range strings.FieldsSeq(line) {
			if !strings.HasPrefix(field, "/") {
				continue
			}
			libReal, rerr := filepath.EvalSymlinks(field)
			if rerr != nil {
				continue
			}
			if !copiedLibs[field] {
				copiedLibs[field] = true
				copySingleFileIntoRoot(t, root, field)
			}
			if !copiedLibs[libReal] {
				copiedLibs[libReal] = true
				copySingleFileIntoRoot(t, root, libReal)
			}
		}
	}
}

// lookSystemPath locates tool strictly within sanitized standard system bin
// directories so user-local shims (such as ~/.cargo/bin) never enter ToolRoot.
func lookSystemPath(tool string) (string, error) {
	// Probe standard system directories in Buildroot's sanitized PATH order.
	for _, dir := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		candidate := filepath.Join(dir, tool)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", os.ErrNotExist
}

// copyToolAndLibs copies tool (and any symlink chain target) plus its ldd
// shared library dependencies into root.
func copyToolAndLibs(t *testing.T, root, tool string, copiedLibs map[string]bool) {
	t.Helper()
	// Locate tool in sanitized system PATH; skip optional tools that are not installed.
	found, err := lookSystemPath(tool)
	if err != nil {
		return
	}
	realPath, err := filepath.EvalSymlinks(found)
	if err != nil {
		return
	}
	copySingleFileIntoRoot(t, root, realPath)
	// Preserve a usr/bin/<tool> entrypoint pointing to realPath so GCC/binutils
	// resolve their sibling libexec/lib search directories cleanly.
	destBin := filepath.Join(root, "usr", "bin", tool)
	if _, err := os.Lstat(destBin); err != nil {
		relTarget := "/" + strings.TrimPrefix(filepath.Clean(realPath), "/")
		if err := os.Symlink(relTarget, destBin); err != nil {
			t.Fatalf("symlink tool %s -> %s in toolroot: %v", tool, relTarget, err)
		}
	}

	// Inspect dynamic libraries via ldd and copy each resolved shared object.
	out, err := exec.Command("ldd", realPath).CombinedOutput()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		for field := range strings.FieldsSeq(line) {
			if !strings.HasPrefix(field, "/") {
				continue
			}
			libReal, rerr := filepath.EvalSymlinks(field)
			if rerr != nil {
				continue
			}
			if !copiedLibs[field] {
				copiedLibs[field] = true
				copySingleFileIntoRoot(t, root, field)
			}
			if !copiedLibs[libReal] {
				copiedLibs[libReal] = true
				copySingleFileIntoRoot(t, root, libReal)
			}
		}
	}
}

// copySingleFileIntoRoot copies hostPath into the matching path under root.
func copySingleFileIntoRoot(t *testing.T, root, hostPath string) {
	t.Helper()
	// Map /lib* and /bin* paths under merged usr/ inside the dedicated root.
	rel := strings.TrimPrefix(filepath.Clean(hostPath), "/")
	switch {
	case strings.HasPrefix(rel, "bin/"):
		rel = "usr/" + rel
	case strings.HasPrefix(rel, "sbin/"):
		rel = "usr/bin/" + strings.TrimPrefix(rel, "sbin/")
	case strings.HasPrefix(rel, "lib/"):
		rel = "usr/" + rel
	case strings.HasPrefix(rel, "lib64/"):
		rel = "usr/" + rel
	}
	dst := filepath.Join(root, rel)
	if _, err := os.Lstat(dst); err == nil {
		return
	}
	realSrc, err := filepath.EvalSymlinks(hostPath)
	if err != nil {
		return
	}
	info, err := os.Stat(realSrc)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if err := copyFileBytes(realSrc, dst); err != nil {
		t.Fatalf("copy %s -> %s: %v", realSrc, dst, err)
	}
}

// copyOptionalFileIntoRoot copies hostPath into root when present.
func copyOptionalFileIntoRoot(t *testing.T, root, hostPath string) {
	t.Helper()
	if _, err := os.Stat(hostPath); err != nil {
		return
	}
	copySingleFileIntoRoot(t, root, hostPath)
}

// copyOptionalGlobIntoRoot copies all files matching pattern into root.
func copyOptionalGlobIntoRoot(t *testing.T, root, pattern string) {
	t.Helper()
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return
	}
	for _, m := range matches {
		copySingleFileIntoRoot(t, root, m)
	}
}

// copyOptionalDirIntoRoot copies a host toolchain directory into root using
// cp -aT when present on the host so existing destination directories never nest.
func copyOptionalDirIntoRoot(t *testing.T, root, hostDir string) {
	t.Helper()
	if info, err := os.Stat(hostDir); err != nil || !info.IsDir() {
		return
	}
	dst := filepath.Join(root, strings.TrimPrefix(filepath.Clean(hostDir), "/"))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-aT", hostDir, dst).CombinedOutput(); err != nil {
		t.Fatalf("cp -aT %s %s: %v\n%s", hostDir, dst, err, string(out))
	}
}

// copyFileBytes copies a regular file's bytes and permission bits to dst.
func copyFileBytes(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// copyTreeReadOnly copies regular files from srcDir into dstDir without
// touching srcDir.
func copyTreeReadOnly(t *testing.T, srcDir, dstDir string) {
	t.Helper()
	err := filepath.WalkDir(srcDir, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, curr)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFileBytes(curr, target)
	})
	if err != nil {
		t.Fatalf("copy %s -> %s: %v", srcDir, dstDir, err)
	}
}

// seedUnixFSSourceWithFilter ingests dir read-only into tb.WorldState at objKey
// using filterCb (preserving all matching files and symlinks verbatim) and
// returns its canonical pinned root BlockRef string.
func seedUnixFSSourceWithFilter(
	t *testing.T,
	ctx context.Context,
	tb *testbed.Testbed,
	objKey string,
	dir string,
	filterCb unixfs_sync.FilterCb,
) string {
	t.Helper()
	// Initialize the UnixFS World object and batch-sync dir read-only into it.
	sender := tb.Volume.GetPeerID()
	initOp := unixfs_world.NewFsInitOp(objKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now())
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, initOp, sender); err != nil {
		t.Fatalf("init unixfs %s: %v", objKey, err)
	}
	srcCursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		t.Fatalf("open source dir handle %s: %v", dir, err)
	}
	defer srcHandle.Release()
	batchWriter := unixfs_world.NewBatchFSWriter(tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, sender)
	if err := unixfs_sync.SyncToUnixfsBatch(ctx, batchWriter, srcHandle, filterCb); err != nil {
		t.Fatalf("sync unixfs %s: %v", objKey, err)
	}

	// Read back the committed root BlockRef to use as the immutable pin.
	obj, exists, err := tb.WorldState.GetObject(ctx, objKey)
	if err != nil || !exists || obj == nil {
		world.ReleaseObjectState(obj)
		t.Fatalf("lookup seeded unixfs %s: exists=%v err=%v", objKey, exists, err)
	}
	defer world.ReleaseObjectState(obj)
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("get root ref %s: %v", objKey, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// assertUnixFSContainsSymlink confirms that the seeded Space World UnixFS
// object at objKey preserves relPath verbatim as a symlink pointing to wantTarget.
func assertUnixFSContainsSymlink(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	objKey string,
	relPath string,
	wantTarget string,
) {
	t.Helper()
	// Open the Space World UnixFS object read-only and readlink relPath without following it.
	cursor := unixfs_world.NewFSCursorWithContext(ctx, nil, ws, objKey, unixfs_world.FSType_FSType_FS_NODE, nil, false)
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		cursor.Release()
		t.Fatalf("open unixfs %s: %v", objKey, err)
	}
	defer handle.Release()
	ch, _, err := handle.LookupPath(ctx, relPath)
	if ch != nil {
		defer ch.Release()
	}
	if err != nil {
		t.Fatalf("expected unmodified symlink %s in %s: %v", relPath, objKey, err)
	}
	parts, isAbs, err := ch.Readlink(ctx, "")
	if err != nil {
		t.Fatalf("readlink %s in %s: %v", relPath, objKey, err)
	}
	got := unixfs.JoinPath(parts, isAbs)
	if got != wantTarget {
		t.Fatalf("symlink %s target = %q, want %q", relPath, got, wantTarget)
	}
}

// runGitReadOnly runs a read-only git inspection command in dir.
func runGitReadOnly(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// TestBwrapDedicatedToolRootIsolationAndSentinelLinux proves that the dedicated
// trusted tool root runs make --version cleanly inside Linux Bubblewrap,
// prevents source make scripts from reading private host sentinel files or
// seeing /home, refuses host / or home tool roots and escaping source symlinks,
// and denies unapproved Spaces under DevicePolicy.
func TestBwrapDedicatedToolRootIsolationAndSentinelLinux(t *testing.T) {
	// Skip when bwrap is unavailable on the host.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}

	// Build a dedicated trusted tool root and configure DevicePolicy for spaceID only.
	spaceID := bwrapTestSpaceID()
	toolRoot := prepareDedicatedToolRoot(t)
	policyGate := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: spaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime("", policyGate)

	// 1. Verify SmokeCheck confirms make --version succeeds in the dedicated tool root.
	eng := os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
		Runtime:  bwrapRT,
		Consent:  policyGate,
		SpaceID:  spaceID,
		ToolRoot: toolRoot,
	})
	ctx := t.Context()
	if err := eng.SmokeCheck(ctx); err != nil {
		t.Fatalf("SmokeCheck(make --version) failed in dedicated toolRoot: %v", err)
	}

	// 2. Plant private host sentinel files (under /tmp and under $HOME) outside toolRoot.
	const sentinelSecret = "S4WAVE_PRIVATE_HOST_SENTINEL_DO_NOT_EXFILTRATE_9911"
	tmpSentinelDir, err := os.MkdirTemp("", "s4wave-sentinel-host-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpSentinelDir) })
	tmpSentinel := filepath.Join(tmpSentinelDir, "secret.txt")
	if err := os.WriteFile(tmpSentinel, []byte(sentinelSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	homeSentinel := ""
	if homeDir, herr := os.UserHomeDir(); herr == nil && homeDir != "" {
		candidate := filepath.Join(homeDir, fmt.Sprintf(".s4wave-bwrap-sentinel-%d", time.Now().UnixNano()))
		if werr := os.WriteFile(candidate, []byte(sentinelSecret+"\n"), 0o600); werr == nil {
			homeSentinel = candidate
			t.Cleanup(func() { _ = os.Remove(candidate) })
		}
	}

	// Run a hostile source Makefile inside Bubblewrap rooted at toolRoot and verify
	// make --version works while neither sentinel nor /home is readable.
	probeSrc := t.TempDir()
	makefileBody := fmt.Sprintf(
		"all:\n\t@make --version | head -n 1\n\t@if [ -e %q ]; then echo LEAK_TMP; cat %q; exit 1; fi\n\t@if [ -d /home ]; then echo LEAK_HOME_DIR; exit 1; fi\n",
		tmpSentinel, tmpSentinel,
	)
	if homeSentinel != "" {
		makefileBody += fmt.Sprintf("\t@if [ -e %q ]; then echo LEAK_HOME_SENTINEL; cat %q; exit 1; fi\n", homeSentinel, homeSentinel)
	}
	makefileBody += "\t@echo SENTINEL_ISOLATION_OK\n"
	if err := os.WriteFile(filepath.Join(probeSrc, "Makefile"), []byte(makefileBody), 0o644); err != nil {
		t.Fatal(err)
	}
	probeSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: toolRoot},
			},
		},
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: probeSrc, Target: "/tmp/kconfig/src", ReadOnly: true},
		},
		Workdir:            "/tmp/kconfig/src",
		MilliCpu:           1000,
		MemoryBytes:        512 << 20,
		StopTimeoutSeconds: 10,
		Env: map[string]string{
			"PATH":   "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME":   "/tmp",
			"TMPDIR": "/tmp",
			"LC_ALL": "C",
		},
		Entrypoint: []string{"make"},
		Args:       []string{"-C", "/tmp/kconfig/src", "all"},
		Backend: &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{DieWithParent: true},
		},
	}
	startRes, err := bwrapRT.Start(ctx, &forge_sandbox.StartRequest{
		SpaceID:   spaceID,
		RuntimeID: "sentinel-isolation-probe",
		Spec:      probeSpec,
	})
	if err != nil {
		t.Fatalf("start sentinel probe: %v", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = bwrapRT.Stop(stopCtx, "sentinel-isolation-probe")
	}()
	exitCode, output, waitErr := startRes.Wait(ctx)
	if waitErr != nil || exitCode != 0 {
		t.Fatalf("sentinel probe failed (exit=%d err=%v): %s", exitCode, waitErr, output)
	}
	if strings.Contains(output, sentinelSecret) || !strings.Contains(output, "GNU Make") || !strings.Contains(output, "SENTINEL_ISOLATION_OK") {
		t.Fatalf("unexpected sentinel probe output: %s", output)
	}

	// 3. Verify host / and $HOME tool roots, escaping source symlinks, and denied grants all fail closed.
	badRootEng := os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
		Runtime:  bwrapRT,
		Consent:  policyGate,
		SpaceID:  spaceID,
		ToolRoot: "/",
	})
	if err := badRootEng.SmokeCheck(ctx); !errors.Is(err, os_kconfig_sandbox.ErrToolRootInvalid) {
		t.Fatalf("ToolRoot=/ expected ErrToolRootInvalid, got %v", err)
	}
	deniedEng := os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
		Runtime:  bwrapRT,
		Consent:  policyGate,
		SpaceID:  "fixture-space-denied-999",
		ToolRoot: toolRoot,
	})
	if err := deniedEng.SmokeCheck(ctx); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("denied Space SmokeCheck expected ErrPolicyDenied, got %v", err)
	}

	escapeSrc := t.TempDir()
	if err := os.Symlink(tmpSentinel, filepath.Join(escapeSrc, "stolen")); err != nil {
		t.Fatal(err)
	}
	helperBin := filepath.Join(t.TempDir(), "dummy-helper")
	if err := os.WriteFile(helperBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	escapeEng := os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
		Runtime:      bwrapRT,
		Consent:      policyGate,
		SpaceID:      spaceID,
		ToolRoot:     toolRoot,
		HelperBinary: helperBin,
	})
	if _, err := escapeEng.Catalog(ctx, &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: escapeSrc,
		ScratchDir: filepath.Join(t.TempDir(), "scratch"),
	}); !errors.Is(err, os_kconfig_sandbox.ErrSourceSymlinkEscape) {
		t.Fatalf("escaping source symlink expected ErrSourceSymlinkEscape, got %v", err)
	}
}

// TestBwrapSpaceBridgeNativeKconfigLinux proves the full end-to-end client
// flow over SpaceResource.GetMux() -> verified pinned Space World UnixFS
// object -> real Linux Forge Bubblewrap sandbox rooted at a dedicated trusted
// ToolRoot -> spacewave-kconfig-eval -> real Buildroot conf + kconfig_inspect
// -> SaveDraft (SaveWorkspaceOp) -> reopen auto-hydrate, plus negative stale
// and denied paths.
func TestBwrapSpaceBridgeNativeKconfigLinux(t *testing.T) {
	// Skip unless pointing at a real read-only SkiffOS checkout with bwrap installed.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_SKIFFOS_DIR"))
	if skiffDir == "" {
		t.Skip("SPACEWAVE_OS_BWRAP_SKIFFOS_DIR is unset")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}

	// Build spacewave-kconfig-eval helper, dedicated toolroot, and compact Buildroot Kconfig tree.
	spaceID := bwrapTestSpaceID()
	toolRoot := prepareDedicatedToolRoot(t)
	helperDir := t.TempDir()
	helperBin := buildKconfigEvalHelper(t, helperDir)
	treeDir := t.TempDir()
	copyTreeReadOnly(t, filepath.Join(skiffDir, "buildroot", "support", "kconfig"), filepath.Join(treeDir, "buildroot", "support", "kconfig"))
	copyTreeReadOnly(t, filepath.Join(skiffDir, "configs-base", "pre", "buildroot"), filepath.Join(treeDir, "configs-base", "pre", "buildroot"))
	for _, layer := range []string{"intel/x64", "virt/qemu", "util/rootlogin"} {
		copyTreeReadOnly(t, filepath.Join(skiffDir, "configs", layer), filepath.Join(treeDir, "configs", layer))
	}
	configIn := strings.Join([]string{
		`mainmenu "SkiffOS Bridge Native Kconfig Test"`,
		`config BR2_x86_64`,
		`    bool "x86_64 target"`,
		`    default y`,
		`config BR2_PACKAGE_RNG_TOOLS`,
		`    bool "rng-tools"`,
		`config BR2_PACKAGE_JQ`,
		`    bool "jq JSON processor"`,
		`    help`,
		`      Lightweight command-line JSON processor.`,
		`config BR2_TARGET_GENERIC_ROOT_PASSWD`,
		`    string "Root password"`,
		`    default ""`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(treeDir, "buildroot", "Config.in"), []byte(configIn), 0o644); err != nil {
		t.Fatal(err)
	}

	// Start an in-memory Space World and ingest the pinned tree as a UnixFS object.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	unixfsPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-bwrap", treeDir)

	// Register the real Forge Bubblewrap bridge using the dedicated trusted ToolRoot.
	policyGate := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: spaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRuntime := sandbox_bwrap.NewRuntime("", policyGate)
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:      bwrapRuntime,
		Consent:      policyGate,
		ToolRoot:     toolRoot,
		HelperBinary: helperBin,
		StagingRoot:  filepath.Join(t.TempDir(), "stage"),
		ScratchRoot:  filepath.Join(t.TempDir(), "scratch"),
	}))
	t.Cleanup(unregister)

	// Dial WorkspaceAuthoringService over SpaceResource.GetMux().
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  spaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)

	// 1. Import from pinned Space World UnixFS object (host path rejected).
	const wsKey = "os/workspace/bwrap-qemu"
	if _, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
	}); err == nil || !strings.Contains(err.Error(), ErrHostPathDenied.Error()) {
		t.Fatalf("expected ErrHostPathDenied for host path, got %v", err)
	}
	imp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-bwrap@" + unixfsPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject(unixfs): %v", err)
	}

	// 2. Run native Buildroot catalog + resolve inside REAL Forge bwrap with dedicated toolroot.
	cat, err := client.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil || len(cat.GetCatalog().GetSymbols()) == 0 {
		t.Fatalf("bwrap GetCatalog(buildroot): err=%v symbols=%d", err, len(cat.GetCatalog().GetSymbols()))
	}
	res, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("bwrap ResolveDraft(rev 2): %v", err)
	}
	brRes := res.GetSolveState().GetResolved().GetBuildroot()
	if brRes == nil || !brRes.GetRoundtripVerified() || !res.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("expected verified bwrap Buildroot resolution, got %+v", res.GetSolveState())
	}
	if !strings.Contains(brRes.GetMinimalFragment(), "BR2_PACKAGE_JQ=y") {
		t.Fatalf("expected BR2_PACKAGE_JQ=y in minimal fragment, got %q", brRes.GetMinimalFragment())
	}
	t.Logf("bwrap Space bridge Buildroot digest=%s minimal=%q symbols=%d",
		brRes.GetEffectiveConfigDigest(), strings.TrimSpace(brRes.GetMinimalFragment()), len(cat.GetCatalog().GetSymbols()))

	// 3. Stale draftRevision returns SolveStale without running bwrap.
	staleRes, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace(),
		Domains:       []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT},
	})
	if err != nil || staleRes.GetSolveState().GetStale() == nil {
		t.Fatalf("expected SolveStale for stale rev 1, got err=%v state=%+v", err, staleRes.GetSolveState())
	}

	// 4. Save verified draft and verify reopen auto-hydration on a fresh SpaceResource.
	saveResp, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft: saved=%v err=%v", saveResp.GetSaved(), err)
	}
	reopenedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	reopenedClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(reopenedRes.GetMux()))),
	)
	reopenResolve, err := reopenedClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         3,
		BaseCommittedRevision: 1,
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT},
	})
	if err != nil || reopenResolve.GetSolveState().GetResolved().GetBuildroot().GetEffectiveConfigDigest() != brRes.GetEffectiveConfigDigest() {
		t.Fatalf("reopen bwrap digest mismatch: err=%v got=%q want=%q",
			err, reopenResolve.GetSolveState().GetResolved().GetBuildroot().GetEffectiveConfigDigest(), brRes.GetEffectiveConfigDigest())
	}

	// 5. Denied paths: unapproved Space fails DevicePolicy, read-only mount fails SaveDraft.
	deniedBody := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  "fixture-space-unapproved-999",
	}
	deniedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, deniedBody, sender.String())
	deniedClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(deniedRes.GetMux()))),
	)
	if _, err := deniedClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	}); err == nil || !strings.Contains(err.Error(), forge_sandbox.ErrPolicyDenied.Error()) {
		t.Fatalf("expected ErrPolicyDenied on unapproved Space, got %v", err)
	}
	roRes := resource_space.NewSpaceResource(tb.Logger, tb.Bus, body)
	roClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(roRes.GetMux()))),
	)
	if _, err := roClient.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 1,
	}); err == nil || !strings.Contains(err.Error(), ErrWriteDenied.Error()) {
		t.Fatalf("expected ErrWriteDenied on read-only Space mount, got %v", err)
	}
}

// TestBwrapHelperPackagingAndIsolatedInvocationLinux verifies that
// os/cmd/spacewave-kconfig-eval/package-helper.sh builds a static helper into
// a unique non-colliding directory, prepares a dedicated trusted tool root,
// and that run-isolated.sh runs make --version cleanly while refusing host /.
func TestBwrapHelperPackagingAndIsolatedInvocationLinux(t *testing.T) {
	// Skip when bwrap is unavailable on the host.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}

	// Run package-helper.sh to build static spacewave-kconfig-eval and prepare a dedicated tool root.
	repoRoot := findRepoRoot(t)
	pkgScript := filepath.Join(repoRoot, "os", "cmd", "spacewave-kconfig-eval", "package-helper.sh")
	runScript := filepath.Join(repoRoot, "os", "cmd", "spacewave-kconfig-eval", "run-isolated.sh")
	toolRoot, err := os.MkdirTemp("", "s4wave-pkg-toolroot-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(toolRoot) })

	pkgCmd := exec.Command(pkgScript, "--unique-dir", "--prepare-toolroot", toolRoot, "--print-env")
	pkgCmd.Dir = repoRoot
	pkgCmd.Env = append(os.Environ(), "GOMAXPROCS=2", "GOWORK=off")
	pkgOut, err := pkgCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("package-helper.sh failed: %v\n%s", err, string(pkgOut))
	}

	// Parse SPACEWAVE_KCONFIG_HELPER_BIN from --print-env output and clean up its unique dir.
	helperBin := ""
	for line := range strings.SplitSeq(strings.TrimSpace(string(pkgOut)), "\n") {
		if val, ok := strings.CutPrefix(line, "SPACEWAVE_KCONFIG_HELPER_BIN="); ok {
			helperBin = strings.Trim(strings.TrimSpace(val), `"'`)
		}
	}
	if helperBin == "" {
		t.Fatalf("package-helper.sh did not emit SPACEWAVE_KCONFIG_HELPER_BIN:\n%s", string(pkgOut))
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(helperBin)) })
	if info, serr := os.Lstat(helperBin); serr != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected regular packaged helper binary at %q, err=%v", helperBin, serr)
	}
	if _, serr := os.Stat(helperBin + ".sha256"); serr != nil {
		t.Fatalf("expected sha256 manifest beside %q: %v", helperBin, serr)
	}

	// Verify run-isolated.sh --smoke runs GNU Make in the prepared toolroot and refuses /.
	smokeOut, err := exec.Command(runScript, "--smoke", "--toolroot", toolRoot).CombinedOutput()
	if err != nil || !strings.Contains(string(smokeOut), "GNU Make") {
		t.Fatalf("run-isolated.sh --smoke failed: err=%v out=%s", err, string(smokeOut))
	}
	if badOut, badErr := exec.Command(runScript, "--smoke", "--toolroot", "/").CombinedOutput(); badErr == nil {
		t.Fatalf("run-isolated.sh --smoke --toolroot / unexpectedly succeeded: %s", string(badOut))
	}

	// Refuse an unconfined host tree before launching even a smoke check.
	host := t.TempDir()
	if err := os.Mkdir(filepath.Join(host, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside", filepath.Join(host, "bin", "tool")); err != nil {
		t.Fatal(err)
	}
	for root, reason := range map[string]string{"/": "forbidden host directory", host: "escaping symlink"} {
		cmd := exec.Command(runScript, "--smoke", "--toolroot", toolRoot, "--buildroot-host", root)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), reason) {
			t.Fatalf("expected %q for %q: %v, %s", reason, root, err, out)
		}
	}
}

// TestBwrapFullSkiffOSAcceptance1Linux proves the full end-to-end real bridge
// path over SpaceResource.GetMux() -> WorldSourceResolver production source
// projection -> real Linux Forge Bubblewrap rooted at a dedicated trusted
// ToolRoot -> spacewave-kconfig-eval against an UNMODIFIED SkiffOS checkout
// (carrying all upstream Buildroot skeleton and root_overlay absolute symlinks
// and exact Linux 7.3.9 pin, with zero patching or test sanitization) and the
// exact read-only linux-7.3.9.tar.xz archive.
func TestBwrapFullSkiffOSAcceptance1Linux(t *testing.T) {
	// Opt-in test targeting the real read-only SkiffOS checkout and exact 7.3.9 archive.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_SKIFFOS_DIR"))
	if skiffDir == "" || os.Getenv("SPACEWAVE_OS_BWRAP_FULL_SKIFFOS") != "1" {
		t.Skip("set SPACEWAVE_OS_BWRAP_SKIFFOS_DIR and SPACEWAVE_OS_BWRAP_FULL_SKIFFOS=1 to run")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}

	// Require the exact read-only linux-7.3.9.tar.xz archive without substituting another version.
	linuxTarballDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_LINUX_TARBALL_DIR"))
	if linuxTarballDir == "" {
		linuxTarballDir = filepath.Join(skiffDir, "buildroot", "dl", "linux")
	}
	if _, err := os.Stat(filepath.Join(linuxTarballDir, "linux-7.3.9.tar.xz")); err != nil {
		t.Fatalf("exact linux-7.3.9.tar.xz is required in %s (never substitute another kernel version): %v", linuxTarballDir, err)
	}

	// Snapshot read-only SkiffOS git state before running anything.
	beforeHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	beforeSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	beforeStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")

	// Build spacewave-kconfig-eval, dedicated toolroot, and verify make --version smoke.
	spaceID := bwrapTestSpaceID()
	toolRoot := prepareDedicatedToolRoot(t)
	helperBin := buildKconfigEvalHelper(t, t.TempDir())
	policyGate := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: spaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime("", policyGate)
	ctx := t.Context()
	smokeEng := os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
		Runtime:      bwrapRT,
		Consent:      policyGate,
		SpaceID:      spaceID,
		BackendID:    forge_sandbox.BackendBwrap,
		ToolRoot:     toolRoot,
		HelperBinary: helperBin,
		Timeout:      5 * time.Minute,
	})
	if err := smokeEng.SmokeCheck(ctx); err != nil {
		t.Fatalf("dedicated toolRoot SmokeCheck(make --version): %v", err)
	}

	// Seed the UNMODIFIED SkiffOS source tree (skipping only VCS/build caches, keeping
	// all 46 upstream skeleton/root_overlay symlinks and exact 7.3.9 pin verbatim) and
	// exact linux-7.3.9.tar.xz read-only into this Space's World.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSourceWithFilter(
		t, ctx, tb, "os/sources/skiffos-unmodified", skiffDir,
		func(_ context.Context, relPath string, nodeType unixfs.FSCursorNodeType) (bool, error) {
			if nodeType.GetIsDirectory() {
				switch relPath {
				case ".git", "workspaces", "buildroot/.git", "buildroot/dl", "buildroot/output":
					return false, nil
				}
			}
			return true, nil
		},
	)
	assertUnixFSContainsSymlink(
		t, ctx, tb.WorldState, "os/sources/skiffos-unmodified",
		"buildroot/package/skeleton-init-openrc/skeleton/etc/runlevels/default/sysv-rcs",
		"/etc/init.d/sysv-rcs",
	)
	assertUnixFSContainsSymlink(
		t, ctx, tb.WorldState, "os/sources/skiffos-unmodified",
		"configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service",
		"/dev/null",
	)
	linuxTarballPin := seedUnixFSSourceWithFilter(
		t, ctx, tb, "os/sources/linux-dl-7.3.9", linuxTarballDir,
		func(_ context.Context, relPath string, _ unixfs.FSCursorNodeType) (bool, error) {
			return relPath == "linux-7.3.9.tar.xz", nil
		},
	)

	// Register the real Space-scoped Forge Bubblewrap bridge on SpaceResource.GetMux().
	scratchRoot := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_SCRATCH_DIR"))
	if scratchRoot == "" {
		scratchRoot = filepath.Join(t.TempDir(), "scratch")
	}
	stageRoot := filepath.Join(t.TempDir(), "stage")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:         bwrapRT,
		Consent:         policyGate,
		ToolRoot:        toolRoot,
		HelperBinary:    helperBin,
		StagingRoot:     stageRoot,
		ScratchRoot:     scratchRoot,
		LinuxTarballRef: "os/sources/linux-dl-7.3.9@" + linuxTarballPin,
		Now:             func() time.Time { return time.Unix(1_800_000_000, 0) },
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  spaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	rawClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)
	client := os_workspace.NewCatalogStreamingClient(rawClient)

	// Import unmodified SkiffOS via real bridge production source projection, load both
	// native catalogs losslessly via StreamCatalog, confirm unary Linux GetCatalog fails
	// explicitly with ErrCatalogTooLarge, solve BR2_PACKAGE_JQ=y + CONFIG_WIREGUARD=m on
	// exact Linux 7.3.9, save via SaveWorkspaceOp, and verify reopen auto-hydration.
	const wsKey = "os/workspace/bwrap-full-qemu-739"
	imp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         "os/sources/skiffos-unmodified@" + skiffPin,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "bwrap-scratch",
	})
	if err != nil {
		t.Fatalf("real bridge ImportProject(unmodified skiffos): %v", err)
	}
	brCat, err := client.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("bwrap Buildroot StreamCatalog: %v", err)
	}
	if _, uerr := rawClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); uerr == nil || !strings.Contains(uerr.Error(), ErrCatalogTooLarge.Error()) {
		t.Fatalf("expected explicit ErrCatalogTooLarge on unary Linux 7.3.9 GetCatalog, got %v", uerr)
	}
	lxCat, err := client.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		t.Fatalf("bwrap Linux 7.3.9 StreamCatalog: %v", err)
	}
	if lxCat.GetCatalog().SizeVT() <= os_workspace.MaxUnaryCatalogBytes {
		t.Fatalf("expected uncompacted Linux 7.3.9 catalog >%d bytes, got %d", os_workspace.MaxUnaryCatalogBytes, lxCat.GetCatalog().SizeVT())
	}
	if lxCat.GetCatalog().GetCatalogDigest() == "" {
		t.Fatalf("expected non-empty Linux 7.3.9 catalog_digest")
	}

	// Prove lossless reconstruction preserved help, menu paths, source refs, and prerequisites.
	var (
		symWithHelp       int
		symWithMenuPath   int
		symWithSourceFile int
		symWithPrereqs    int
		menuWithMenuPath  int
		menuWithSource    int
		sawWireguardHelp  bool
	)
	for _, node := range lxCat.GetCatalog().GetMenus() {
		if len(node.GetMenuPath()) > 0 {
			menuWithMenuPath++
		}
		if node.GetSourceFile() != "" && node.GetSourceLine() > 0 {
			menuWithSource++
		}
	}
	for _, sym := range lxCat.GetCatalog().GetSymbols() {
		if sym.GetHelp() != "" {
			symWithHelp++
		}
		if len(sym.GetMenuPath()) > 0 {
			symWithMenuPath++
		}
		if sym.GetSourceFile() != "" && sym.GetSourceLine() > 0 {
			symWithSourceFile++
		}
		if len(sym.GetPrerequisites()) > 0 {
			symWithPrereqs++
		}
		if sym.GetName() == "CONFIG_WIREGUARD" && sym.GetHelp() != "" && len(sym.GetMenuPath()) > 0 && sym.GetSourceFile() != "" {
			sawWireguardHelp = true
		}
	}
	if symWithHelp < 10000 || symWithMenuPath < 10000 || symWithSourceFile < 15000 || symWithPrereqs < 5000 || menuWithMenuPath < 1000 || menuWithSource < 1000 || !sawWireguardHelp {
		t.Fatalf("streamed Linux 7.3.9 catalog lost fields: bytes=%d help=%d symMenuPath=%d symSrc=%d prereqs=%d menuPath=%d menuSrc=%d wireguard=%v",
			lxCat.GetCatalog().SizeVT(), symWithHelp, symWithMenuPath, symWithSourceFile, symWithPrereqs, menuWithMenuPath, menuWithSource, sawWireguardHelp)
	}
	t.Logf("bwrap lossless Linux 7.3.9 StreamCatalog: bytes=%d catalog_digest=%s symbols=%d menus=%d help=%d symMenuPath=%d symSrc=%d prereqs=%d menuPath=%d menuSrc=%d",
		lxCat.GetCatalog().SizeVT(), lxCat.GetCatalog().GetCatalogDigest(),
		len(lxCat.GetCatalog().GetSymbols()), len(lxCat.GetCatalog().GetMenus()),
		symWithHelp, symWithMenuPath, symWithSourceFile, symWithPrereqs, menuWithMenuPath, menuWithSource)
	res, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("bwrap ResolveDraft(7.3.9): %v", err)
	}
	resolved := res.GetSolveState().GetResolved()
	if resolved == nil || !resolved.GetCanSave() || !resolved.GetBuildroot().GetRoundtripVerified() || !resolved.GetLinux().GetRoundtripVerified() {
		t.Fatalf("expected verified bwrap full SkiffOS 7.3.9 solve, got %+v", res.GetSolveState())
	}

	// Assert Buildroot retained exact Linux kernel version pin 7.3.9 (never 7.3.6).
	kernelVersion := ""
	for _, sym := range brCat.GetCatalog().GetSymbols() {
		if sym.GetName() == "BR2_LINUX_KERNEL_CUSTOM_VERSION_VALUE" {
			kernelVersion = strings.Trim(sym.GetEffectiveValue(), `"`)
			break
		}
	}
	if kernelVersion != "7.3.9" {
		t.Fatalf("expected exact Buildroot kernel version pin 7.3.9, got %q", kernelVersion)
	}
	if !strings.Contains(resolved.GetBuildroot().GetMinimalFragment(), "BR2_PACKAGE_JQ=y") {
		t.Fatalf("expected BR2_PACKAGE_JQ=y in Buildroot minimal fragment, got %q", resolved.GetBuildroot().GetMinimalFragment())
	}
	if !strings.Contains(resolved.GetLinux().GetMinimalFragment(), "CONFIG_WIREGUARD=m") {
		t.Fatalf("expected CONFIG_WIREGUARD=m in Linux 7.3.9 minimal fragment, got %q", resolved.GetLinux().GetMinimalFragment())
	}
	t.Logf("bwrap full unmodified SkiffOS (exact linux=%s): buildroot_symbols=%d buildroot_digest=%s linux_symbols=%d linux_digest=%s",
		kernelVersion,
		len(brCat.GetCatalog().GetSymbols()), resolved.GetBuildroot().GetEffectiveConfigDigest(),
		len(lxCat.GetCatalog().GetSymbols()), resolved.GetLinux().GetEffectiveConfigDigest())

	// Save verified draft and confirm fresh SpaceResource reopen reproduces identical digests.
	saveResp, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft(full skiffos 7.3.9): saved=%v err=%v", saveResp.GetSaved(), err)
	}
	reopenedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	reopenedClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(reopenedRes.GetMux()))),
	)
	reopenResolve, err := reopenedClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
	})
	if err != nil {
		t.Fatalf("reopened ResolveDraft(7.3.9): %v", err)
	}
	reopenResolved := reopenResolve.GetSolveState().GetResolved()
	if reopenResolved == nil ||
		reopenResolved.GetBuildroot().GetEffectiveConfigDigest() != resolved.GetBuildroot().GetEffectiveConfigDigest() ||
		reopenResolved.GetLinux().GetEffectiveConfigDigest() != resolved.GetLinux().GetEffectiveConfigDigest() {
		t.Fatalf("reopen digest mismatch: got br=%q lx=%q want br=%q lx=%q",
			reopenResolved.GetBuildroot().GetEffectiveConfigDigest(),
			reopenResolved.GetLinux().GetEffectiveConfigDigest(),
			resolved.GetBuildroot().GetEffectiveConfigDigest(),
			resolved.GetLinux().GetEffectiveConfigDigest())
	}

	// Confirm unapproved Space is refused by DevicePolicyGate on the real bridge before bwrap runs.
	deniedBody := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  "fixture-space-unauthorized-999",
	}
	deniedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, deniedBody, sender.String())
	deniedClient := os_workspace.NewCatalogStreamingClient(
		os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
			srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(deniedRes.GetMux()))),
		),
	)
	if _, err := deniedClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	}); err == nil || !strings.Contains(err.Error(), forge_sandbox.ErrPolicyDenied.Error()) {
		t.Fatalf("expected ErrPolicyDenied for unauthorized Space StreamCatalog on real bridge, got %v", err)
	}

	// Verify read-only ~/skiffos checkout is completely untouched.
	afterHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	afterSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	afterStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")
	if beforeHead != afterHead || beforeSub != afterSub || beforeStatus != afterStatus {
		t.Fatalf("read-only SkiffOS checkout changed! head %s->%s sub %q->%q status %q->%q",
			beforeHead, afterHead, beforeSub, afterSub, beforeStatus, afterStatus)
	}
}

// TestBwrapSkiffOSLinux739KernelParityLinux proves end-to-end through the real
// Space-scoped StarPC bridge -> Forge Bubblewrap sandbox -> generated protobuf
// EvaluateRequest -> spacewave-kconfig-eval that:
//  1. Final board parity mode (trusted worker BuildrootHostDir projected read-only
//     into /tmp/kconfig/buildroot-host) matches the read-only reference built
//     board workspaces/skiffos/build/linux-7.3.9/.config with 0 symbol diffs
//     across all 6,194 symbols and identical baseline SHA-256 digest, applies
//     all Buildroot linux.mk + package fixups with provenance, blocks
//     conflicting edits against late Buildroot fixups, and round-trips cleanly.
//  2. Preview mode (BuildrootHostDir unset) explicitly distinguishes
//     SourcePin.SourceId == "linux-preview" with a warning diagnostic while
//     still applying Buildroot linux.mk + package fixups over the protobuf wire.
//  3. Invalid or incomplete BuildrootHostDir fails closed with ErrMissingSource
//     and never silently falls back to host execution or preview mode.
func TestBwrapSkiffOSLinux739KernelParityLinux(t *testing.T) {
	// Opt-in real Linux parity proof against the read-only SkiffOS board checkout.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_SKIFFOS_DIR"))
	if skiffDir == "" || os.Getenv("SPACEWAVE_OS_BWRAP_FULL_SKIFFOS") != "1" {
		t.Skip("set SPACEWAVE_OS_BWRAP_SKIFFOS_DIR and SPACEWAVE_OS_BWRAP_FULL_SKIFFOS=1 to run")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap is not installed")
	}
	t.Setenv("SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR", "")

	// Locate the read-only reference 7.3.9 .config, Buildroot host/ sysroot, and exact 7.3.9 tarball.
	refLinuxCfg := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_REF_LINUX_CONFIG"))
	if refLinuxCfg == "" {
		refLinuxCfg = filepath.Join(skiffDir, "workspaces", "skiffos", "build", "linux-7.3.9", ".config")
	}
	refBytes, err := os.ReadFile(refLinuxCfg)
	if err != nil {
		t.Fatalf("read reference Linux 7.3.9 .config %s: %v", refLinuxCfg, err)
	}
	refDigestSum := sha256.Sum256(refBytes)
	refDigest := hex.EncodeToString(refDigestSum[:])
	hostDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_BUILDROOT_HOST_DIR"))
	if hostDir == "" {
		hostDir = filepath.Join(skiffDir, "workspaces", "skiffos", "host")
	}
	if info, statErr := os.Stat(hostDir); statErr != nil || !info.IsDir() {
		t.Fatalf("trusted Buildroot host/ sysroot unavailable at %s: %v", hostDir, statErr)
	}
	linuxTarballDir := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_BWRAP_LINUX_TARBALL_DIR"))
	if linuxTarballDir == "" {
		linuxTarballDir = filepath.Join(skiffDir, "buildroot", "dl", "linux")
	}
	if _, err := os.Stat(filepath.Join(linuxTarballDir, "linux-7.3.9.tar.xz")); err != nil {
		t.Fatalf("exact linux-7.3.9.tar.xz required in %s: %v", linuxTarballDir, err)
	}

	// Snapshot read-only reference checkout state before running any test work.
	beforeHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	beforeSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	beforeStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")

	// Prepare dedicated toolroot, static spacewave-kconfig-eval helper, and DevicePolicyGate.
	spaceID := bwrapTestSpaceID()
	toolRoot := prepareDedicatedToolRoot(t)
	helperBin := buildKconfigEvalHelper(t, t.TempDir())
	policyGate := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: spaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime("", policyGate)
	ctx := t.Context()

	// Seed unmodified SkiffOS sources and exact linux-7.3.9.tar.xz into the Space World.
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSourceWithFilter(
		t, ctx, tb, "os/sources/skiffos-parity-88fedcca", skiffDir,
		func(_ context.Context, relPath string, nodeType unixfs.FSCursorNodeType) (bool, error) {
			if nodeType.GetIsDirectory() {
				switch relPath {
				case ".git", "workspaces", "buildroot/.git", "buildroot/dl", "buildroot/output":
					return false, nil
				}
			}
			return true, nil
		},
	)
	linuxTarballPin := seedUnixFSSourceWithFilter(
		t, ctx, tb, "os/sources/linux-dl-parity-7.3.9", linuxTarballDir,
		func(_ context.Context, relPath string, _ unixfs.FSCursorNodeType) (bool, error) {
			return relPath == "linux-7.3.9.tar.xz", nil
		},
	)
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  spaceID,
	}

	// 1. Final board parity mode via real SpaceResource bridge with trusted BuildrootHostDir.
	stageRoot := filepath.Join(t.TempDir(), "stage-final")
	scratchRoot := filepath.Join(t.TempDir(), "scratch-final")
	unregFinal := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:          bwrapRT,
		Consent:          policyGate,
		ToolRoot:         toolRoot,
		HelperBinary:     helperBin,
		BuildrootHostDir: hostDir,
		StagingRoot:      stageRoot,
		ScratchRoot:      scratchRoot,
		LinuxTarballRef:  "os/sources/linux-dl-parity-7.3.9@" + linuxTarballPin,
		Now:              func() time.Time { return time.Unix(1_800_000_000, 0) },
	}))
	finalSpaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	finalClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(finalSpaceRes.GetMux()))),
	)
	const finalWSKey = "os/workspace/bwrap-parity-final-739"
	impFinal, err := finalClient.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       finalWSKey,
		SourceRoot:         "os/sources/skiffos-parity-88fedcca@" + skiffPin,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "skiffos",
	})
	if err != nil {
		unregFinal()
		t.Fatalf("final bridge ImportProject: %v", err)
	}
	finalCat, err := os_workspace.NewCatalogStreamingClient(finalClient).GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: finalWSKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		unregFinal()
		t.Fatalf("final bridge Linux StreamCatalog: %v", err)
	}
	if finalCat.GetCatalog().GetSourcePin().GetSourceId() != "linux" || finalCat.GetCatalog().GetSourcePin().GetRevision() != "7.3.9" {
		unregFinal()
		t.Fatalf("unexpected final catalog SourcePin: %+v", finalCat.GetCatalog().GetSourcePin())
	}

	// Verify 0 symbol diffs across every symbol in the read-only reference 7.3.9 .config.
	refMap := parseLinuxDotConfigTest(string(refBytes))
	catMap := make(map[string]*os_kconfig.SymbolEntry, len(finalCat.GetCatalog().GetSymbols()))
	for _, sym := range finalCat.GetCatalog().GetSymbols() {
		catMap[sym.GetName()] = sym
	}
	var symbolDiffs []string
	for _, symName := range slices.Sorted(maps.Keys(refMap)) {
		wantVal := refMap[symName]
		sym, ok := catMap[symName]
		if !ok {
			symbolDiffs = append(symbolDiffs, symName+": ref="+wantVal+" got=<missing>")
			continue
		}
		gotVal := sym.GetEffectiveValue()
		if gotVal == "" && wantVal == "n" {
			gotVal = "n"
		}
		if gotVal != wantVal {
			symbolDiffs = append(symbolDiffs, symName+": ref="+wantVal+" got="+gotVal)
		}
	}
	if len(symbolDiffs) != 0 {
		unregFinal()
		t.Fatalf("final sandbox Linux 7.3.9 parity failed with %d symbol diffs against %s:\n%s",
			len(symbolDiffs), refLinuxCfg, strings.Join(symbolDiffs, "\n"))
	}

	// Verify late Buildroot fixup provenance and pinned cross-toolchain / host-pahole symbols.
	for symName, want := range map[string]struct {
		val   string
		layer string
	}{
		"CONFIG_KERNEL_LZ4":       {"y", "buildroot/linux/linux.mk"},
		"CONFIG_KERNEL_GZIP":      {"n", "buildroot/linux/linux.mk"},
		"CONFIG_GCC_PLUGINS":      {"n", "buildroot/linux/linux.mk"},
		"CONFIG_NET_SCH_FQ_CODEL": {"y", "buildroot/package/systemd"},
		"CONFIG_DMI_SYSFS":        {"y", "buildroot/package/systemd"},
	} {
		sym := catMap[symName]
		if sym == nil || sym.GetEffectiveValue() != want.val || sym.GetEffectiveSourceLayer() != want.layer {
			unregFinal()
			t.Fatalf("final sandbox catalog %s = %+v, want val=%q layer=%q", symName, sym, want.val, want.layer)
		}
	}
	if btf := catMap["CONFIG_DEBUG_INFO_BTF"]; btf == nil || btf.GetEffectiveValue() != "y" {
		unregFinal()
		t.Fatalf("expected CONFIG_DEBUG_INFO_BTF=y in final sandbox catalog, got %+v", btf)
	}
	if pahole := catMap["CONFIG_PAHOLE_VERSION"]; pahole == nil || pahole.GetEffectiveValue() != "131" {
		unregFinal()
		t.Fatalf("expected CONFIG_PAHOLE_VERSION=131 in final sandbox catalog, got %+v", pahole)
	}

	// Solve CONFIG_WIREGUARD=m in final mode and assert byte-exact baseline digest match with ref .config.
	finalRes, err := finalClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          finalWSKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             impFinal.GetState().GetWorkspace(),
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		unregFinal()
		t.Fatalf("final bridge ResolveDraft(CONFIG_WIREGUARD=m): %v", err)
	}
	finalLinux := finalRes.GetSolveState().GetResolved().GetLinux()
	if finalLinux == nil || !finalLinux.GetRoundtripVerified() || finalLinux.GetSourcePin().GetSourceId() != "linux" {
		unregFinal()
		t.Fatalf("unexpected final Linux resolution: %+v", finalLinux)
	}
	if finalLinux.GetBaselineConfigDigest() != refDigest {
		unregFinal()
		t.Fatalf("final sandbox baseline digest = %s, want reference 7.3.9 digest %s",
			finalLinux.GetBaselineConfigDigest(), refDigest)
	}
	if !strings.Contains(finalLinux.GetMinimalFragment(), "CONFIG_WIREGUARD=m") {
		unregFinal()
		t.Fatalf("expected CONFIG_WIREGUARD=m in minimal fragment, got %q", finalLinux.GetMinimalFragment())
	}
	for _, d := range finalLinux.GetDiagnostics() {
		if strings.Contains(d.GetMessage(), "preview mode") {
			unregFinal()
			t.Fatalf("unexpected preview diagnostic in final mode: %+v", d)
		}
	}

	// Verify attempting to override a Buildroot-forced setting (CONFIG_GCC_PLUGINS=y) is blocked.
	forcedRes, err := finalClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          finalWSKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             impFinal.GetState().GetWorkspace(),
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_GCC_PLUGINS", Value: "y"},
		},
	})
	if err != nil {
		unregFinal()
		t.Fatalf("final bridge ResolveDraft(CONFIG_GCC_PLUGINS=y): %v", err)
	}
	forcedLinux := forcedRes.GetSolveState().GetResolved().GetLinux()
	if forcedLinux == nil || !forcedLinux.GetHasConflicts() {
		unregFinal()
		t.Fatalf("expected HasConflicts=true when overriding late Buildroot fixup, got %+v", forcedLinux)
	}
	unregFinal()

	// 2. Preview mode via real SpaceResource bridge with BuildrootHostDir unset.
	unregPreview := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:         bwrapRT,
		Consent:         policyGate,
		ToolRoot:        toolRoot,
		HelperBinary:    helperBin,
		StagingRoot:     filepath.Join(t.TempDir(), "stage-preview"),
		ScratchRoot:     filepath.Join(t.TempDir(), "scratch-preview"),
		LinuxTarballRef: "os/sources/linux-dl-parity-7.3.9@" + linuxTarballPin,
		Now:             func() time.Time { return time.Unix(1_800_000_000, 0) },
	}))
	previewSpaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	previewClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(previewSpaceRes.GetMux()))),
	)
	const previewWSKey = "os/workspace/bwrap-parity-preview-739"
	impPreview, err := previewClient.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       previewWSKey,
		SourceRoot:         "os/sources/skiffos-parity-88fedcca@" + skiffPin,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "skiffos",
	})
	if err != nil {
		unregPreview()
		t.Fatalf("preview bridge ImportProject: %v", err)
	}
	previewCat, err := os_workspace.NewCatalogStreamingClient(previewClient).GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: previewWSKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		unregPreview()
		t.Fatalf("preview bridge Linux StreamCatalog: %v", err)
	}
	if previewCat.GetCatalog().GetSourcePin().GetSourceId() != "linux-preview" {
		unregPreview()
		t.Fatalf("expected preview catalog SourceId=linux-preview, got %+v", previewCat.GetCatalog().GetSourcePin())
	}
	previewRes, err := previewClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          previewWSKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             impPreview.GetState().GetWorkspace(),
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		unregPreview()
		t.Fatalf("preview bridge ResolveDraft: %v", err)
	}
	previewLinux := previewRes.GetSolveState().GetResolved().GetLinux()
	if previewLinux == nil || !previewLinux.GetRoundtripVerified() || previewLinux.GetSourcePin().GetSourceId() != "linux-preview" {
		unregPreview()
		t.Fatalf("unexpected preview Linux resolution: %+v", previewLinux)
	}
	var sawPreviewWarn bool
	for _, d := range previewLinux.GetDiagnostics() {
		if d.GetSeverity() == os_kconfig.DiagnosticSeverity_DIAGNOSTIC_SEVERITY_WARNING &&
			strings.Contains(d.GetMessage(), "preview mode") &&
			strings.Contains(d.GetMessage(), "x86_64-buildroot-linux-gnu") {
			sawPreviewWarn = true
		}
	}
	if !sawPreviewWarn {
		unregPreview()
		t.Fatalf("expected preview-mode warning diagnostic, got %+v", previewLinux.GetDiagnostics())
	}
	// Preview mode must still apply Buildroot linux.mk and package fixups.
	previewCatMap := make(map[string]*os_kconfig.SymbolEntry, len(previewCat.GetCatalog().GetSymbols()))
	for _, sym := range previewCat.GetCatalog().GetSymbols() {
		previewCatMap[sym.GetName()] = sym
	}
	for symName, wantVal := range map[string]string{
		"CONFIG_KERNEL_LZ4":       "y",
		"CONFIG_KERNEL_GZIP":      "n",
		"CONFIG_GCC_PLUGINS":      "n",
		"CONFIG_NET_SCH_FQ_CODEL": "y",
		"CONFIG_DMI_SYSFS":        "y",
	} {
		if sym := previewCatMap[symName]; sym == nil || sym.GetEffectiveValue() != wantVal {
			unregPreview()
			t.Fatalf("preview catalog %s = %+v, want %q", symName, sym, wantVal)
		}
	}
	unregPreview()

	// 3. Fail-closed check: incomplete BuildrootHostDir lacking cross-gcc/pahole fails closed with ErrMissingSource.
	incompleteHost := filepath.Join(t.TempDir(), "incomplete-host")
	if err := os.MkdirAll(filepath.Join(incompleteHost, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incompleteHost, "bin", "dummy"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unregBad := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:          bwrapRT,
		Consent:          policyGate,
		ToolRoot:         toolRoot,
		HelperBinary:     helperBin,
		BuildrootHostDir: incompleteHost,
		StagingRoot:      filepath.Join(t.TempDir(), "stage-bad"),
		ScratchRoot:      filepath.Join(t.TempDir(), "scratch-bad"),
		LinuxTarballRef:  "os/sources/linux-dl-parity-7.3.9@" + linuxTarballPin,
		Now:              func() time.Time { return time.Unix(1_800_000_000, 0) },
	}))
	badSpaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	badClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(badSpaceRes.GetMux()))),
	)
	const badWSKey = "os/workspace/bwrap-parity-bad-host"
	if _, err := badClient.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       badWSKey,
		SourceRoot:         "os/sources/skiffos-parity-88fedcca@" + skiffPin,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "skiffos",
	}); err != nil {
		unregBad()
		t.Fatalf("bad-host bridge ImportProject: %v", err)
	}
	if _, err := os_workspace.NewCatalogStreamingClient(badClient).GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: badWSKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); err == nil || !strings.Contains(err.Error(), os_kconfig.ErrMissingSource.Error()) {
		unregBad()
		t.Fatalf("expected ErrMissingSource for incomplete BuildrootHostDir, got %v", err)
	}
	unregBad()

	// Verify read-only reference board checkout and reference .config were completely untouched.
	afterHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	afterSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	afterStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")
	afterRefBytes, err := os.ReadFile(refLinuxCfg)
	if err != nil {
		t.Fatalf("re-read reference Linux .config: %v", err)
	}
	afterRefSum := sha256.Sum256(afterRefBytes)
	afterRefDigest := hex.EncodeToString(afterRefSum[:])
	if beforeHead != afterHead || beforeSub != afterSub || beforeStatus != afterStatus || afterRefDigest != refDigest {
		t.Fatalf("read-only reference board changed! head %s->%s sub %q->%q status %q->%q ref %s->%s",
			beforeHead, afterHead, beforeSub, afterSub, beforeStatus, afterStatus, refDigest, afterRefDigest)
	}
	t.Logf("bwrap real bridge Linux 7.3.9 parity verified: 0 diffs across %d reference symbols, baseline_digest=%s, final_pin=%s, final_edited_digest=%s, preview_pin=%s, preview_baseline_digest=%s",
		len(refMap), finalLinux.GetBaselineConfigDigest(), finalLinux.GetSourcePin().GetSourceId(), finalLinux.GetEffectiveConfigDigest(),
		previewLinux.GetSourcePin().GetSourceId(), previewLinux.GetBaselineConfigDigest())
}

// parseLinuxDotConfigTest parses a Linux .config file into a canonical symbol map
// matching os/kconfig/native's parseDotConfig semantics for parity comparison.
func parseLinuxDotConfigTest(text string) map[string]string {
	// Parse each assignment or explicit "# CONFIG_* is not set" line.
	vals := make(map[string]string)
	for raw := range strings.Lines(text) {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") && strings.HasSuffix(line, " is not set") {
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "# "), " is not set"))
			if strings.HasPrefix(name, "CONFIG_") {
				vals[name] = "n"
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		name, val, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(strings.TrimSpace(name), "CONFIG_") {
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			if unquoted, err := strconv.Unquote(val); err == nil {
				val = unquoted
			} else {
				val = val[1 : len(val)-1]
			}
		}
		vals[strings.TrimSpace(name)] = val
	}
	return vals
}
