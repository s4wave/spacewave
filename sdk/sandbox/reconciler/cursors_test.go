package s4wave_sandbox_reconciler

import (
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
)

// TestResolveGitMount verifies that a Git mount serves the worktree, that only a
// writable one offers the Git RPCs, and that a missing worktree is refused.
func TestResolveGitMount(t *testing.T) {
	// Describe a sandbox with the worktree at /work.
	tb := git_testbed.New(t, map[string]string{"a.txt": "a\n"})
	reconciler := New(tb.Logger, tb.Bus, tb.Engine, tb.WS, "", "forge/worker/1", "device/a", nil, nil)
	resolve := func(source string, readOnly bool) (*forge_sandbox.StartRequest, error) {
		cursors, err := reconciler.resolveCursors(t.Context(), &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: source, Target: "/work/.git", ReadOnly: readOnly},
		}})
		if err != nil {
			return nil, err
		}
		t.Cleanup(cursors.release)
		req := &forge_sandbox.StartRequest{}
		cursors.apply(req)
		return req, nil
	}

	// A writable mount offers the RPCs of the worktree.
	req, err := resolve(git_testbed.WorktreeKey, false)
	if err != nil {
		t.Fatal(err)
	}
	if req.MountCursors["/work/.git"] == nil || req.GitRPC == nil {
		t.Fatalf("a writable mount resolved to %+v", req)
	}
	payload, err := req.GitRPC(t.Context(), s4wave_git.SRPCGitWorktreeResourceServiceServiceID, "GetWorktreeInfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	info := &s4wave_git.GetWorktreeInfoResponse{}
	if err := info.UnmarshalVT(payload); err != nil || info.GetHeadCommitHash() != tb.Head.String() {
		t.Fatalf("worktree info %v, %v", info, err)
	}

	// A read-only mount offers none.
	req, err = resolve(git_testbed.WorktreeKey, true)
	if err != nil {
		t.Fatal(err)
	}
	if req.MountCursors["/work/.git"] == nil || req.GitRPC != nil {
		t.Fatalf("a read-only mount resolved to %+v", req)
	}

	// A missing worktree fails before the sandbox starts.
	if _, err := resolve("repo/missing", false); err == nil {
		t.Fatal("resolved a missing worktree")
	}
}
