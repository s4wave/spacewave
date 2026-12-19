package os_build_service_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// populateTestSkiffOSTree writes a realistic SkiffOS layer tree containing
// configs-base/pre, selected virt/qemu (overriding one mask with a regular file
// and adding its own /dev/null masks), and an unselected board layer with its
// own /dev/null mask.
func populateTestSkiffOSTree(t *testing.T, root string) {
	// Create configs-base/pre, selected virt/qemu, and unselected other/board directories.
	t.Helper()
	for _, dir := range []string{
		"configs-base/pre/buildroot",
		"configs-base/pre/root_overlay/etc/systemd/system",
		"configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants",
		"configs/virt/qemu/buildroot",
		"configs/virt/qemu/root_overlay/etc/systemd/system",
		"configs/other/board/buildroot",
		"configs/other/board/root_overlay/etc/systemd/system",
	} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Write minimal Buildroot fragments for each layer.
	if err := os.WriteFile(filepath.Join(root, "configs-base/pre/buildroot/config"), []byte("BR2_x86_64=y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs/virt/qemu/buildroot/config"), []byte("BR2_TARGET_ROOTFS_CPIO=y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs/other/board/buildroot/config"), []byte("BR2_TARGET_ROOTFS_TAR=y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add real SkiffOS absolute /dev/null masks and relative wants links in configs-base/pre.
	if err := os.Symlink("/dev/null", filepath.Join(root, "configs-base/pre/root_overlay/etc/systemd/system/getty@tty1.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(root, "configs-base/pre/root_overlay/etc/systemd/system/overridden.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../skiff-init.service", filepath.Join(root, "configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants/skiff-init.service")); err != nil {
		t.Fatal(err)
	}

	// In selected virt/qemu: add ninfod.service -> /dev/null and override overridden.service with a regular file.
	if err := os.Symlink("/dev/null", filepath.Join(root, "configs/virt/qemu/root_overlay/etc/systemd/system/ninfod.service")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "configs/virt/qemu/root_overlay/etc/systemd/system/overridden.service"), []byte("[Unit]\nDescription=Real\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// In unselected other/board: add an absolute mask that MUST NOT be replayed into TARGET_DIR.
	if err := os.Symlink("/dev/null", filepath.Join(root, "configs/other/board/root_overlay/etc/systemd/system/unselected.service")); err != nil {
		t.Fatal(err)
	}
}

// initAndCommitGitDir initializes a local Git repository at dir, commits all
// files (including 120000 symlinks without following targets) via git CLI, and
// returns a bare clone path and the HEAD commit SHA for clean git_world.GitClone.
func initAndCommitGitDir(t *testing.T, dir, msg string) (string, string) {
	// Run git init, add, commit, rev-parse HEAD, and bare clone.
	t.Helper()
	runGit := func(workDir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = workDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit(dir, "init", "-q")
	runGit(dir, "add", "-A")
	runGit(dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", msg)
	head := runGit(dir, "rev-parse", "HEAD")
	bareDir := filepath.Join(t.TempDir(), "repo.git")
	runGit(dir, "clone", "-q", "--bare", dir, bareDir)
	return bareDir, head
}

// TestService_SkiffOSOverlaySymlinksPreservedEndToEnd verifies both UnixFS and
// GitRepo SkiffOS sources end-to-end through PlanBuild, StartBuild, sandbox
// staging, and Buildroot post-build hook replay into TARGET_DIR.
func TestService_SkiffOSOverlaySymlinksPreservedEndToEnd(t *testing.T) {
	// Capture sandbox mount safety, composed buildroot.config, and hook replay results.
	var mu sync.Mutex
	var checkedSandbox bool
	var capturedBRConfig string
	var hookTargetDir string
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if skiffMount, ok := inMounts["/tmp/in/skiffos"]; ok {
			// Verify ZERO absolute symlinks exist anywhere inside the staged sandbox skiffos mount.
			if err := filepath.WalkDir(skiffMount, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.Type()&os.ModeSymlink != 0 {
					tgt, rerr := os.Readlink(p)
					if rerr != nil {
						return rerr
					}
					if strings.HasPrefix(tgt, "/") {
						return os.ErrPermission
					}
				}
				return nil
			}); err != nil {
				return 1, "absolute symlink leaked into sandbox mount: " + err.Error(), nil
			}
			// Verify safe relative overlay symlink IS present in the staged sandbox mount.
			relLink := filepath.Join(skiffMount, "configs-base/pre/root_overlay/usr/lib/systemd/system/sysinit.target.wants/skiff-init.service")
			if got, err := os.Readlink(relLink); err != nil || got != "../skiff-init.service" {
				return 1, "missing relative overlay symlink in sandbox mount", nil
			}
		}
		if cfgMount, ok := inMounts["/tmp/in/cfg"]; ok {
			if rawBR, err := os.ReadFile(filepath.Join(cfgMount, "buildroot.config")); err == nil {
				hookPath := filepath.Join(cfgMount, "skiffos-hooks", "apply_overlay_symlinks.sh")
				if _, statErr := os.Stat(hookPath); statErr == nil {
					mu.Lock()
					targetDir := hookTargetDir
					mu.Unlock()
					// Simulate Buildroot target-finalize: seed overridden regular file then run hook.
					overriddenPath := filepath.Join(targetDir, "etc/systemd/system/overridden.service")
					if err := os.MkdirAll(filepath.Dir(overriddenPath), 0o755); err != nil {
						return 1, err.Error(), nil
					}
					if err := os.WriteFile(overriddenPath, []byte("[Unit]\nDescription=Real\n"), 0o644); err != nil {
						return 1, err.Error(), nil
					}
					cmd := exec.CommandContext(ctx, "/bin/sh", hookPath, targetDir)
					if out, err := cmd.CombinedOutput(); err != nil {
						return 1, "apply_overlay_symlinks.sh failed: " + string(out), nil
					}
					mu.Lock()
					checkedSandbox = true
					capturedBRConfig = string(rawBR)
					mu.Unlock()
				}
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Seed a UnixFS SkiffOS source AND a GitRepo SkiffOS source from the same fixture.
	srcDir := t.TempDir()
	populateTestSkiffOSTree(t, srcDir)
	unixfsKey := "os/sources/skiffos-unixfs"
	unixfsRef, err := os_build.StoreSkiffOSSourceDirAsUnixFS(h.ctx, h.parentEngine, unixfsKey, srcDir, time.Unix(1700000100, 0).UTC())
	if err != nil {
		t.Fatalf("StoreSkiffOSSourceDirAsUnixFS: %v", err)
	}
	if err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, ws world.WorldState) error {
		return world_types.SetObjectType(ctx, ws, unixfsKey, unixfs_world.FSNodeTypeID)
	}); err != nil {
		t.Fatal(err)
	}

	gitRepoDir := t.TempDir()
	populateTestSkiffOSTree(t, gitRepoDir)
	bareRepoDir, gitHead := initAndCommitGitDir(t, gitRepoDir, "skiffos overlay symlinks")
	gitKey := "os/sources/skiffos-git"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	if _, err := git_world.GitClone(h.ctx, h.parentWS, gitKey, h.tb.Volume.GetPeerID(), &git_block.CloneOpts{Url: bareRepoDir, DisableCheckout: true}, nil, nil, nil, opTs); err != nil {
		t.Fatalf("GitClone: %v", err)
	}

	// Run PlanBuild + StartBuild for both UnixFS and GitRepo SkiffOS sources.
	for _, tc := range []struct {
		name      string
		wsKey     string
		sourceKey string
		rev       string
	}{
		{name: "unixfs_skiffos", wsKey: "os/workspace/ov-unixfs", sourceKey: unixfsKey, rev: unixfsRef.MarshalString()},
		{name: "git_skiffos", wsKey: "os/workspace/ov-git", sourceKey: gitKey, rev: gitHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetDir := t.TempDir()
			mu.Lock()
			checkedSandbox = false
			capturedBRConfig = ""
			hookTargetDir = targetDir
			mu.Unlock()

			h.seedWorkspace(tc.wsKey, &os_workspace.SkiffOSWorkspace{
				Name:                  tc.name,
				Board:                 "virt/qemu",
				SkiffosSourceKey:      tc.sourceKey,
				SkiffosRevision:       tc.rev,
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			})
			planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
				WorkspaceKey:              tc.wsKey,
				ExpectedWorkspaceRevision: 1,
				Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
				DeviceKey:                 "device/builder-1",
				RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
			})
			if err != nil {
				t.Fatalf("PlanBuild(%s): %v", tc.name, err)
			}
			if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:                     planResp.GetSnapshot().GetRunId(),
				PlanDigest:                planResp.GetSnapshot().GetPlanDigest(),
				ExpectedWorkspaceRevision: 1,
			}); err != nil {
				t.Fatalf("StartBuild(%s): %v", tc.name, err)
			}
			wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
			finalSnap := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
				RunId: planResp.GetSnapshot().GetRunId(),
			})
			cancel()
			if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !finalSnap.GetOutputsVerified() {
				t.Fatalf("%s build failed: phase=%s reason=%q", tc.name, finalSnap.GetPhase(), finalSnap.GetFailureReason())
			}

			mu.Lock()
			ok := checkedSandbox
			brCfg := capturedBRConfig
			mu.Unlock()
			if !ok {
				t.Fatalf("%s did not execute apply_overlay_symlinks.sh inside sandbox", tc.name)
			}
			if !strings.Contains(brCfg, `BR2_ROOTFS_POST_BUILD_SCRIPT="/tmp/in/cfg/skiffos-hooks/apply_overlay_symlinks.sh`) {
				t.Fatalf("%s buildroot.config missing prepended apply_overlay_symlinks.sh:\n%s", tc.name, brCfg)
			}

			// Verify selected /dev/null masks were replayed, unselected was not, and override stayed a regular file.
			for _, rel := range []string{
				"etc/systemd/system/getty@tty1.service",
				"etc/systemd/system/ninfod.service",
			} {
				got, err := os.Readlink(filepath.Join(targetDir, rel))
				if err != nil || got != "/dev/null" {
					t.Fatalf("%s replayed %s = (%q, %v), want /dev/null", tc.name, rel, got, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(targetDir, "etc/systemd/system/unselected.service")); !os.IsNotExist(err) {
				t.Fatalf("%s unselected layer symlink leaked into TARGET_DIR (lstat err=%v)", tc.name, err)
			}
			info, err := os.Lstat(filepath.Join(targetDir, "etc/systemd/system/overridden.service"))
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("%s overridden.service should remain a regular file, got mode=%v err=%v", tc.name, info, err)
			}
		})
	}
}

// TestService_SkiffOSOverlaySymlinksRejectMaliciousCases verifies that PlanBuild
// rejects malicious non-overlay absolute symlinks, overlay relative escapes,
// overlay absolute escapes, and ambiguous ".." targets on GitRepo SkiffOS sources.
func TestService_SkiffOSOverlaySymlinksRejectMaliciousCases(t *testing.T) {
	// Initialize the service harness with an approved builder device.
	h := newServiceHarness(t, newScriptedRuntime(defaultWholeScriptedHandler), nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Exercise each malicious symlink shape through a real GitRepo SkiffOS source.
	cases := []struct {
		name   string
		rel    string
		target string
	}{
		{name: "non_overlay_absolute", rel: "configs-base/pre/buildroot/leak", target: "/etc/passwd"},
		{name: "overlay_rel_escape", rel: "configs/virt/qemu/root_overlay/etc/escape", target: "../../outside"},
		{name: "overlay_abs_escape", rel: "configs/virt/qemu/root_overlay/etc/escape", target: "/../etc/passwd"},
		{name: "overlay_abs_ambiguous", rel: "configs/virt/qemu/root_overlay/etc/ambig", target: "/usr/../etc/passwd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repoDir := t.TempDir()
			populateTestSkiffOSTree(t, repoDir)
			badPath := filepath.Join(repoDir, tc.rel)
			if err := os.MkdirAll(filepath.Dir(badPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, badPath); err != nil {
				t.Fatal(err)
			}
			bareRepoDir, commitHash := initAndCommitGitDir(t, repoDir, "malicious "+tc.name)
			repoKey := "os/sources/bad-ov-" + tc.name
			opTs := unixfs_block.FillPlaceholderTimestamp(nil)
			if _, err := git_world.GitClone(h.ctx, h.parentWS, repoKey, h.tb.Volume.GetPeerID(), &git_block.CloneOpts{Url: bareRepoDir, DisableCheckout: true}, nil, nil, nil, opTs); err != nil {
				t.Fatal(err)
			}
			wsKey := "os/workspace/bad-ov-" + tc.name
			h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
				Name:                  tc.name,
				Board:                 "virt/qemu",
				SkiffosSourceKey:      repoKey,
				SkiffosRevision:       commitHash,
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			})
			if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
				WorkspaceKey:              wsKey,
				ExpectedWorkspaceRevision: 1,
				Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
				DeviceKey:                 "device/builder-1",
			}); err == nil || !strings.Contains(err.Error(), os_build.ErrSymlinkEscape.Error()) {
				t.Fatalf("PlanBuild(%s) error = %v, want ErrSymlinkEscape", tc.name, err)
			}
		})
	}
}

// TestService_ApplyOverlaySymlinksHookGuardsTargetAncestors executes the real
// generated apply_overlay_symlinks.sh hook against normal masks, safe in-target
// directory aliases (such as lib -> usr/lib), and escaping or dangling symlink
// ancestors in TARGET_DIR, confirming no mkdir or ln ever writes outside target.
func TestService_ApplyOverlaySymlinksHookGuardsTargetAncestors(t *testing.T) {
	// Capture the real generated apply_overlay_symlinks.sh script from a PlanBuild + StartBuild run.
	var mu sync.Mutex
	var hookBytes []byte
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if cfgMount, ok := inMounts["/tmp/in/cfg"]; ok {
			if raw, err := os.ReadFile(filepath.Join(cfgMount, "skiffos-hooks", "apply_overlay_symlinks.sh")); err == nil {
				mu.Lock()
				hookBytes = raw
				mu.Unlock()
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Seed a SkiffOS tree with masks under both etc/systemd/system and lib/systemd/system.
	srcDir := t.TempDir()
	populateTestSkiffOSTree(t, srcDir)
	if err := os.MkdirAll(filepath.Join(srcDir, "configs-base/pre/root_overlay/lib/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(srcDir, "configs-base/pre/root_overlay/lib/systemd/system/alias-mask.service")); err != nil {
		t.Fatal(err)
	}
	const skiffKey = "os/sources/skiffos-hook-guard"
	skiffRef, err := os_build.StoreSkiffOSSourceDirAsUnixFS(h.ctx, h.parentEngine, skiffKey, srcDir, time.Unix(1700000100, 0).UTC())
	if err != nil {
		t.Fatalf("StoreSkiffOSSourceDirAsUnixFS: %v", err)
	}
	if err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, ws world.WorldState) error {
		return world_types.SetObjectType(ctx, ws, skiffKey, unixfs_world.FSNodeTypeID)
	}); err != nil {
		t.Fatal(err)
	}
	const wsKey = "os/workspace/hook-guard"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Hook Guard",
		Board:                 "virt/qemu",
		SkiffosSourceKey:      skiffKey,
		SkiffosRevision:       skiffRef.MarshalString(),
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     planResp.GetSnapshot().GetRunId(),
		PlanDigest:                planResp.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild: %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	finalSnap := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	cancel()
	if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		t.Fatalf("build failed: phase=%s reason=%q", finalSnap.GetPhase(), finalSnap.GetFailureReason())
	}

	// Write the captured hook script to a local executable path for direct /bin/sh tests.
	mu.Lock()
	script := hookBytes
	mu.Unlock()
	if len(script) == 0 {
		t.Fatal("failed to capture apply_overlay_symlinks.sh from staged cfg")
	}
	hookPath := filepath.Join(t.TempDir(), "apply_overlay_symlinks.sh")
	if err := os.WriteFile(hookPath, script, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1) Normal TARGET_DIR creates all /dev/null masks cleanly.
	t.Run("normal_mask", func(t *testing.T) {
		targetDir := t.TempDir()
		out, err := exec.Command("/bin/sh", hookPath, targetDir).CombinedOutput()
		if err != nil {
			t.Fatalf("normal hook failed: %v\n%s", err, string(out))
		}
		for _, rel := range []string{
			"etc/systemd/system/getty@tty1.service",
			"etc/systemd/system/ninfod.service",
			"lib/systemd/system/alias-mask.service",
		} {
			got, rerr := os.Readlink(filepath.Join(targetDir, rel))
			if rerr != nil || got != "/dev/null" {
				t.Fatalf("%s = (%q, %v), want /dev/null", rel, got, rerr)
			}
		}
	})

	// 2) Safe in-target directory alias (lib -> usr/lib) succeeds and writes inside targetDir.
	t.Run("safe_in_target_alias", func(t *testing.T) {
		targetDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(targetDir, "usr/lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("usr/lib", filepath.Join(targetDir, "lib")); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("/bin/sh", hookPath, targetDir).CombinedOutput()
		if err != nil {
			t.Fatalf("in-target alias hook failed: %v\n%s", err, string(out))
		}
		got, rerr := os.Readlink(filepath.Join(targetDir, "usr/lib/systemd/system/alias-mask.service"))
		if rerr != nil || got != "/dev/null" {
			t.Fatalf("aliased mask = (%q, %v), want /dev/null", got, rerr)
		}
	})

	// 3) Escaping absolute, relative, sibling-prefix, and dangling symlink ancestors fail closed with zero outside writes.
	escapeCases := []struct {
		name      string
		setup     func(t *testing.T, baseDir string) (targetDir string, outsideDir string)
		wantError string
	}{
		{
			name: "escaping_absolute_ancestor",
			setup: func(t *testing.T, baseDir string) (string, string) {
				targetDir := filepath.Join(baseDir, "target")
				outsideDir := filepath.Join(baseDir, "outside")
				if err := os.MkdirAll(filepath.Join(targetDir, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(outsideDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideDir, filepath.Join(targetDir, "etc/systemd")); err != nil {
					t.Fatal(err)
				}
				return targetDir, outsideDir
			},
			wantError: "escaping symlink ancestor",
		},
		{
			name: "escaping_relative_ancestor",
			setup: func(t *testing.T, baseDir string) (string, string) {
				targetDir := filepath.Join(baseDir, "target")
				outsideDir := filepath.Join(baseDir, "outside")
				if err := os.MkdirAll(filepath.Join(targetDir, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(outsideDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../../outside", filepath.Join(targetDir, "etc/systemd")); err != nil {
					t.Fatal(err)
				}
				return targetDir, outsideDir
			},
			wantError: "escaping symlink ancestor",
		},
		{
			name: "escaping_sibling_prefix_ancestor",
			setup: func(t *testing.T, baseDir string) (string, string) {
				targetDir := filepath.Join(baseDir, "target")
				siblingDir := filepath.Join(baseDir, "target-evil")
				if err := os.MkdirAll(filepath.Join(targetDir, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(siblingDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(siblingDir, filepath.Join(targetDir, "etc/systemd")); err != nil {
					t.Fatal(err)
				}
				return targetDir, siblingDir
			},
			wantError: "escaping symlink ancestor",
		},
		{
			name: "dangling_ancestor_symlink",
			setup: func(t *testing.T, baseDir string) (string, string) {
				targetDir := filepath.Join(baseDir, "target")
				if err := os.MkdirAll(filepath.Join(targetDir, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("nonexistent-dir", filepath.Join(targetDir, "etc/systemd")); err != nil {
					t.Fatal(err)
				}
				return targetDir, ""
			},
			wantError: "unresolved symlink ancestor",
		},
	}
	for _, tc := range escapeCases {
		t.Run(tc.name, func(t *testing.T) {
			targetDir, outsideDir := tc.setup(t, t.TempDir())
			out, err := exec.Command("/bin/sh", hookPath, targetDir).CombinedOutput()
			if err == nil {
				t.Fatalf("expected %s to fail closed, but hook exited 0:\n%s", tc.name, string(out))
			}
			if !strings.Contains(string(out), tc.wantError) {
				t.Fatalf("%s output = %q, want substring %q", tc.name, string(out), tc.wantError)
			}
			if outsideDir != "" {
				ents, rerr := os.ReadDir(outsideDir)
				if rerr != nil {
					t.Fatalf("readdir outsideDir: %v", rerr)
				}
				if len(ents) != 0 {
					t.Fatalf("%s wrote %d entries into outsideDir %s", tc.name, len(ents), outsideDir)
				}
			}
		})
	}
}
