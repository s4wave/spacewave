package git_world

import (
	"errors"
	"testing"

	"github.com/go-git/go-git/v6"
	git_block "github.com/s4wave/spacewave/db/git/block"
	"github.com/s4wave/spacewave/db/world"
)

// TestGitCloneAndFetchOpsRefused checks that GitCloneOp and GitFetchOp always
// return a deterministic refusal during World replay without opening local
// paths or touching World objects.
func TestGitCloneAndFetchOpsRefused(t *testing.T) {
	// Start a World and create a local source repository on the host.
	ctx, _, ws, cleanup, sender := newGitWorldState(t)
	defer cleanup()
	repoDir, _, headHash := createSourceRepo(t)

	// GitCloneOp must refuse without creating the repository object.
	repoKey := "repo/refused-clone"
	cloneOp := &GitCloneOp{
		ObjectKey:       repoKey,
		CloneOpts:       &git_block.CloneOpts{Url: repoDir, DisableCheckout: true},
		DisableCheckout: true,
	}
	_, sysErr, err := ws.ApplyWorldOp(ctx, cloneOp, sender)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrRemoteGitOpRefused) {
		t.Fatalf("GitCloneOp ApplyWorldOp = (sysErr=%v, err=%v), want (false, OpRefusedError(ErrRemoteGitOpRefused))", sysErr, err)
	}
	obj, exists, err := ws.GetObject(ctx, repoKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatalf("refused GitCloneOp created object %q", repoKey)
	}

	// Clone via the direct helper (used by Forge) and verify GitFetchOp still refuses.
	directKey := "repo/direct"
	if _, err := GitClone(
		ctx,
		ws,
		directKey,
		sender,
		&git_block.CloneOpts{Url: repoDir, DisableCheckout: true},
		nil,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	fetchOp := NewGitFetchOp(directKey, &git_block.FetchOpts{RemoteUrl: repoDir})
	_, sysErr, err = ws.ApplyWorldOp(ctx, fetchOp, sender)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, ErrRemoteGitOpRefused) {
		t.Fatalf("GitFetchOp ApplyWorldOp = (sysErr=%v, err=%v), want (false, OpRefusedError(ErrRemoteGitOpRefused))", sysErr, err)
	}

	// Direct GitFetch helper remains usable for Forge.
	if _, err := GitFetch(ctx, ws, directKey, &git_block.FetchOpts{RemoteUrl: repoDir}, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err = AccessWorldObjectRepo(ctx, ws, directKey, false, nil, nil, nil, func(repo *git.Repository) error {
		head, err := repo.Head()
		if err != nil {
			return err
		}
		if head.Hash() != headHash {
			t.Fatalf("HEAD is %s, want %s", head.Hash(), headHash)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
