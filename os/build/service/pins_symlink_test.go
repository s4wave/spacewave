package os_build_service_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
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

// TestService_PinnedGitAndUnixFSInputsPreserveSymlinks verifies that pinned
// GitRepo commits, pinned GitWorktree workdirs, and pinned UnixFS inputs all
// preserve safe relative symlinks end-to-end through PlanBuild, child Space
// materialization, and Forge sandbox checkout.
func TestService_PinnedGitAndUnixFSInputsPreserveSymlinks(t *testing.T) {
	// Capture the staged symlinks observed inside the sandbox for each run.
	var mu sync.Mutex
	observed := make(map[string]string)
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		mu.Lock()
		for mountPath, rels := range map[string][]string{
			"/tmp/in/buildroot":  {"usr/bin/sh", "etc/mtab-link", "etc/systemd/system/multi-user.target.wants/app.service"},
			"/tmp/in/pkg-tree-0": {"configs/base/root_overlay/usr/bin/app"},
		} {
			if hostDir, ok := inMounts[mountPath]; ok {
				for _, rel := range rels {
					tgt, rerr := os.Readlink(filepath.Join(hostDir, rel))
					if rerr != nil {
						t.Logf("readlink %s/%s err=%v", mountPath, rel, rerr)
						continue
					}
					observed[mountPath+":"+rel] = tgt
				}
			}
		}
		mu.Unlock()
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Create a local Git repository containing safe relative symlinks and clone it
	// into the parent Space with both a GitRepo and a GitWorktree.
	repoDir := t.TempDir()
	localRepo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("git PlainInit: %v", err)
	}
	localWT, err := localRepo.Worktree()
	if err != nil {
		t.Fatalf("git Worktree: %v", err)
	}
	for _, dir := range []string{"bin", "etc/systemd/system/multi-user.target.wants", "usr/bin"} {
		if err := os.MkdirAll(filepath.Join(repoDir, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoDir, "bin/busybox"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "etc/os-release"), []byte("NAME=SkiffOS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitLinks := map[string]string{
		"usr/bin/sh":    "../../bin/busybox",
		"etc/mtab-link": "os-release",
		"etc/systemd/system/multi-user.target.wants/app.service": "../../../../usr/lib/systemd/system/app.service",
	}
	for rel, target := range gitLinks {
		if err := os.Symlink(target, filepath.Join(repoDir, rel)); err != nil {
			t.Fatalf("create git symlink %s -> %s: %v", rel, target, err)
		}
	}
	if err := localWT.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatalf("git add: %v", err)
	}
	sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(1700000100, 0).UTC()}
	headHash, err := localWT.Commit("add root overlay symlinks", &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatalf("git commit: %v", err)
	}

	const (
		repoKey    = "os/sources/sym-git/repo"
		wtKey      = "os/sources/sym-git/worktree"
		workdirKey = "os/sources/sym-git/workdir"
		unixfsKey  = "os/sources/sym-unixfs/overlay"
	)
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	if _, err := git_world.GitClone(
		h.ctx,
		h.parentWS,
		repoKey,
		h.tb.Volume.GetPeerID(),
		&git_block.CloneOpts{Url: repoDir},
		nil,
		nil,
		&git_world.GitCreateWorktreeOp{
			ObjectKey:     wtKey,
			CreateWorkdir: true,
			WorkdirRef: &unixfs_world.UnixfsRef{
				ObjectKey: workdirKey,
				FsType:    unixfs_world.FSType_FSType_FS_NODE,
			},
			CheckoutOpts: &git_block.CheckoutOpts{Force: true},
			Timestamp:    opTs,
		},
		opTs,
	); err != nil {
		t.Fatalf("GitClone with worktree failed: %v", err)
	}
	// Populate workdirKey with real UnixFS symlinks (since GitCreateWorktreeOp's
	// checkout does not preserve UnixFS symlink inodes on its own) and read its pin.
	if _, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentEngine, workdirKey, repoDir, time.Unix(1700000100, 0).UTC()); err != nil {
		t.Fatalf("StoreDirAsUnixFS workdir: %v", err)
	}
	workdirPin := readObjectRootRef(t, h.ctx, h.parentWS, workdirKey)

	// Store a parent UnixFS overlay object containing a safe relative symlink.
	overlayDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(overlayDir, "configs/base/root_overlay/usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../bin/app-real", filepath.Join(overlayDir, "configs/base/root_overlay/usr/bin/app")); err != nil {
		t.Fatal(err)
	}
	unixfsRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentEngine, unixfsKey, overlayDir, time.Unix(1700000100, 0).UTC())
	if err != nil {
		t.Fatalf("StoreDirAsUnixFS: %v", err)
	}
	if err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, ws world.WorldState) error {
		return world_types.SetObjectType(ctx, ws, unixfsKey, unixfs_world.FSNodeTypeID)
	}); err != nil {
		t.Fatalf("SetObjectType unixfs overlay: %v", err)
	}
	unixfsPin := unixfsRef.MarshalString()

	// Verify pinned GitRepo commit + pinned UnixFS package_trees preserve all symlinks.
	h.seedWorkspace("os/workspace/sym-git-repo", &os_workspace.SkiffOSWorkspace{
		Name:                  "Symlink GitRepo Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    repoKey,
		BuildrootRevision:     headHash.String(),
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		PackageTrees:          []string{unixfsKey + "@" + unixfsPin},
	})
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/sym-git-repo",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(GitRepo + UnixFS): %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     plan1.GetSnapshot().GetRunId(),
		PlanDigest:                plan1.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(GitRepo + UnixFS): %v", err)
	}
	wCtx1, cancelW1 := context.WithTimeout(h.ctx, 30*time.Second)
	final1 := drainWatchToTerminal(t, wCtx1, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan1.GetSnapshot().GetRunId(),
	})
	cancelW1()
	if final1.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !final1.GetOutputsVerified() {
		t.Fatalf("GitRepo + UnixFS run failed: phase=%s reason=%q", final1.GetPhase(), final1.GetFailureReason())
	}
	mu.Lock()
	for rel, wantTarget := range gitLinks {
		key := "/tmp/in/buildroot:" + rel
		if got := observed[key]; got != wantTarget {
			mu.Unlock()
			t.Fatalf("GitRepo staged symlink %s = %q, want %q", key, got, wantTarget)
		}
	}
	if got := observed["/tmp/in/pkg-tree-0:configs/base/root_overlay/usr/bin/app"]; got != "../../bin/app-real" {
		mu.Unlock()
		t.Fatalf("UnixFS staged symlink = %q, want %q", got, "../../bin/app-real")
	}
	clear(observed)
	mu.Unlock()

	// Verify pinned GitWorktree immutable workdir also preserves every symlink.
	h.seedWorkspace("os/workspace/sym-git-wt", &os_workspace.SkiffOSWorkspace{
		Name:                  "Symlink GitWorktree Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    wtKey,
		BuildrootRevision:     workdirPin,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/sym-git-wt",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(GitWorktree): %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     plan2.GetSnapshot().GetRunId(),
		PlanDigest:                plan2.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(GitWorktree): %v", err)
	}
	wCtx2, cancelW2 := context.WithTimeout(h.ctx, 30*time.Second)
	final2 := drainWatchToTerminal(t, wCtx2, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	cancelW2()
	if final2.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !final2.GetOutputsVerified() {
		t.Fatalf("GitWorktree run failed: phase=%s reason=%q", final2.GetPhase(), final2.GetFailureReason())
	}
	mu.Lock()
	for rel, wantTarget := range gitLinks {
		key := "/tmp/in/buildroot:" + rel
		if got := observed[key]; got != wantTarget {
			mu.Unlock()
			t.Fatalf("GitWorktree staged symlink %s = %q, want %q", key, got, wantTarget)
		}
	}
	mu.Unlock()
}

// TestService_PinnedGitInputsRejectEscapingAndAmbiguousSymlinks verifies that
// PlanBuild fails closed when a pinned Git commit contains an escaping symlink
// or an ambiguous intermediate ".." symlink target.
func TestService_PinnedGitInputsRejectEscapingAndAmbiguousSymlinks(t *testing.T) {
	// Initialize the service harness with an approved builder device.
	h := newServiceHarness(t, newScriptedRuntime(defaultWholeScriptedHandler), nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Build a Git repo with two bad commits: one escaping symlink and one ambiguous "..".
	repoDir := t.TempDir()
	localRepo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("git PlainInit: %v", err)
	}
	localWT, err := localRepo.Worktree()
	if err != nil {
		t.Fatalf("git Worktree: %v", err)
	}
	sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(1700000200, 0).UTC()}

	if err := os.MkdirAll(filepath.Join(repoDir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside", filepath.Join(repoDir, "a/escape")); err != nil {
		t.Fatal(err)
	}
	if err := localWT.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	escapeCommit, err := localWT.Commit("escaping symlink", &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(repoDir, "a/escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/../file", filepath.Join(repoDir, "a/b/ambiguous")); err != nil {
		t.Fatal(err)
	}
	if err := localWT.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	ambiguousCommit, err := localWT.Commit("ambiguous intermediate dotdot symlink", &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}

	const repoKey = "os/sources/bad-sym-git/repo"
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	if _, err := git_world.GitClone(
		h.ctx,
		h.parentWS,
		repoKey,
		h.tb.Volume.GetPeerID(),
		&git_block.CloneOpts{Url: repoDir},
		nil,
		nil,
		nil,
		opTs,
	); err != nil {
		t.Fatalf("GitClone bad repo: %v", err)
	}

	// Verify PlanBuild rejects both the escaping commit and the ambiguous commit.
	cases := []struct {
		name      string
		wsKey     string
		commitSHA string
		wantSub   string
	}{
		{
			name:      "escaping_symlink",
			wsKey:     "os/workspace/bad-sym-escape",
			commitSHA: escapeCommit.String(),
			wantSub:   os_build.ErrSymlinkEscape.Error(),
		},
		{
			name:      "ambiguous_intermediate_dotdot",
			wsKey:     "os/workspace/bad-sym-ambiguous",
			commitSHA: ambiguousCommit.String(),
			wantSub:   `ambiguous ".."`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.seedWorkspace(tc.wsKey, &os_workspace.SkiffOSWorkspace{
				Name:                  tc.name,
				Board:                 "intel/x64",
				BuildrootSourceKey:    repoKey,
				BuildrootRevision:     tc.commitSHA,
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			})
			if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
				WorkspaceKey:              tc.wsKey,
				ExpectedWorkspaceRevision: 1,
				Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
				DeviceKey:                 "device/builder-1",
			}); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("PlanBuild(%s) error = %v, want substring %q", tc.name, err, tc.wantSub)
			}
		})
	}
}
